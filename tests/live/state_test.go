package live_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

func isNamed(name string) query.Filter { return query.Field("name").Eq(name) }

func count(t *testing.T, client *shamir.Client, db, table string) int {
	t.Helper()
	return len(mustRun(t, client, db, query.From(table)).Rows)
}

// Both tables change together, and nobody else sees one without the other.
func TestTransactionOfTwoTables(t *testing.T) {
	client, other := openAdmin(t), openAdmin(t)
	db := newDatabase(t, client, "accounts", "orders")
	mustRun(t, client, db, query.Insert("accounts", map[string]any{"name": "Ada", "left": 100}))

	done, err := shamir.Transact(patient(t), client, db, func(ctx context.Context, tx *shamir.Tx) error {
		if _, err := tx.Execute(ctx, query.NewBatch().
			Add("order", query.Insert("orders", map[string]any{"of": "Ada", "sum": 30})).
			Add("account", query.Update("accounts", map[string]any{"left": 70}, isNamed("Ada")))); err != nil {
			return err
		}
		own, err := tx.Run(ctx, query.From("orders"))
		if err != nil {
			return err
		}
		if len(own.Rows) != 1 {
			t.Errorf("the transaction does not see what it has written: %+v", own.Rows)
		}
		if seen := count(t, other, db, "orders"); seen != 0 {
			t.Errorf("before the commit another client sees %d orders", seen)
		}
		return nil
	})
	if err != nil || done.Status != "committed" || done.CommitVersion == 0 {
		t.Fatalf("the commit is %+v, %v", done, err)
	}
	account := mustRun(t, other, db, query.From("accounts")).Rows
	if len(account) != 1 || account[0].Fields["left"] != int64(70) || count(t, other, db, "orders") != 1 {
		t.Errorf("after the commit another client sees %+v", account)
	}
}

