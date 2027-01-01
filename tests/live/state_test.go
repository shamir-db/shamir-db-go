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
	"github.com/shamir-db/shamir-db-go/receipt"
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

	done, err := client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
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
	_, err = client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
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
				_, err := client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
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
			_, err := other.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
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

func TestStoredFunctionCallMixedValuesAndLifecycle(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "records")
	mustRun(t, client, db, query.Insert("records", map[string]any{"total": int64(0), "label": "seed", "enabled": false}))

	const name = "go_live_state_mixed"
	const renamed = "go_live_state_mixed_renamed"
	source := `@entry procedure mixed(total: i64, label: string, enabled: bool) -> { total: i64, label: string, enabled: bool } {
	if (total == 0) { throw "server_busy"; }
	return { total: total, label: label, enabled: enabled };
}`
	mustRun(t, client, db, ddl.CreateFunction(name, ddl.Source(source)))
	mustRun(t, client, db, ddl.RenameFunction(name, renamed))

	called := mustRun(t, client, db, query.Call(renamed, int64(37), "Ada", true))
	got, err := shamir.Decode[struct {
		Total   int64  `shamir:"total"`
		Label   string `shamir:"label"`
		Enabled bool   `shamir:"enabled"`
	}](called)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 37 || got.Label != "Ada" || !got.Enabled {
		t.Errorf("the stored function returned %+v", got)
	}

	_, err = client.Run(patient(t), db, query.Call(renamed, int64(0), "no", false))
	wantRefusal(t, "the guest-raised function error", err, shamir.ErrInvalidRequest, shamir.OutcomeUnknown)
	if errors.Is(err, shamir.Code("server_busy")) {
		t.Errorf("guest text was treated as a wire code: %v", err)
	}

	mustRun(t, client, db, ddl.DropFunction(renamed).Confirm())
	functions := fetch[receipt.Functions](t, client, db, ddl.ListFunctions())
	for _, function := range functions.Functions {
		if function.Name == renamed {
			t.Errorf("the dropped function remains listed: %+v", function)
		}
	}
}

func TestValidatorBindingRefusalAndUnbind(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	const validator = "go_live_state_guard"
	source := `@entry validator guard(record: { name: string }?, old_record: { name: string }?) -> Validation {
	if (is_null(record)) { return accept(); }
	let current: { name: string } = unwrap(record);
	if (current.name == "") { return reject("name", "too_short"); }
	return accept();
}`
	mustRun(t, client, db, ddl.CreateValidator(validator, ddl.Source(source)))
	mustRun(t, client, db, ddl.BindValidator(validator, db, "users", 1000, ddl.Inserts))
	bindings := fetch[receipt.Bindings](t, client, db, ddl.ListValidatorsOf(db, "users"))
	if len(bindings.Validators) != 1 {
		t.Fatalf("the table has validator bindings %+v", bindings.Validators)
	}

	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Ada"}))
	_, err := client.Run(patient(t), db, query.Insert("users", map[string]any{"name": ""}))
	wantRefusal(t, "the validator refusal", err, shamir.Code("too_short"), shamir.NotApplied)
	var failure *shamir.Error
	if errors.As(err, &failure) && failure.Place != `field "name"` {
		t.Errorf("the validator refusal is at %q", failure.Place)
	}
	if left := count(t, client, db, "users"); left != 1 {
		t.Errorf("the refused insert left %d rows", left)
	}

	mustRun(t, client, db, ddl.UnbindValidator(validator, db, "users"))
	bindings = fetch[receipt.Bindings](t, client, db, ddl.ListValidatorsOf(db, "users"))
	if len(bindings.Validators) != 0 {
		t.Errorf("the table still has validator bindings %+v", bindings.Validators)
	}
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": ""}))
	if left := count(t, client, db, "users"); left != 2 {
		t.Errorf("after unbinding, the table has %d rows", left)
	}
}

