package live_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// openClient opens the public client over one of the listeners. The test closes it.
func openClient(t *testing.T, transport, account, password string) *shamir.Client {
	t.Helper()
	endpoint := theServer(t).endpoints[transport]
	client, err := shamir.Open(patient(t), endpoint.String(), shamir.Password(account, password), shamir.TrustNewServer())
	if err != nil {
		t.Fatalf("%s opens over %v: %v", account, endpoint, err)
	}
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Errorf("%s closes: %v", account, err)
		}
	})
	return client
}

func openAdmin(t *testing.T) *shamir.Client {
	t.Helper()
	return openClient(t, "tls", admin, adminPassword)
}

// administer runs one administrative operation in its named form, alone in a batch.
func administer(t *testing.T, client *shamir.Client, db, operation string) (*shamir.Reply, error) {
	t.Helper()
	return client.Do(patient(t), shamir.NamedJSON(
		`{"op": "execute", "query_version": 5, "db": `+strconv.Quote(db)+`, "batch": {"id": 1, "queries": {"a": `+operation+`}}}`))
}

func mustAdminister(t *testing.T, client *shamir.Client, db, operation string) *shamir.Reply {
	t.Helper()
	reply, err := administer(t, client, db, operation)
	if err != nil {
		t.Fatalf("%s: %v", operation, err)
	}
	return reply
}

var databases atomic.Int32

// newDatabase makes a database with a repository `main` and these tables.
func newDatabase(t *testing.T, client *shamir.Client, tables ...string) string {
	t.Helper()
	db := fmt.Sprintf("go_client_%d", databases.Add(1))
	mustAdminister(t, client, "default", `{"create_db": "`+db+`"}`)
	newRepo(t, client, db, "main", tables...)
	return db
}

func newRepo(t *testing.T, client *shamir.Client, db, repo string, tables ...string) {
	t.Helper()
	mustAdminister(t, client, db, `{"create_repo": "`+repo+`"}`)
	for _, table := range tables {
		mustAdminister(t, client, db, `{"create_table": "`+table+`", "repo": "`+repo+`"}`)
	}
}

func mustRun(t *testing.T, client *shamir.Client, db string, op query.Operation) *shamir.Result {
	t.Helper()
	result, err := client.Run(patient(t), db, op)
	if err != nil {
		t.Fatalf("%v: %v", op, err)
	}
	return result
}

func fetch[T any](t *testing.T, client *shamir.Client, db string, op query.Operation) T {
	t.Helper()
	got, err := shamir.Fetch[T](patient(t), client, db, op)
	if err != nil {
		t.Fatalf("%v: %v", op, err)
	}
	return got
}

// wantRefusal wants an error with this code and outcome.
func wantRefusal(t *testing.T, what string, err error, code shamir.Code, outcome shamir.Outcome) {
	t.Helper()
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, code) || failure.Outcome != outcome {
		t.Errorf("%s: got %v, want %s, %v", what, err, code, outcome)
	}
}

type user struct {
	ID   value.RecordID `shamir:"_id"`
	Name string         `shamir:"name"`
	Age  *int           `shamir:"age"`
}

func byName(table string) query.Query { return query.From(table).OrderBy(query.Field("name").Asc()) }

// Tables, records and their types over every transport.
func TestClientOnEveryTransport(t *testing.T) {
	for transport := range theServer(t).endpoints {
		t.Run(transport, func(t *testing.T) {
			client := openClient(t, transport, admin, adminPassword)
			db := newDatabase(t, client, "users")
			table, err := shamir.Decode[receipt.Table](mustAdminister(t, client, db, `{"describe_table": "users"}`).Results.Get("a"))
			if err != nil || table.Name != "users" || table.Repo != "main" {
				t.Errorf("the table is %+v, %v", table, err)
			}

			ada := map[string]any{
				"name": "Ada", "age": 37, "big": uint64(math.MaxUint64), "small": int64(math.MinInt64), "score": 2.5, "whole": 5.0,
				"key": []byte{0, 1, 255}, "active": true, "tags": []any{"a", 7, false}, "home": map[string]any{"city": "Zürich"},
				"$fn": "a field of an odd name",
			}
			written := mustRun(t, client, db, query.Insert("users", ada, map[string]any{"name": "Kim", "age": 12}))
			if len(written.Rows) != 2 || written.Rows[0].ID == (value.RecordID{}) || written.Rows[0].ID == written.Rows[1].ID {
				t.Fatalf("the written records are %+v", written.Rows)
			}
			read := mustRun(t, client, db, byName("users"))
			if len(read.Rows) != 2 {
				t.Fatalf("read %+v", read.Rows)
			}
			// Nothing changes on the way, but that an int is an int64.
			ada["age"], ada["tags"] = int64(37), []any{"a", int64(7), false}
			if !reflect.DeepEqual(read.Rows[0], shamir.Row{ID: written.Rows[0].ID, Fields: ada}) {
				t.Errorf("got  %+v\nwant %+v", read.Rows[0], ada)
			}
			users := fetch[[]user](t, client, db, query.From("users").Where(query.Field("age").Gte(18)))
			if len(users) != 1 || users[0].Name != "Ada" || *users[0].Age != 37 || users[0].ID != written.Rows[0].ID {
				t.Errorf("the adults are %+v", users)
			}
			// A name that nobody has written matches nothing.
			if none := fetch[[]user](t, client, db, query.From("users").Where(query.Field("nobody_wrote_this").Eq(1))); len(none) != 0 {
				t.Errorf("an unknown field matches %+v", none)
			}
		})
	}
}

