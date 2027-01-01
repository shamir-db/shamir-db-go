package live_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
	"github.com/shamir-db/shamir-db-go/value"
)

// knownServers has the pins of the listeners: the first client of each trusts it, and all
// others expect the same key again.
var knownServers pinMemory

type pinMemory struct{ pins sync.Map }

func (m *pinMemory) Pin(_ context.Context, server string) (*shamir.Pin, error) {
	stored, known := m.pins.Load(server)
	if !known {
		return nil, nil
	}
	pin := stored.(shamir.Pin)
	return &pin, nil
}

func (m *pinMemory) Save(_ context.Context, server string, previous *shamir.Pin, pin shamir.Pin) error {
	if previous == nil {
		if _, isKnown := m.pins.LoadOrStore(server, pin); isKnown {
			return shamir.ErrPinChanged
		}
		return nil
	}
	if !m.pins.CompareAndSwap(server, *previous, pin) {
		return shamir.ErrPinChanged
	}
	return nil
}

// openClient opens the public client over one of the listeners. The test closes it.
func openClient(t *testing.T, transport, account, password string) *shamir.Client {
	t.Helper()
	return openClientOf(t, theServer(t), &knownServers, transport, account, password)
}

func openClientOf(t *testing.T, server *livetest.Server, known *pinMemory, transport, account, password string) *shamir.Client {
	t.Helper()
	client := dial(t, server, known, transport, account, password)
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Errorf("%s closes: %v", account, err)
		}
	})
	return client
}

// openUntilRightsChange opens a client of an account whose rights the test changes: the server
// then ends its sessions, so there may be none to close.
func openUntilRightsChange(t *testing.T, account, password string) *shamir.Client {
	t.Helper()
	client := dial(t, theServer(t), &knownServers, "tls", account, password)
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil && !errors.Is(err, shamir.ErrConnection) {
			t.Errorf("%s closes: %v", account, err)
		}
	})
	return client
}

func dial(t *testing.T, server *livetest.Server, known *pinMemory, transport, account, password string) *shamir.Client {
	t.Helper()
	endpoint := server.Endpoints()[transport]
	client, err := shamir.Open(patient(t), endpoint.String(), shamir.Password(account, password),
		shamir.WithPins(known), shamir.TrustNewServer())
	if err != nil {
		t.Fatalf("%s opens over %v: %v", account, endpoint, err)
	}
	return client
}

func openAdmin(t *testing.T) *shamir.Client {
	t.Helper()
	return openClient(t, "tls", superuser, adminPassword)
}

var databases atomic.Int32

// newDatabase makes a database with a repository `main` and these tables.
func newDatabase(t *testing.T, client *shamir.Client, tables ...string) string {
	t.Helper()
	db := fmt.Sprintf("go_client_%d", databases.Add(1))
	mustRun(t, client, "default", ddl.CreateDatabase(db))
	newRepo(t, client, db, "main", tables...)
	return db
}