func TestVectorIndexNearestOrderAndFilter(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "items")
	mustRun(t, client, db, ddl.CreateIndex("items", "by_embedding", ddl.Vector(query.Field("embedding"), 2, ddl.Cosine)))
	if err := client.WaitIndex(patient(t), db, "main", "items", "by_embedding", often); err != nil {
		t.Fatal(err)
	}
	mustRun(t, client, db, query.Insert("items",
		map[string]any{"name": "nearest", "group": "keep", "embedding": []float32{1, 0}},
		map[string]any{"name": "second", "group": "skip", "embedding": []float32{0.8, 0.6}},
		map[string]any{"name": "third", "group": "keep", "embedding": []float32{0.6, 0.8}},
		map[string]any{"name": "farthest", "group": "keep", "embedding": []float32{0, 1}}))
	vector := query.Field("embedding").VectorSimilarity([]float32{1, 0}, 4, query.EfSearch(64))
	names := func(result *shamir.Result) (got []string) {
		for _, row := range result.Rows {
			got = append(got, fmt.Sprint(row.Fields["name"]))
		}
		return got
	}
	if got, want := names(mustRun(t, client, db, query.From("items").Where(vector))), []string{"nearest", "second", "third", "farthest"}; !slices.Equal(got, want) {
		t.Errorf("nearest-first results are %q, want %q", got, want)
	}
	filtered := query.From("items").Where(query.And(vector, query.Field("group").Eq("keep")))
	if got, want := names(mustRun(t, client, db, filtered)), []string{"nearest", "third", "farthest"}; !slices.Equal(got, want) {
		t.Errorf("filtered nearest-first results are %q, want %q", got, want)
	}
}

func TestFullTextIndexSearch(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "documents")
	mustRun(t, client, db, ddl.CreateIndex("documents", "by_body", ddl.FullText(query.Field("body"), ddl.Unicode)))
	if err := client.WaitIndex(patient(t), db, "main", "documents", "by_body", often); err != nil {
		t.Fatal(err)
	}
	mustRun(t, client, db, query.Insert("documents",
		map[string]any{"name": "one", "body": "The quick brown fox"},
		map[string]any{"name": "two", "body": "Brown foxes run"},
		map[string]any{"name": "three", "body": "A red dog"}))
	result := mustRun(t, client, db, query.From("documents").Where(query.Field("body").FTS("FOX")))
	var got []string
	for _, row := range result.Rows {
		got = append(got, fmt.Sprint(row.Fields["name"]))
	}
	slices.Sort(got)
	if want := []string{"one"}; !slices.Equal(got, want) {
		t.Errorf("full-text results are %q, want %q", got, want)
	}
}

func TestFullTextSearchBeforeIndex(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "documents")
	mustRun(t, client, db, query.Insert("documents",
		map[string]any{"name": "match", "body": "a fox in snow"},
		map[string]any{"name": "miss", "body": "a dog in snow"}))
	result := mustRun(t, client, db, query.From("documents").Where(query.Field("body").FTS("fox")))
	if len(result.Rows) != 1 || result.Rows[0].Fields["name"] != "match" {
		t.Errorf("full-text search before an index returned %+v", result.Rows)
	}
}