func TestRolledBackTransaction(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	tx, err := client.Begin(patient(t), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Run(patient(t), query.Insert("users", map[string]any{"name": "Ada"})); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	if left := count(t, client, db, "users"); left != 0 {
		t.Errorf("the rollback has left %d records", left)
	}
	_, err = tx.Commit(patient(t))
	wantRefusal(t, "a commit after the rollback", err, shamir.ErrTransactionNotFound, shamir.NotApplied)

	// A refused batch that has written before leaves nothing but the rollback.
	mustRun(t, client, db, ddl.SetTableSchema("users", ddl.Rule(query.Field("name"), ddl.String).Required()))
	var refused error
	_, err = shamir.Transact(patient(t), client, db, func(ctx context.Context, tx *shamir.Tx) error {
		_, refused = tx.Execute(ctx, query.NewBatch().
			Add("right", query.Insert("users", map[string]any{"name": "Bo"})).
			Add("wrong", query.Insert("users", map[string]any{"name": 7}), query.DependsOn("right")))
		return nil
	})
	wantRefusal(t, "a batch with a wrong record", refused, "type_mismatch", shamir.NotApplied)
	wantRefusal(t, "the commit after it", err, shamir.ErrTransactionRollbackOnly, shamir.NotApplied)
	if left := count(t, client, db, "users"); left != 0 {
		t.Errorf("the refused transaction has left %d records", left)
	}
}

// Two clients read what the other one changes.
func TestConflictOfTwoClients(t *testing.T) {
	clients := []*shamir.Client{openAdmin(t), openAdmin(t)}
	db := newDatabase(t, clients[0], "counters")
	mustRun(t, clients[0], db, query.Insert("counters", map[string]any{"name": "a", "n": 0}, map[string]any{"name": "b", "n": 0}))
	serializable := shamir.TxIsolation(query.Serializable)

	open := make([]*shamir.Tx, len(clients))
	for i, client := range clients {
		tx, err := client.Begin(patient(t), db, serializable)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		open[i] = tx
	}
	for i, name := range []string{"a", "b"} {
		if _, err := open[i].Run(patient(t), query.From("counters")); err != nil {
			t.Fatal(err)
		}
		if _, err := open[i].Run(patient(t), query.Update("counters", map[string]any{"n": 1}, isNamed(name))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := open[0].Commit(patient(t)); err != nil {
		t.Fatalf("the first commit: %v", err)
	}
	_, err := open[1].Commit(patient(t))
	wantRefusal(t, "the second commit", err, shamir.ErrTransactionConflict, shamir.NotApplied)
	var failure *shamir.Error
	if errors.As(err, &failure) && !failure.Restart {
		t.Errorf("the conflict does not say that all can be done again: %v", err)
	}

	// Repeated after each conflict, nothing gets lost.
	const each = 5
	failed := make(chan error, len(clients))
	for _, client := range clients {
		go func() {
			for range each {
				_, err := shamir.Transact(patient(t), client, db, func(ctx context.Context, tx *shamir.Tx) error {
					result, err := tx.Run(ctx, query.From("counters").Where(isNamed("a")))
					if err != nil {
						return err
					}
					counter, err := shamir.Decode[struct {
						N int `shamir:"n"`
					}](result)
					if err != nil {
						return err
					}
					_, err = tx.Run(ctx, query.Update("counters", map[string]any{"n": counter.N + 1}, isNamed("a")))
					return err
				}, serializable, shamir.TxRepeats(100))
				if err != nil {
					failed <- err
					return
				}
			}
			failed <- nil
		}()
	}
	for range clients {
		if err := <-failed; err != nil {
			t.Error(err)
		}
	}
	if row := mustRun(t, clients[0], db, query.From("counters").Where(isNamed("a"))).Rows[0]; row.Fields["n"] != int64(1+2*each) {
		t.Errorf("the counter is %v, want %d", row.Fields["n"], 1+2*each)
	}
}

// A serializable transaction hears of new records where it has looked, but only of those that
// another one of its kind adds. Where it has looked is the range of its condition when a sorted
// index has the field, and the whole table otherwise.
func TestNewRecordsWhereATransactionHasLooked(t *testing.T) {
	client, other := openAdmin(t), openAdmin(t)
	age := query.Field("age")
	inTransaction := func(isolation query.Isolation) func(db string, op query.Operation) error {
		return func(db string, op query.Operation) error {
			_, err := shamir.Transact(patient(t), other, db, func(ctx context.Context, tx *shamir.Tx) error {
				_, err := tx.Run(ctx, op)
				return err
			}, shamir.TxIsolation(isolation))
			return err
		}
	}
	alone := func(db string, op query.Operation) error {
		_, err := other.Run(patient(t), db, op)
		return err
	}
	for _, c := range []struct {
		name      string
		isSorted  bool
		add       func(db string, op query.Operation) error
		age       int
		conflicts bool
	}{
		{"in the range of the index", true, inTransaction(query.Serializable), 40, true},
		{"beside the range of the index", true, inTransaction(query.Serializable), 10, false},
		{"somewhere in the table", false, inTransaction(query.Serializable), 10, true},
		{"by a snapshot transaction", true, inTransaction(query.Snapshot), 40, false},
		{"by a request alone", true, alone, 40, false},
		{"by a request alone, without an index", false, alone, 40, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := newDatabase(t, client, "people", "log")
			mustRun(t, client, db, query.Insert("people", map[string]any{"age": 12}))
			if c.isSorted {
				mustRun(t, client, db, ddl.CreateIndex("people", "by_age", ddl.Sorted(age)))
			}
			tx, err := client.Begin(patient(t), db, shamir.TxIsolation(query.Serializable))
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Run(patient(t), query.From("people").Where(age.Gte(18))); err != nil {
				t.Fatal(err)
			}
			if err := c.add(db, query.Insert("people", map[string]any{"age": c.age})); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Run(patient(t), query.Insert("log", map[string]any{"adults": 0})); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Commit(patient(t)); c.conflicts {
				wantRefusal(t, "the commit", err, shamir.ErrTransactionConflict, shamir.NotApplied)
			} else if err != nil {
				t.Errorf("the commit: %v", err)
			}
		})
	}
}

func TestCursorOfManyRows(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "numbers")
	const rows, page = 250, 100
	records := make([]map[string]any, rows)
	for i := range records {
		records[i] = map[string]any{"n": i}
	}
	number := query.Field("n")
	mustRun(t, client, db, query.Insert("numbers", records...).Returning(number))
	open := func() *shamir.Cursor {
		t.Helper()
		cursor, err := client.Cursor(patient(t), db, query.From("numbers").OrderBy(number.Asc()), shamir.PageSize(page))
		if err != nil {
			t.Fatal(err)
		}
		return cursor
	}

	next := 0
	for row, err := range shamir.Rows[struct {
		N int `shamir:"n"`
	}](patient(t), open()) {
		if err != nil {
			t.Fatal(err)
		}
		if row.N != next {
			t.Fatalf("the row %d has the number %d", next, row.N)
		}
		if next++; next == 1 {
			// The cursor reads the moment in which it was opened.
			mustRun(t, client, db, query.Insert("numbers", map[string]any{"n": rows}))
		}
	}
	if next != rows {
		t.Errorf("read %d rows, want %d", next, rows)
	}

	// The server allows 16 cursors at once, so each of these has to end with its loop.
	for range 20 {
		read := 0
		for _, err := range open().Rows(patient(t)) {
			if err != nil {
				t.Fatal(err)
			}
			if read++; read == page+1 {
				break
			}
		}
	}
}

// The client refuses the pages behind a key that the server refuses, and no others. Behind a
// condition it lets every read pass, because the server may leave it out: so the server answers
// for itself here.
func TestPagesOfAServer(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	name, age := query.Field("name"), query.Field("age")
	written := mustRun(t, client, db, query.Insert("users",
		map[string]any{"name": "Ada", "age": 37}, map[string]any{"name": "Bo", "age": 12}, map[string]any{"name": "Kim", "age": 40}))
	if written.Transaction == nil {
		t.Fatal("the insert has no commit")
	}
	mustRun(t, client, db, ddl.CreateIndex("users", "by_name", ddl.Sorted(name)))
	if err := client.WaitIndex(patient(t), db, "main", "users", "by_name", often); err != nil {
		t.Fatal(err)
	}
	alone := func(read query.Query, options ...query.AddOption) query.Batch {
		return query.NewBatch().Add("next", read, options...)
	}
	ask := func(batch query.Batch) (names []string, err error) {
		results, err := client.Execute(patient(t), db, batch)
		if err != nil {
			return nil, err
		}
		for _, row := range results.Get("next").Rows {
			names = append(names, fmt.Sprint(row.Fields["name"]))
		}
		return names, nil
	}

	page := byName("users").After("Ada")
	right := page.Limit(5)
	for what, read := range map[string]query.Query{
		"a condition":     right.Where(age.Gt(1)),
		"two fields":      right.OrderBy(age.Asc()).After("Ada", 37),
		"the record id":   query.From("users").OrderBy(query.Identity().Asc()).After(value.NewRecordID()).Limit(5),
		"no limit":        page,
		"a limit of zero": page.Limit(0),
		"a count":         right.CountTotal(),
	} {
		_, err := ask(alone(read))
		wantRefusal(t, "a page with "+what, err, shamir.ErrInvalid, shamir.NotApplied)
		_, err = ask(alone(read, query.When(query.Literal(1).Eq(1))))
		wantRefusal(t, "at the server a page with "+what, err, shamir.ErrValidation, shamir.NotApplied)
		for where, batch := range map[string]query.Batch{"a plan": alone(read.Explain()), "a transaction": alone(read).Transactional()} {
			if _, err := ask(batch); err != nil {
				t.Errorf("a page with %s in %s: %v", what, where, err)
			}
		}
	}

	for what, test := range map[string]struct {
		batch query.Batch
		want  []string
	}{
		"by the index":               {alone(right), []string{"Bo", "Kim"}},
		"with a condition":           {alone(right.Where(age.Lt(20))).Transactional(), []string{"Bo"}},
		"at an earlier moment":       {alone(query.From("users").OrderBy(age.Asc(), name.Asc()).After(12, "Bo").AsOf(query.AtVersion(written.Transaction.CommitVersion))), []string{"Ada", "Kim"}},
		"of two fields, from Kim on": {alone(query.From("users").OrderBy(name.Desc(), age.Asc()).After("Kim", 40)).Transactional(), []string{"Bo", "Ada"}},
	} {
		if names, err := ask(test.batch); err != nil || !slices.Equal(names, test.want) {
			t.Errorf("the page %s: %q, %v, want %q", what, names, err, test.want)
		}
	}
	// Whether there is an index only the server knows.
	_, err := ask(alone(query.From("users").OrderBy(age.Asc()).After(12).Limit(5)))
	wantRefusal(t, "a page without an index", err, shamir.ErrValidation, shamir.NotApplied)
}

// journalOf reads the journal until it has as many commits of a table as the test has made.
// The last ones may come a moment after their acknowledgement.
func journalOf(t *testing.T, journal *shamir.Journal, want int) (changes []string) {
	t.Helper()
	for end := time.Now().Add(patience); len(changes) < want; time.Sleep(time.Millisecond) {
		for commit, err := range journal.Commits(patient(t)) {
			if err != nil {
				t.Fatal(err)
			}
			for _, change := range commit.Changes {
				if change.Table != "users" {
					continue
				}
				if commit.Actor.Role != "admin" || commit.Actor.ID == 0 || commit.Repo != "main" {
					t.Errorf("the commit is %+v", commit)
				}
				changes = append(changes, fmt.Sprintf("%v %v %v", change.Kind, change.Fields["name"], change.Fields["age"]))
			}
		}
		if time.Now().After(end) {
			t.Fatalf("the journal has only %q", changes)
		}
	}
	return changes
}

func TestJournalFromAPosition(t *testing.T) {
	client, writer := openAdmin(t), openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, writer, db, query.Insert("users", map[string]any{"name": "Ada"}))
	mustRun(t, writer, db, query.Update("users", map[string]any{"age": 37}, isNamed("Ada")))
	journal := client.ChangesSince(db, 0, shamir.ChangesPage(1))
	if got, want := journalOf(t, journal, 2), []string{"put Ada <nil>", "put Ada 37"}; !slices.Equal(got, want) {
		t.Errorf("the journal is %q, want %q", got, want)
	}
	mustRun(t, writer, db, query.Delete("users", isNamed("Ada")))
	// Another program goes on where this one has stopped.
	if got, want := journalOf(t, client.ChangesSince(db, journal.Position()), 1), []string{"delete <nil> <nil>"}; !slices.Equal(got, want) {
		t.Errorf("the journal goes on with %q, want %q", got, want)
	}
}