// Operations that read the results of others, in one round trip.
func TestBatchWithReferences(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users", "orders", "notes")
	mustRun(t, client, db, query.Insert("users",
		map[string]any{"name": "Ada", "age": 37}, map[string]any{"name": "Bo", "age": 40}, map[string]any{"name": "Kim", "age": 12}))
	mustRun(t, client, db, query.Insert("orders",
		map[string]any{"user": "Ada", "sum": 10}, map[string]any{"user": "Kim", "sum": 20}, map[string]any{"user": "Bo", "sum": 30}))

	results, err := client.Execute(patient(t), db, query.NewBatch().Transactional().
		Add("adults", byName("users").Where(query.Field("age").Gte(18))).
		Add("orders", query.From("orders").
			Where(query.Field("user").In(query.Result("adults").Column(query.Field("name")))).
			OrderBy(query.Field("sum").Asc())).
		Add("note", query.Insert("notes", map[string]any{
			"about": query.Result("adults").First().Field(query.Field("name")),
			"first": query.Result("adults").First().Field(query.Identity()),
		})).
		Add("each", query.ForEach(query.Result("orders").Column(query.Field("sum")), "sum",
			query.NewBatch().Add("copy", query.Insert("notes", map[string]any{"sum": query.Param("sum")})))))
	if err != nil {
		t.Fatal(err)
	}
	if results.Transaction == nil || results.Transaction.Status != "committed" {
		t.Errorf("the transaction is %+v", results.Transaction)
	}
	orders, err := shamir.Decode[[]struct {
		User string `shamir:"user"`
		Sum  int    `shamir:"sum"`
	}](results.Get("orders"))
	if err != nil || len(orders) != 2 || orders[0].User != "Ada" || orders[1].Sum != 30 {
		t.Errorf("the orders are %+v, %v", orders, err)
	}
	if turns := results.Get("each").Turns; len(turns) != 2 || len(turns[1].Get("copy").Rows) != 1 {
		t.Errorf("the turns are %+v", turns)
	}
	notes := mustRun(t, client, db, query.From("notes").Where(query.Field("about").Eq("Ada"))).Rows
	if len(notes) != 1 || notes[0].Fields["first"] != results.Get("adults").Rows[0].ID.String() {
		t.Errorf("the note is %+v", notes)
	}
	if copies := mustRun(t, client, db, query.From("notes").Where(query.Field("sum").Gte(10))).Rows; len(copies) != 2 {
		t.Errorf("the copies are %+v", copies)
	}
}

func TestUpdateAndDeleteWithConditions(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, query.Insert("users",
		map[string]any{"name": "Ada", "age": 37}, map[string]any{"name": "Bo", "age": 40}, map[string]any{"name": "Kim", "age": 12}))
	bo := fetch[user](t, client, db, query.From("users").Where(query.Field("name").Eq("Bo")))

	mustRun(t, client, db, query.Update("users", map[string]any{"checked": true}, query.Field("age").Gte(18)))
	mustRun(t, client, db, query.Update("users", map[string]any{"age": 41}, query.Identity().Eq(bo.ID)))
	mustRun(t, client, db, query.Delete("users", query.And(query.Field("age").Lt(18), query.Field("name").Eq("Kim"))))
	mustRun(t, client, db, query.Delete("users", query.Field("name").Eq("nobody")))

	var got []string
	for _, row := range mustRun(t, client, db, byName("users")).Rows {
		got = append(got, fmt.Sprintf("%v %v %v", row.Fields["name"], row.Fields["age"], row.Fields["checked"]))
	}
	if want := []string{"Ada 37 true", "Bo 41 true"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	// The second one does not hold, so nothing of both is left.
	_, err := client.Execute(patient(t), db, query.NewBatch().Transactional().
		Add("debit", query.Update("users", map[string]any{"age": 0}, query.Field("name").Eq("Ada"))).
		Add("credit", query.Update("users", map[string]any{"age": 1}, query.Field("name").Eq("Ada")),
			query.When(query.Result("debit").Count().Gt(1)), query.AbortOnSkip()))
	wantRefusal(t, "a transaction whose condition does not hold", err, "skip_aborted", shamir.NotApplied)
	if ada := fetch[user](t, client, db, query.From("users").Where(query.Field("name").Eq("Ada"))); *ada.Age != 37 {
		t.Errorf("the transaction has left the age %d", *ada.Age)
	}
}