func newRepo(t *testing.T, client *shamir.Client, db, repo string, tables ...string) {
	t.Helper()
	mustRun(t, client, db, ddl.CreateRepo(repo))
	for _, table := range tables {
		mustRun(t, client, db, ddl.CreateTable(table).Repo(repo))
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
	for transport := range theServer(t).Endpoints() {
		t.Run(transport, func(t *testing.T) {
			client := openClient(t, transport, superuser, adminPassword)
			db := newDatabase(t, client, "users")
			if table := fetch[receipt.Table](t, client, db, ddl.DescribeTable("users")); table.Name != "users" || table.Repo != "main" {
				t.Errorf("the table is %+v", table)
			}

			ada := map[string]any{
				"name": "Ada", "age": 37, "big": uint64(math.MaxUint64), "small": int64(math.MinInt64), "score": 2.5, "whole": 5.0,
				"key": []byte{0, 1, 255}, "active": true, "tags": []any{"a", 7, false}, "home": map[string]any{"city": "Zürich"},
				"$price": 5, "odd": map[string]any{"$i64": "no number"},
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
			ada["age"], ada["tags"], ada["$price"] = int64(37), []any{"a", int64(7), false}, int64(5)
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

type (
	class  string
	digit  uint8
	stages struct {
		Visited []visit `shamir:"visited"`
		Next    *stages `shamir:"next"`
	}
	visit struct {
		City string    `shamir:"city"`
		Days *int32    `shamir:"days"`
		At   time.Time `shamir:"at"`
	}
	// traveller has a field of each type.
	traveller struct {
		stages
		ID       value.RecordID       `shamir:"_id"`
		Name     string               `shamir:"name"`
		Nick     string               `shamir:"nick,nullzero"`
		Phone    string               `shamir:"phone,omitzero"`
		Active   bool                 `shamir:"active"`
		Age      *int                 `shamir:"age"`
		Small    int8                 `shamir:"small"`
		Most     uint64               `shamir:"most"`
		Wait     time.Duration        `shamir:"wait"`
		Class    class                `shamir:"class"`
		Score    float64              `shamir:"score"`
		Share    float32              `shamir:"share"`
		Balance  value.Decimal        `shamir:"balance"`
		Huge     big.Int              `shamir:"huge"`
		Host     netip.Addr           `shamir:"host"`
		Friend   *value.RecordID      `shamir:"friend"`
		Key      []byte               `shamir:"key"`
		Digest   [2]byte              `shamir:"digest"`
		Digits   [2]digit             `shamir:"digits"`
		Classes  []class              `shamir:"classes"`
		Pair     [2]float64           `shamir:"pair"`
		Counts   map[class]int64      `shamir:"counts"`
		Moments  map[string]time.Time `shamir:"moments"`
		List     value.List           `shamir:"list"`
		Anything any                  `shamir:"anything"`
		Rest     map[string]any       `shamir:",rest"`
	}
)

// Structs are written and read as they were, changed, and written back.
func TestStructsAreRecords(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "travellers")
	age, days, friend := 37, int32(-3), value.NewRecordID()
	at := time.Date(2026, time.March, 1, 9, 30, 0, 1, time.UTC)
	given := []traveller{
		{
			stages: stages{Visited: []visit{{City: "Paris", Days: &days, At: at}, {}}, Next: &stages{Next: &stages{}}},
			Name:   "Ada", Nick: "a", Phone: "1", Active: true, Age: &age, Small: math.MinInt8, Most: math.MaxUint64, Wait: -time.Second,
			Class: "first", Score: 5, Share: 0.1, Balance: "12.50", Huge: *big.NewInt(math.MinInt64), Friend: &friend, Key: []byte{0, 255},
			Host: netip.MustParseAddr("10.0.0.1"), Digest: [2]byte{1, 2}, Digits: [2]digit{3, 4}, Classes: []class{"a", ""},
			Pair:   [2]float64{math.Copysign(0, -1), 1},
			Counts: map[class]int64{"$i64": 1, "b": 2}, Moments: map[string]time.Time{"end": at}, List: value.List{int64(1), "b", nil},
			Anything: map[string]any{"list": []any{int64(1), 1.5, uint64(math.MaxUint64), []byte{1}, map[string]any{"$map": true}}},
			Rest:     map[string]any{"more": []any{}, "none": nil},
		},
		{Name: "Bo", Balance: "0", Rest: map[string]any{}},
		{
			stages: stages{Visited: []visit{}}, Name: "Kim", Balance: "0", Friend: new(value.RecordID), Key: []byte{}, Classes: []class{},
			Counts: map[class]int64{}, Moments: map[string]time.Time{}, List: value.List{}, Anything: []any{}, Rest: map[string]any{},
		},
	}
	mustRun(t, client, db, query.Insert("travellers", given))
	read := fetch[[]traveller](t, client, db, byName("travellers"))
	if len(read) != len(given) {
		t.Fatalf("read %d records", len(read))
	}
	for i, want := range given {
		want.ID = read[i].ID
		if want.ID == (value.RecordID{}) || !reflect.DeepEqual(read[i], want) {
			t.Errorf("record %d:\ngot  %+v\nwant %+v", i, read[i], want)
		}
	}
	// Zero and minus zero are equal, so it takes another look.
	if pair := read[0].Pair; !math.Signbit(pair[0]) {
		t.Errorf("minus zero became %v", pair[0])
	}
	_, err := client.Run(patient(t), db, query.Insert("travellers", read[0]))
	wantRefusal(t, "a record that was read as a new one", err, shamir.ErrInvalid, shamir.NotApplied)

	// What was read whole, and nobody has changed, is written back without a change.
	before := mustRun(t, client, db, byName("travellers")).Rows
	for _, same := range read {
		mustRun(t, client, db, query.Update("travellers", same, isNamed(same.Name)))
	}
	if after := mustRun(t, client, db, byName("travellers")).Rows; !reflect.DeepEqual(after, before) {
		t.Errorf("after the write-back\ngot  %+v\nwant %+v", after, before)
	} else if pair := after[0].Fields["pair"].([]any); !math.Signbit(pair[0].(float64)) {
		t.Errorf("after the write-back minus zero is %v", pair[0])
	}

	_, err = client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
		found, err := tx.Run(ctx, query.From("travellers").Where(isNamed("Ada")))
		if err != nil {
			return err
		}
		ada, err := shamir.Decode[traveller](found)
		if err != nil {
			return err
		}
		ada.Age, ada.Nick, ada.Phone, ada.Visited = nil, "", "", nil
		_, err = tx.Execute(ctx, query.NewBatch().
			Add("changed", query.Update("travellers", &ada, isNamed("Ada"))).
			Add("added", query.Upsert("travellers", map[string]any{"name": "Eve"}, traveller{Name: "Eve", Balance: "1"})))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := mustRun(t, client, db, byName("travellers")).Rows
	if len(rows) != 4 || rows[0].ID != read[0].ID || rows[2].Fields["name"] != "Eve" {
		t.Fatalf("the records are %+v", rows)
	}
	// A field that is left out stays, and one that is null is there.
	for name, want := range map[string]any{"phone": "1", "nick": nil, "age": nil, "visited": nil, "score": 5.0, "more": []any{}} {
		if got, isThere := rows[0].Fields[name]; !isThere || !reflect.DeepEqual(got, want) {
			t.Errorf("after the change %s is %v, want %v", name, got, want)
		}
	}
	for i, name := range []string{"_id", "phone"} {
		if got, isThere := rows[2*i].Fields[name]; isThere {
			t.Errorf("%v has the field %s, %v", rows[2*i].Fields["name"], name, got)
		}
	}
}

// A struct sets all of its fields, those that the read has not asked for too: the guide warns of
// that. The fields that it does not have stay.
func TestWriteBackOfAPart(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Ada", "age": 37, "town": "Paris"}))
	part := fetch[user](t, client, db, query.From("users").Select(query.Field("name")))
	if part.Name != "Ada" || part.Age != nil {
		t.Fatalf("the part is %+v", part)
	}
	mustRun(t, client, db, query.Update("users", part, isNamed("Ada")))
	rows := mustRun(t, client, db, query.From("users")).Rows
	if want := map[string]any{"name": "Ada", "age": nil, "town": "Paris"}; len(rows) != 1 || !reflect.DeepEqual(rows[0].Fields, want) {
		t.Errorf("got %+v, want %v", rows, want)
	}
}

// A row of another operation sets its fields in one round trip. It has them only when it was read
// whole, and a list of rows is no record.
func TestUpdateToARowOfAResult(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, query.Insert("users",
		map[string]any{"name": "Ada", "age": 37, "home": map[string]any{"city": "Paris"}, "most": uint64(math.MaxUint64)},
		map[string]any{"name": "Kim", "age": 12, "nick": "k"}))
	copied := func(source query.Query, changes any) error {
		_, err := client.Execute(patient(t), db, query.NewBatch().
			Add("source", source).
			Add("copy", query.Update("users", changes, isNamed("Kim"))))
		return err
	}
	source := query.From("users").Where(isNamed("Ada"))
	for name, err := range map[string]error{
		"all rows as the changes":             copied(source, query.Result("source")),
		"a row of chosen columns as the same": copied(source.Select(query.Field("age")), query.Result("source").First()),
	} {
		if !errors.Is(err, shamir.ErrValidation) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if err := copied(source, query.Result("source").First()); err != nil {
		t.Fatal(err)
	}
	rows := mustRun(t, client, db, query.From("users").Where(query.Field("nick").Eq("k"))).Rows
	want := map[string]any{"name": "Ada", "age": int64(37), "home": map[string]any{"city": "Paris"}, "most": uint64(math.MaxUint64), "nick": "k"}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0].Fields, want) {
		t.Errorf("got %+v, want %v", rows, want)
	}
}

func TestTransactionErrorOutcomes(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "orders")
	mustRun(t, client, db, query.Insert("orders", map[string]any{"number": 1, "total": 30}))
	check := func(name string, err error, code shamir.Code) {
		t.Helper()
		var failure *shamir.Error
		if !errors.As(err, &failure) || failure.Code != code || failure.Outcome != shamir.NotApplied {
			t.Errorf("%s: got %v, want %s and not applied", name, err, code)
		}
	}

	_, err := client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
		result, err := tx.Run(ctx, query.From("orders").Where(query.Field("number").Eq(999)))
		if err != nil {
			return err
		}
		_, err = shamir.Decode[struct {
			Number int `shamir:"number"`
		}](result)
		return err
	})
	check("missing record through Transact", err, shamir.ErrNotFound)

	callbackReturned := &shamir.Error{Code: shamir.ErrDecode, Message: "callback failed", Outcome: shamir.Applied}
	_, err = client.Transact(patient(t), db, func(context.Context, *shamir.Tx) error { return callbackReturned })
	var callbackCopy *shamir.Error
	if err != callbackReturned || !errors.As(err, &callbackCopy) || callbackCopy != callbackReturned || callbackCopy.Outcome != shamir.Applied {
		t.Errorf("Transact callback error is %+v, original is %+v", callbackCopy, callbackReturned)
	}

	_, err = client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
		result, err := tx.Run(ctx, query.From("orders"))
		if err != nil {
			return err
		}
		_, err = shamir.Decode[struct {
			Total string `shamir:"total"`
		}](result)
		return err
	})
	check("misfit through Transact", err, shamir.ErrDecode)

	tx, err := client.Begin(patient(t), db)
	if err != nil {
		t.Fatal(err)
	}
	result, err := tx.Run(patient(t), query.From("orders"))
	if err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatal(err)
	}
	row := result.Rows[0]
	decodeMisfit := func(answer shamir.Answer) *shamir.Error {
		_, err := shamir.Decode[struct {
			Total string `shamir:"total"`
		}](answer)
		var failure *shamir.Error
		errors.As(err, &failure)
		return failure
	}
	if failure := decodeMisfit(result); failure == nil || failure.Outcome != shamir.NotApplied {
		t.Errorf("manual transaction while open: %v", failure)
	}
	if err := tx.Rollback(patient(t)); err != nil {
		t.Fatal(err)
	}
	if failure := decodeMisfit(result); failure == nil || failure.Outcome != shamir.NotApplied {
		t.Errorf("manual transaction result after rollback: %v", failure)
	}
	if failure := decodeMisfit(row); failure == nil || failure.Outcome != shamir.NotApplied {
		t.Errorf("manual transaction copied row after rollback: %v", failure)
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

	// The server has no condition on the record id: it takes the id by a request of its own,
	// and a change needs a field that is the only one of its value.
	mustRun(t, client, db, query.Update("users", map[string]any{"checked": true}, query.Field("age").Gte(18)))
	mustRun(t, client, db, query.Update("users", map[string]any{"age": 41}, query.Field("name").Eq(bo.Name)))
	mustRun(t, client, db, query.Delete("users", query.And(query.Field("age").Lt(18), query.Field("name").Eq("Kim"))))
	mustRun(t, client, db, query.Delete("users", query.Field("name").Eq("nobody")))

	var got []string
	for _, row := range mustRun(t, client, db, byName("users")).Rows {
		got = append(got, fmt.Sprintf("%v %v %v", row.Fields["name"], row.Fields["age"], row.Fields["checked"]))
	}
	if want := []string{"Ada 37 true", "Bo 41 true"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	reply, err := client.Do(patient(t), query.GetRecordRequest(db, "main", "users", bo.ID))
	if err != nil {
		t.Fatal(err)
	}
	if same, err := shamir.Decode[user](reply); err != nil || same.Name != "Bo" || *same.Age != 41 {
		t.Errorf("the record %v is %+v, %v", bo.ID, same, err)
	}

	// The second one does not hold, so nothing of both is left.
	_, err = client.Execute(patient(t), db, query.NewBatch().Transactional().
		Add("debit", query.Update("users", map[string]any{"age": 0}, query.Field("name").Eq("Ada"))).
		Add("credit", query.Update("users", map[string]any{"age": 1}, query.Field("name").Eq("Ada")),
			query.When(query.Result("debit").Count().Gt(1)), query.AbortOnSkip()))
	wantRefusal(t, "a transaction whose condition does not hold", err, "skip_aborted", shamir.NotApplied)
	if ada := fetch[user](t, client, db, query.From("users").Where(query.Field("name").Eq("Ada"))); *ada.Age != 37 {
		t.Errorf("the transaction has left the age %d", *ada.Age)
	}
}

// Another client drops a repository and makes it again, where the same numbers are other
// fields. This one learns that from the refusal of the server and sends its write once more. Whether
// it is another repository, or the server was only started again, tells the name of its history.
func TestReplacedRepository(t *testing.T) {
	client, other := openAdmin(t), openAdmin(t)
	db := newDatabase(t, client)
	newRepo(t, client, db, "temp", "items")
	insert := func(client *shamir.Client, a, b string) {
		mustRun(t, client, db, query.Insert("items", value.Object{{Name: a, Value: "for " + a}, {Name: b, Value: "for " + b}}).Repo("temp"))
	}
	lineage := func() string {
		return fetch[receipt.Repo](t, other, db, ddl.DescribeRepo("temp")).LineageID
	}
	insert(client, "a", "b")
	before := lineage()

	mustRun(t, other, db, ddl.DropRepo("temp").Cascade().Confirm())
	newRepo(t, other, db, "temp", "items")
	insert(other, "b", "a")
	if after := lineage(); before == "" || after == "" || after == before {
		t.Errorf("the history was %q, and that of the new repository is %q", before, after)
	}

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
	created, err := owner.Do(patient(t), admin.CreateScramUserRequest("go_bob", password).Confirm())
	if err != nil || created.Kind != "user_created" || created.Members["name"] != "go_bob" {
		t.Fatalf("the user is %+v, %v", created, err)
	}

	bob := openClient(t, "tls", "go_bob", password)
	_, err = bob.Run(patient(t), db, query.From("secrets"))
	wantRefusal(t, "a read without the right", err, shamir.ErrAccessDenied, shamir.NotApplied)
	_, err = bob.Run(patient(t), db, query.Insert("secrets", map[string]any{"text": "mine"}))
	wantRefusal(t, "a write without the right", err, shamir.ErrAccessDenied, shamir.NotApplied)
	_, err = bob.Run(patient(t), "default", ddl.CreateDatabase("go_bobs"))
	wantRefusal(t, "a database of somebody who is no administrator", err, shamir.ErrPermissionDenied, shamir.NotApplied)

	for _, resource := range []admin.Resource{admin.Database(db), admin.Repo(db, "main"), admin.Table(db, "main", "secrets")} {
		mustRun(t, owner, db, admin.Chmod(resource, 0o777).Confirm())
	}
	if rows := mustRun(t, bob, db, query.From("secrets")).Rows; len(rows) != 1 || rows[0].Fields["text"] != "classified" {
		t.Errorf("bob reads %+v", rows)
	}
	mustRun(t, bob, db, query.Insert("secrets", map[string]any{"text": "mine"}))
	if rows := mustRun(t, owner, db, query.From("secrets")).Rows; len(rows) != 2 {
		t.Errorf("the owner reads %+v", rows)
	}

	// The journal of the repository, its history and its tables are for a superuser, whatever the
	// rights say. A subscription reads the journal too, under the rights of the table.
	// What the server tells about itself is for a superuser too.
	for _, op := range []query.Operation{
		ddl.DescribeRepo("main"), ddl.CreateTable("more"), ddl.DropTable("secrets").Confirm(),
		admin.ReadLog(), admin.ReadLog().Source(admin.LogFile), admin.ReadAudit(), admin.ServerMetrics(),
	} {
		_, err := bob.Run(patient(t), db, op)
		wantRefusal(t, fmt.Sprintf("%v of somebody who is no superuser", op), err, shamir.ErrPermissionDenied, shamir.NotApplied)
	}
	var refusal error
	for _, err := range bob.ChangesSince(db, 0).Commits(patient(t)) {
		refusal = err
	}
	wantRefusal(t, "the journal for somebody who is no superuser", refusal, shamir.ErrPermissionDenied, shamir.NotApplied)
	secrets := subscribe(t, bob, db, query.Subscribe(query.Watch("secrets")).FromVersion(0))
	if got, want := nextEvents(t, secrets, 2), []string{"put <nil> <nil>", "put <nil> <nil>"}; !slices.Equal(got, want) {
		t.Errorf("bob hears %q, want %q", got, want)
	}
}

// An operation that destroys something is refused without a confirmation. With one the
// client makes the tag that the server wants.
func TestDestructiveOperation(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "old")
	mustRun(t, client, db, query.Insert("old", map[string]any{"n": 1}))
	_, err := client.Run(patient(t), db, ddl.DropTable("old"))
	wantRefusal(t, "a drop without a confirmation", err, shamir.ErrConfirmationRequired, shamir.NotApplied)
	_, err = client.Do(patient(t), asText(db, `{"drop_table": "old", "repo": "main", "hmac": "`+strings.Repeat("0", 64)+`"}`))
	wantRefusal(t, "a drop with a wrong tag", err, "hmac_mismatch", shamir.NotApplied)
	if rows := mustRun(t, client, db, query.From("old")).Rows; len(rows) != 1 {
		t.Errorf("the refused drops have left %+v", rows)
	}

	dropped := fetch[receipt.Change](t, client, db, ddl.DropTable("old").Confirm())
	if dropped.Existed == nil || !*dropped.Existed || dropped.Rest["dropped_table"] != "old" {
		t.Errorf("the receipt is %+v", dropped)
	}
	_, err = client.Run(patient(t), db, query.From("old"))
	wantRefusal(t, "a read of the dropped table", err, shamir.ErrUnknownTable, shamir.NotApplied)
	// A second try of the same finds nothing, and may say so without an error.
	if again := fetch[receipt.Change](t, client, db, ddl.DropTable("old").IfExists().Confirm()); again.Existed == nil || *again.Existed {
		t.Errorf("the second receipt is %+v", again)
	}
}

