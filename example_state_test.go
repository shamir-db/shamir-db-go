package shamir_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// A transfer reads and writes in one transaction. When another one has changed the same
// accounts, all of it is done again with their new state. The orders table has a unique index on
// key, made once before the first attempt, so an uncertain replay cannot debit the account twice.
func ExampleTransact() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	key := value.NewRecordID().String()
	type Account struct {
		Left int `shamir:"left"`
	}
	of := query.Field("name").Eq("Ada")
	done, err := shamir.Transact(ctx, client, "app", func(ctx context.Context, tx *shamir.Tx) error {
		result, err := tx.Run(ctx, query.From("accounts").Where(of))
		if err != nil {
			return err
		}
		account, err := shamir.Decode[Account](result)
		if err != nil {
			return err
		}
		if account.Left < 30 {
			return errors.New("there is not enough left")
		}
		_, err = tx.Execute(ctx, query.NewBatch().
			Add("order", query.Insert("orders", map[string]any{"key": key, "of": "Ada", "sum": 30})).
			Add("account", query.Update("accounts", map[string]any{"left": account.Left - 30}, of)))
		return err
	}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
	var failure *shamir.Error
	switch {
	case err == nil:
		fmt.Println("in effect since the version", done.CommitVersion)
	case errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown:
		log.Fatal("retry only with the same order key; its unique index prevents a second transfer: ", key, ": ", err)
	default:
		log.Fatal(err)
	}
}

func ExampleRows() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	cursor, err := client.Cursor(ctx, "app", query.From("users").OrderBy(query.Field("name").Asc()), shamir.PageSize(1000))
	if err != nil {
		log.Fatal(err)
	}
	for user, err := range shamir.Rows[User](ctx, cursor) {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(user.Name)
	}
}

// A program that is started again goes on from the version that it has stored. With it stands
// the history to which it belongs: when the repository was dropped and made again meanwhile, the
// versions have begun anew. A restart of the server changes nothing of it.
//
// The user of this program is a superuser. Another one gets neither the journal nor the history:
// he subscribes with FromVersion, see Client.ChangesSince.
func ExampleClient_ChangesSince() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	type History struct {
		Lineage string
		Epoch   uint64
	}
	var stored struct { // empty before the first start
		History  History
		Position uint64
	}
	repo, err := shamir.Fetch[receipt.Repo](ctx, client, "app", ddl.DescribeRepo("main"))
	if err != nil {
		log.Fatal(err)
	}
	if repo.HistoryEpoch == nil {
		log.Fatal("the repository is not open")
	}
	if now := (History{repo.LineageID, *repo.HistoryEpoch}); stored.History != now {
		// What the program has made of the former one has to go too.
		stored.History, stored.Position = now, 0
	}
	for commit, err := range client.ChangesSince("app", stored.Position).Commits(ctx) {
		if errors.Is(err, shamir.ErrJournalGap) {
			log.Fatal("the journal does not go back so far: read the tables anew")
		}
		if err != nil {
			log.Fatal(err)
		}
		for _, change := range commit.Changes {
			fmt.Println(change.Kind, change.Table, change.ID, change.Fields)
		}
		stored.Position = commit.Version
	}
}

// The names of all users, kept up to date. When the connection breaks, the session ends or the
// server is away for a while, another subscription goes on from the last change; when that is not
// known, or the journal has a gap behind it, it begins with all records again. That is for a
// table which fits into the memory for events, see Client.Subscribe. Where others may drop the
// repository and make it again, the program also finds that out before it goes on, see
// Client.ChangesSince.
func ExampleClient_Subscribe() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	// A session lasts for 8 hours at most, and an attempt waits for the server 35 seconds.
	losses := []shamir.Code{
		shamir.ErrConnection, shamir.ErrCanceled, shamir.ErrSessionExpired, "session_invalidated", shamir.ErrJournalGap,
	}
	watch := query.Subscribe(query.Watch("users"))
	names := map[value.RecordID]any{}
	for next := watch.Initial(); ; time.Sleep(time.Second) {
		users, err := client.Subscribe(ctx, "app", next)
		if err == nil {
			for event, failure := range users.Events(ctx) {
				switch {
				case failure != nil:
					err = failure
				case event.Err != nil:
					log.Print(event.Err)
				case event.Kind != shamir.EventChange:
				case event.Change.Kind == shamir.ChangeDelete:
					delete(names, event.Change.ID)
				default:
					names[event.Change.ID] = event.Change.Fields["name"]
				}
			}
			_ = users.Close(ctx)
			if position, known := users.Position(); known {
				next = watch.FromVersion(position)
			} else {
				clear(names)
				next = watch.Initial()
			}
		}
		log.Print(err)
		if ctx.Err() != nil || !slices.ContainsFunc(losses, func(code shamir.Code) bool { return errors.Is(err, code) }) {
			return
		}
	}
}

// A table that is too large for query.SubscribeOp.Initial: the events begin before the rows are
// read, so nothing between the two is missing. Some events are older than the row that is there
// already, and the last one of each record is right.
func ExampleClient_Subscribe_largeTable() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	names := map[value.RecordID]any{}
	users, err := client.Subscribe(ctx, "app", query.Subscribe(query.Watch("users")))
	if err != nil {
		log.Fatal(err)
	}
	defer users.Close(ctx)
	cursor, err := client.Cursor(ctx, "app", query.From("users"))
	if err != nil {
		log.Fatal(err)
	}
	for row, err := range cursor.Rows(ctx) {
		if err != nil {
			log.Fatal(err)
		}
		names[row.ID] = row.Fields["name"]
	}
	for event, err := range users.Events(ctx) {
		if err != nil {
			log.Fatal(err)
		}
		if event.Change.Kind == shamir.ChangeDelete {
			delete(names, event.Change.ID)
		} else if event.Err == nil {
			names[event.Change.ID] = event.Change.Fields["name"]
		}
	}
}

// A batch that runs for each change gives back the version of it, which is what the program
// goes on from.
func ExampleClient_Subscribe_batch() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	watch := query.Subscribe(query.Watch("orders")).DeliverBatch(query.SubBatch(query.NewBatch().
		Add("seen", query.Insert("seen", map[string]any{"version": query.Event(query.EventCommitVersion)}))))
	orders, err := client.Subscribe(ctx, "app", watch)
	if err != nil {
		log.Fatal(err)
	}
	defer orders.Close(ctx)
	var last uint64
	for event, failure := range orders.Events(ctx) {
		switch {
		case errors.Is(failure, shamir.ErrConnection) && last > 0:
			// The next one begins with watch.FromVersion(last), and that change comes again.
			log.Fatal("go on from the version ", last, ": ", failure)
		case failure != nil:
			// There is no version to go on from, and FromVersion(0) would run the batch for the whole
			// journal. The error says what helps, see also Subscription.Position.
			log.Fatal(failure)
		}
		if event.Err != nil {
			log.Print(event.Err)
			continue
		}
		seen, err := shamir.Decode[struct {
			Version uint64 `shamir:"version"`
		}](event.Results.Get("seen"))
		if err != nil {
			log.Fatal(err)
		}
		last = seen.Version
	}
}