// Another client drops a repository and makes it again, where the same numbers are other
// fields. This one learns that from the refusal of the server and sends its write once more.
func TestReplacedRepository(t *testing.T) {
	client, other := openAdmin(t), openAdmin(t)
	db := newDatabase(t, client)
	newRepo(t, client, db, "temp", "items")
	insert := func(client *shamir.Client, a, b string) {
		mustRun(t, client, db, query.Insert("items", value.Object{{Name: a, Value: "for " + a}, {Name: b, Value: "for " + b}}).Repo("temp"))
	}
	insert(client, "a", "b")

	mustAdminister(t, other, db, `{"drop_repo": "temp", "cascade": true, "hmac": "confirm"}`)
	newRepo(t, other, db, "temp", "items")
	insert(other, "b", "a")

	insert(client, "a", "b")
	for _, reader := range []*shamir.Client{client, other} {
		rows := mustRun(t, reader, db, query.From("items").Repo("temp")).Rows
		if len(rows) != 2 {
			t.Errorf("read %+v", rows)
		}
		for _, row := range rows {
			if want := map[string]any{"a": "for a", "b": "for b"}; !reflect.DeepEqual(row.Fields, want) {
				t.Errorf("got %v, want %v", row.Fields, want)
			}
		}
	}
}

func TestTwoUsersWithDifferentRights(t *testing.T) {
	const password = "another correct horse battery"
	owner := openAdmin(t)
	db := newDatabase(t, owner, "secrets")
	mustRun(t, owner, db, query.Insert("secrets", map[string]any{"text": "classified"}))
	created, err := owner.Do(patient(t), shamir.NamedJSON(
		`{"op": "create_scram_user", "name": "go_bob", "password": "`+password+`", "roles": [], "hmac": "confirm"}`))
	if err != nil || created.Kind != "user_created" || created.Members["name"] != "go_bob" {
		t.Fatalf("the user is %+v, %v", created, err)
	}

	bob := openClient(t, "tls", "go_bob", password)
	_, err = bob.Run(patient(t), db, query.From("secrets"))
	wantRefusal(t, "a read without the right", err, shamir.ErrAccessDenied, shamir.NotApplied)
	_, err = bob.Run(patient(t), db, query.Insert("secrets", map[string]any{"text": "mine"}))
	wantRefusal(t, "a write without the right", err, shamir.ErrAccessDenied, shamir.NotApplied)
	_, err = administer(t, bob, "default", `{"create_db": "go_bobs"}`)
	wantRefusal(t, "a database of somebody who is no administrator", err, shamir.ErrPermissionDenied, shamir.NotApplied)

	for _, resource := range []string{
		`{"database": "` + db + `"}`, `{"store": ["` + db + `", "main"]}`, `{"table": ["` + db + `", "main", "secrets"]}`,
	} {
		mustAdminister(t, owner, db, `{"chmod": `+resource+`, "mode": 511, "hmac": "confirm"}`)
	}
	if rows := mustRun(t, bob, db, query.From("secrets")).Rows; len(rows) != 1 || rows[0].Fields["text"] != "classified" {
		t.Errorf("bob reads %+v", rows)
	}
	mustRun(t, bob, db, query.Insert("secrets", map[string]any{"text": "mine"}))
	if rows := mustRun(t, owner, db, query.From("secrets")).Rows; len(rows) != 2 {
		t.Errorf("the owner reads %+v", rows)
	}
}

