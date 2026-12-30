package shamir_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/query"
)

// A transfer reads and writes in one transaction. When another one has changed the same
// accounts, all of it is done again with their new state.
func ExampleTransact() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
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
			Add("account", query.Update("accounts", map[string]any{"left": account.Left - 30}, of)).
			Add("order", query.Insert("orders", map[string]any{"of": "Ada", "sum": 30})))
		return err
	}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
	var failure *shamir.Error
	switch {
	case err == nil:
		fmt.Println("in effect since the version", done.CommitVersion)
	case errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown:
		log.Fatal("look for the order before anything is written again: ", err)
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

func ExampleClient_ChangesSince() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	var position uint64       // what the program has remembered, 0 for the beginning
	for commit, err := range client.ChangesSince("app", position).Commits(ctx) {
		if errors.Is(err, shamir.ErrJournalGap) {
			log.Fatal("the journal does not go back so far: read the tables anew")
		}
		if err != nil {
			log.Fatal(err)
		}
		for _, change := range commit.Changes {
			fmt.Println(change.Kind, change.Table, change.ID, change.Fields)
		}
		position = commit.Version
	}
}

// A copy of a table in this program. When the subscription ends, another one goes on from the
// last change, or begins with all records again.
func ExampleClient_Subscribe() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	watch := query.Subscribe(query.Watch("users"))
	names := map[string]any{}
	follow := func(op query.SubscribeOp) (position uint64, known bool, err error) {
		users, err := client.Subscribe(ctx, "app", op)
		if err != nil {
			return 0, false, err
		}
		defer users.Close(ctx)
		for event, err := range users.Events(ctx) {
			switch {
			case err != nil:
				position, known = users.Position()
				return position, known, err
			case event.Err != nil:
				log.Print(event.Err)
			case event.Kind == shamir.EventReady:
				fmt.Println("the copy has", len(names), "users")
			case event.Change.Kind == shamir.ChangeDelete:
				delete(names, event.Change.ID.String())
			default:
				names[event.Change.ID.String()] = event.Change.Fields["name"]
			}
		}
		return 0, false, nil
	}
	position, known, err := follow(watch.Initial())
	for errors.Is(err, shamir.ErrConnection) || errors.Is(err, shamir.ErrSlowReader) {
		if known {
			position, known, err = follow(watch.FromVersion(position))
		} else {
			clear(names)
			position, known, err = follow(watch.Initial())
		}
	}
	log.Print(err)
}