// nextEvents describes so many events.
func nextEvents(t *testing.T, s *shamir.Subscription, count int) (events []string) {
	t.Helper()
	for event, err := range s.Events(patient(t)) {
		if err != nil {
			t.Fatalf("after %q: %v", events, err)
		}
		if event.Kind == shamir.EventReady {
			events = append(events, "ready")
		} else {
			events = append(events, fmt.Sprintf("%v %v %v", event.Change.Kind, event.Change.Fields["name"], event.Change.Fields["age"]))
		}
		if len(events) == count {
			break
		}
	}
	return events
}

func subscribe(t *testing.T, client *shamir.Client, db string, op query.SubscribeOp) *shamir.Subscription {
	t.Helper()
	s, err := client.Subscribe(patient(t), db, op)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestSubscriptionToAnotherClient(t *testing.T) {
	client, writer := openAdmin(t), openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, writer, db, query.Insert("users", map[string]any{"name": "Kim"}))
	watch := query.Subscribe(query.Watch("users"))
	users := subscribe(t, client, db, watch.Initial())
	if got, want := nextEvents(t, users, 2), []string{"put Kim <nil>", "ready"}; !slices.Equal(got, want) {
		t.Errorf("at first there is %q, want %q", got, want)
	}
	// The field `age` is new, so its name has to be learned.
	mustRun(t, writer, db, query.Insert("users", map[string]any{"name": "Ada"}))
	mustRun(t, writer, db, query.Update("users", map[string]any{"age": 37}, isNamed("Ada")))
	mustRun(t, writer, db, query.Delete("users", isNamed("Ada")))
	if got, want := nextEvents(t, users, 3), []string{"put Ada <nil>", "put Ada 37", "delete <nil> <nil>"}; !slices.Equal(got, want) {
		t.Errorf("then there is %q, want %q", got, want)
	}

	// One commit may have several changes, so another subscription begins with the last one.
	position, known := users.Position()
	if !known {
		t.Fatal("the position is not known")
	}
	again := subscribe(t, client, db, watch.FromVersion(position))
	if got, want := nextEvents(t, again, 1), []string{"delete <nil> <nil>"}; !slices.Equal(got, want) {
		t.Errorf("from the version %d there is %q, want %q", position, got, want)
	}

	counts := subscribe(t, client, db, query.Subscribe(query.Watch("users").On(query.Puts)).
		DeliverBatch(query.SubBatch(query.NewBatch().Add("all", query.From("users")))))
	mustRun(t, writer, db, query.Insert("users", map[string]any{"name": "Bo"}))
	for event, err := range counts.Events(patient(t)) {
		if err != nil || event.Err != nil {
			t.Fatal(err, event.Err)
		}
		if rows := event.Results.Get("all").Rows; len(rows) != 2 {
			t.Errorf("the batch has read %+v", rows)
		}
		if event.Kind == shamir.EventDelivery {
			break
		}
	}

	mustRun(t, writer, db, ddl.DropTable("users").Confirm())
	var last error
	for _, err := range again.Events(patient(t)) {
		last = err
	}
	wantRefusal(t, "a subscription to a table that is dropped", last, shamir.ErrUnknownTable, shamir.NotApplied)
}