// An operation that destroys something is refused without a confirmation. With one the
// client makes the tag that the server wants.
func TestDestructiveOperation(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "old")
	mustRun(t, client, db, query.Insert("old", map[string]any{"n": 1}))
	_, err := administer(t, client, db, `{"drop_table": "old", "repo": "main"}`)
	wantRefusal(t, "a drop without a confirmation", err, shamir.ErrConfirmationRequired, shamir.NotApplied)
	_, err = administer(t, client, db, `{"drop_table": "old", "repo": "main", "hmac": "`+strings.Repeat("0", 64)+`"}`)
	wantRefusal(t, "a drop with a wrong tag", err, "hmac_mismatch", shamir.NotApplied)
	if rows := mustRun(t, client, db, query.From("old")).Rows; len(rows) != 1 {
		t.Errorf("the refused drops have left %+v", rows)
	}

	dropped, err := shamir.Decode[receipt.Change](
		mustAdminister(t, client, db, `{"drop_table": "old", "repo": "main", "hmac": "confirm"}`).Results.Get("a"))
	if err != nil || dropped.Existed == nil || !*dropped.Existed || dropped.Rest["dropped_table"] != "old" {
		t.Errorf("the receipt is %+v, %v", dropped, err)
	}
	_, err = client.Run(patient(t), db, query.From("old"))
	wantRefusal(t, "a read of the dropped table", err, shamir.ErrUnknownTable, shamir.NotApplied)
	// A second try of the same finds nothing, and may say so without an error.
	again, err := shamir.Decode[receipt.Change](
		mustAdminister(t, client, db, `{"drop_table": "old", "repo": "main", "if_exists": true, "hmac": "confirm"}`).Results.Get("a"))
	if err != nil || again.Existed == nil || *again.Existed {
		t.Errorf("the second receipt is %+v, %v", again, err)
	}
}

func TestLargeReply(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "files")
	const count, size = 60, 100_000
	content := func(i int) []byte { return bytes.Repeat([]byte{byte(i), 0xff}, size/2) }
	records := make([]map[string]any, count)
	for i := range records {
		records[i] = map[string]any{"n": i, "content": content(i)}
	}
	mustRun(t, client, db, query.Insert("files", records...).Returning(query.Field("n")))
	rows := mustRun(t, client, db, query.From("files").OrderBy(query.Field("n").Asc())).Rows
	if len(rows) != count {
		t.Fatalf("read %d records", len(rows))
	}
	for i, row := range rows {
		if got, _ := row.Fields["content"].([]byte); row.Fields["n"] != int64(i) || !bytes.Equal(got, content(i)) {
			t.Fatalf("the record %d has the number %v and %d bytes", i, row.Fields["n"], len(got))
		}
	}
}

// The end of a context ends the waiting. The work goes on in the server until somebody
// cancels it there, by the number that the list of activities shows.
func TestLongQueryThatIsCancelled(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "numbers")
	const count = 10_000
	records := make([]map[string]any, count)
	for i := range records {
		records[i] = map[string]any{"n": i, "text": "a text that no pattern matches"}
	}
	mustRun(t, client, db, query.Insert("numbers", records...).Returning(query.Field("n")))
	turns := make([]int, 1000)
	for i := range turns {
		turns[i] = -1 - i
	}
	// A thousand times all records are read, and none is found.
	long := query.ForEach(turns, "turn", query.NewBatch().Add("none", query.From("numbers").Where(
		query.And(query.Field("text").Like("%nowhere%"), query.Field("n").Eq(query.Param("turn"))))))

	running := func() []receipt.Activity {
		page, err := shamir.Decode[receipt.Activities](mustAdminister(t, client, db, `{"list_activity": true, "scope": "own", "kind": "requests"}`))
		if err != nil {
			t.Fatal(err)
		}
		return page.Page.Rows
	}
	// cancelled ends the only request at work, as soon as it is there.
	cancelled := func() {
		t.Helper()
		end := time.Now().Add(patience)
		rows := running()
		for ; len(rows) == 0; rows = running() {
			if time.Now().After(end) {
				t.Fatal("the long query is not in the list of activities")
			}
			time.Sleep(time.Millisecond)
		}
		reply := mustAdminister(t, client, db, fmt.Sprintf(`{"cancel_request": %d}`, rows[0].Request))
		if reply.Kind != "cancel_outcome" || reply.Members["outcome"] != "cancelled" {
			t.Errorf("the request %+v is %+v", rows[0], reply)
		}
		for ; len(running()) > 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the cancelled query goes on")
			}
		}
	}

	ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	_, err := client.Run(ctx, db, long)
	wantRefusal(t, "a query that nobody waits for", err, shamir.ErrCanceled, shamir.NotApplied)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the error does not say that the deadline has passed: %v", err)
	}
	cancelled()

	failed := make(chan error, 1)
	waits := patient(t)
	go func() {
		_, err := client.Run(waits, db, long)
		failed <- err
	}()
	cancelled()
	wantRefusal(t, "a query that an operator has cancelled", <-failed, "cancelled", shamir.NotApplied)

	// The connection is good for the next request.
	if one := fetch[[]user](t, client, db, query.From("numbers").Limit(1)); len(one) != 1 {
		t.Errorf("read %+v", one)
	}
}