func TestCursorChangesPageSize(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "numbers")
	const rows = 7
	records := make([]map[string]any, rows)
	for n := range records {
		records[n] = map[string]any{"n": n}
	}
	mustRun(t, client, db, query.Insert("numbers", records...))

	number := query.Field("n")
	first, err := client.Do(patient(t), query.CreateCursorRequest(db, query.From("numbers").OrderBy(number.Asc()), 2))
	if err != nil {
		t.Fatal(err)
	}
	var exhausted bool
	t.Cleanup(func() {
		if exhausted {
			return
		}
		if _, err := client.Do(context.Background(), query.CancelCursorRequest(first.Cursor)); err != nil {
			t.Errorf("close cursor: %v", err)
		}
	})

	var got []int64
	checkPage := func(label string, reply *shamir.Reply, want []int64, more bool) {
		t.Helper()
		if reply.Page == nil {
			t.Fatalf("%s has no page: %+v", label, reply)
		}
		if len(reply.Page.Rows) != len(want) || reply.More != more {
			t.Fatalf("%s has %d rows and more=%t, want %d rows and more=%t", label, len(reply.Page.Rows), reply.More, len(want), more)
		}
		for i, row := range reply.Page.Rows {
			n, ok := row.Fields["n"].(int64)
			if !ok || n != want[i] {
				t.Errorf("%s row %d is %v, want %d", label, i, row.Fields["n"], want[i])
			}
			got = append(got, n)
		}
	}
	checkPage("first page", first, []int64{0, 1}, true)
	for _, page := range []struct {
		size uint32
		want []int64
		more bool
	}{
		{1, []int64{2}, true},
		{3, []int64{3, 4, 5}, true},
		{3, []int64{6}, false},
	} {
		reply, err := client.Do(patient(t), query.FetchNextRequest(first.Cursor, page.size))
		if err != nil {
			t.Fatal(err)
		}
		exhausted = !reply.More
		checkPage(fmt.Sprintf("page size %d", page.size), reply, page.want, page.more)
	}
	want := []int64{0, 1, 2, 3, 4, 5, 6}
	if !slices.Equal(got, want) {
		t.Errorf("rows across changing page sizes are %v, want %v", got, want)
	}
}

func TestSubscriptionDeliveryUsesQueryEvent(t *testing.T) {
	client, writer := openAdmin(t), openAdmin(t)
	db := newDatabase(t, client, "users", "deliveries")
	watch := query.Subscribe(query.Watch("users")).DeliverBatch(query.SubBatch(query.NewBatch().Add("seen",
		query.Insert("deliveries", map[string]any{"version": query.Event(query.EventCommitVersion)}))))
	s := subscribe(t, client, db, watch)
	written := mustRun(t, writer, db, query.Insert("users", map[string]any{"name": "Ada"}))
	if written.Transaction == nil {
		t.Fatal("the watched insert has no commit")
	}

	for event, err := range s.Events(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		if event.Kind != shamir.EventDelivery {
			continue
		}
		if event.Err != nil {
			t.Fatal(event.Err)
		}
		break
	}
	rows := mustRun(t, client, db, query.From("deliveries")).Rows
	if len(rows) != 1 || fmt.Sprint(rows[0].Fields["version"]) != fmt.Sprint(written.Transaction.CommitVersion) {
		t.Errorf("the delivery stored %+v, want commit version %d", rows, written.Transaction.CommitVersion)
	}
}

func TestChangesSinceTableIncarnations(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "before"}))
	mustRun(t, client, db, ddl.DropTable("users").Confirm())
	mustRun(t, client, db, ddl.CreateTable("users"))
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "after"}))

	var incarnations [][16]byte
	journal := client.ChangesSince(db, 0, shamir.ChangesIncarnations(), shamir.ChangesPage(1))
	_, err := shamir.Wait(patient(t), func(ctx context.Context) (int, bool, error) {
		for commit, err := range journal.Commits(ctx) {
			if err != nil {
				return len(incarnations), false, err
			}
			for _, change := range commit.Changes {
				if change.Table == "users" && change.Kind == shamir.ChangePut {
					incarnations = append(incarnations, change.Incarnation)
				}
			}
		}
		return len(incarnations), len(incarnations) >= 2, nil
	}, often)
	if err != nil {
		t.Fatal(err)
	}
	if len(incarnations) != 2 {
		t.Fatalf("got %d user incarnations, want 2: %v", len(incarnations), incarnations)
	}
	if incarnations[0] == ([16]byte{}) || incarnations[1] == ([16]byte{}) {
		t.Errorf("a requested table incarnation is empty: %v", incarnations)
	}
	if incarnations[0] == incarnations[1] {
		t.Errorf("recreated users table has the same incarnation %v", incarnations[0])
	}
}