// asText is a request with one operation as somebody writes it who has no builder.
func asText(db, operation string) shamir.NamedJSON {
	return shamir.NamedJSON(`{"op": "execute", "query_version": 5, "db": "` + db + `", "batch": {"id": 1, "queries": {"a": ` + operation + `}}}`)
}

// The server says of some refusals only that they are one, and has the reason in its log. The
// error of the client says so, and what the reason may be.
func TestARefusalWithoutAReason(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	_, err := client.Run(patient(t), db, query.Insert("users", map[string]any{"$fn": 1}))
	wantRefusal(t, "a field name that the builder knows", err, shamir.ErrInvalid, shamir.NotApplied)
	_, err = client.Do(patient(t), asText(db, `{"insert_into": "users", "values": [{"$map": {"$fn": 1}}]}`))
	wantRefusal(t, "the same as text", err, shamir.ErrValidation, shamir.NotApplied)
	if err == nil || !strings.Contains(err.Error(), "a field name that the server keeps for itself") || !strings.Contains(err.Error(), "its log") {
		t.Errorf("the error does not help: %v", err)
	}
}

// Reading a schema, changing one rule, setting the complete schema, and reading it again.
func TestSchemaRuleReadChangeSetRead(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "settings")
	mustRun(t, client, db, ddl.SetTableSchema("settings",
		ddl.Rule(query.Field("state"), ddl.String).Default("open"),
		ddl.Rule(query.Field("note"), ddl.String).Nullable(),
	))
	before := fetch[receipt.Schema](t, client, db, ddl.GetTableSchema("settings"))
	if len(before.Rules) != 2 {
		t.Fatalf("initial schema rules: %+v", before.Rules)
	}
	rules := make([]ddl.FieldRule, len(before.Rules))
	for i, read := range before.Rules {
		rule, err := ddl.RuleFromReceipt(read)
		if err != nil {
			t.Fatalf("convert rule %d: %v", i, err)
		}
		if len(read.Path) == 1 && read.Path[0] == "note" {
			rule = rule.Required()
		}
		rules[i] = rule
	}
	mustRun(t, client, db, ddl.SetTableSchema("settings", rules...).ExpectedVersion(before.SchemaVersion))
	after := fetch[receipt.Schema](t, client, db, ddl.GetTableSchema("settings"))
	if after.SchemaVersion <= before.SchemaVersion || len(after.Rules) != 2 {
		t.Fatalf("updated schema: before=%+v after=%+v", before, after)
	}
	seen := map[string]bool{}
	for _, read := range after.Rules {
		if len(read.Path) != 1 {
			continue
		}
		switch read.Path[0] {
		case "state":
			seen["state"] = true
			if !read.HasDefault || read.Default != "open" {
				t.Errorf("state default was not preserved: %+v", read)
			}
		case "note":
			seen["note"] = true
			if read.Required == nil || !*read.Required || read.Nullable == nil || !*read.Nullable {
				t.Errorf("note nullability or required flag was not changed: %+v", read)
			}
		}
	}
	for _, path := range []string{"state", "note"} {
		if !seen[path] {
			t.Errorf("schema path %q was not encountered in %+v", path, after.Rules)
		}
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
	number := query.Field("n")
	mustRun(t, client, db, query.Insert("numbers", records...).Returning(number))
	// For each of the records all of them are read, and none is found. That takes far longer
	// than the test looks at it, and the server ends it after 30 seconds. The list is a
	// result, because one that is written here counts against query.MaxQueries.
	turns := query.MaxIterations(count)
	long := query.NewBatch().Limits(turns).
		Add("numbers", query.From("numbers")).
		Add("none", query.ForEach(query.Result("numbers").Column(number), "turn", query.NewBatch().Limits(turns).
			Add("found", query.From("numbers").Where(
				query.And(query.Field("text").Like("%nowhere%"), number.Eq(query.Param("turn")))))))
	begin := func(ctx context.Context) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := client.Execute(ctx, db, long)
			done <- err
		}()
		return done
	}

	// Far below the 500 requests a second that the server takes from a session.
	const between = 20 * time.Millisecond
	running := func() []receipt.Activity {
		t.Helper()
		return fetch[receipt.Activities](t, client, db, admin.ListActivity(admin.Own, admin.Requests)).Page.Rows
	}
	// nothing waits until the server works on nothing of this client.
	nothing := func() {
		t.Helper()
		for end := time.Now().Add(patience); len(running()) > 0; time.Sleep(between) {
			if time.Now().After(end) {
				t.Fatal("the server still works on a request")
			}
		}
	}
	// begun gives the number of the query once the server works on it. A query that ends
	// before that ends the test too.
	begun := func(done <-chan error) uint64 {
		t.Helper()
		for {
			if rows := running(); len(rows) > 0 {
				return rows[0].Request
			}
			select {
			case err := <-done:
				t.Fatalf("the long query has ended before anybody saw it: %v", err)
			case <-time.After(between):
			}
		}
	}
	cancel := func(request uint64) {
		t.Helper()
		if got := fetch[receipt.Cancelled](t, client, db, admin.CancelRequest(request)); got.Outcome != "cancelled" {
			t.Errorf("the request %d is %q", request, got.Outcome)
		}
		nothing()
	}

	nothing()
	ctx, leave := context.WithCancel(patient(t))
	defer leave()
	done := begin(ctx)
	request := begun(done)
	leave()
	err := peer.Soon(t, "the end of the call", done)
	wantRefusal(t, "a query that nobody waits for", err, shamir.ErrCanceled, shamir.NotApplied)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the error does not say that the context has ended: %v", err)
	}
	if rows := running(); len(rows) != 1 || rows[0].Request != request {
		t.Errorf("the server works on %+v, want the request %d", rows, request)
	}
	cancel(request)

	done = begin(patient(t))
	cancel(begun(done))
	wantRefusal(t, "a query that an operator has cancelled", peer.Soon(t, "the answer to the cancelled query", done), "cancelled", shamir.NotApplied)

	// The connection is good for the next request.
	if rows := mustRun(t, client, db, query.From("numbers").Limit(1)).Rows; len(rows) != 1 {
		t.Errorf("read %+v", rows)
	}
}
