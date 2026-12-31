package shamir_test

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

var ada = value.RecordID{15: 7}

func rows(rows ...map[string]any) *shamir.Result {
	result := &shamir.Result{Alias: "people", Rows: []shamir.Row{}}
	for _, fields := range rows {
		result.Rows = append(result.Rows, shamir.Row{ID: ada, Fields: fields})
	}
	return result
}

type address struct {
	City string `shamir:"city"`
	Zip  *int32 `shamir:"zip"`
}

type stamps struct {
	Created time.Time `shamir:"created_at"`
	Version uint8     `shamir:"version"`
}

type level string

type person struct {
	stamps
	ID       value.RecordID   `shamir:"_id"`
	Name     string           `shamir:"name"`
	Nick     string           `shamir:"nick,nullzero"`
	Age      *int             `shamir:"age"`
	Level    level            `shamir:"level"`
	Score    float64          `shamir:"score"`
	Share    float32          `shamir:"share"`
	Balance  value.Decimal    `shamir:"balance"`
	Huge     big.Int          `shamir:"huge"`
	Friend   *value.RecordID  `shamir:"friend"`
	Key      []byte           `shamir:"key"`
	Digest   [2]byte          `shamir:"digest"`
	Home     address          `shamir:"home"`
	Others   []address        `shamir:"others"`
	Counts   map[string]int64 `shamir:"counts"`
	Anything any              `shamir:"anything"`
	Rest     map[string]any   `shamir:",rest"`
	Local    func()           `shamir:"-"`
	hidden   int
}

func TestDecodeARecord(t *testing.T) {
	got, err := shamir.Decode[person](rows(map[string]any{
		"name": "Ada", "nick": nil, "age": int64(37), "level": "high", "score": int64(5), "share": 0.1,
		"balance": "12.50", "huge": uint64(math.MaxUint64), "friend": ada.String(), "key": []byte{1, 2}, "digest": []byte{3, 4},
		"home":   map[string]any{"city": "Paris", "zip": nil, "street": "not asked for"},
		"others": []any{map[string]any{"city": "Bonn", "zip": int64(53)}, map[string]any{}},
		"counts": map[string]any{"a": int64(1)}, "anything": []any{int64(1), "b"},
		"created_at": "2026-12-30T10:00:00Z", "version": int64(255), "later": true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	age, zip, friend := 37, int32(53), ada
	var huge big.Int
	huge.SetUint64(math.MaxUint64)
	want := person{
		stamps: stamps{Created: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC), Version: 255},
		ID:     ada, Name: "Ada", Age: &age, Level: "high", Score: 5, Share: 0.1, Balance: "12.50", Huge: huge, Friend: &friend,
		Key: []byte{1, 2}, Digest: [2]byte{3, 4}, Home: address{City: "Paris"}, Others: []address{{City: "Bonn", Zip: &zip}, {}},
		Counts: map[string]int64{"a": 1}, Anything: []any{int64(1), "b"}, Rest: map[string]any{"later": true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if got.hidden != 0 {
		t.Error("a field that is not exported was written")
	}
}

func TestDecodeSchemaDefaultPresenceRoundTrips(t *testing.T) {
	got, err := shamir.Decode[receipt.Schema](&shamir.Result{Receipt: map[string]any{
		"get_table_schema": "settings", "repo": "main", "schema_version": uint64(4),
		"schema": []any{
			map[string]any{"path": []any{"missing"}, "type": "any"},
			map[string]any{"path": []any{"null"}, "type": "any", "nullable": true, "default": nil},
			map[string]any{"path": []any{"set"}, "type": "any", "default": "ready"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Rules[0].HasDefault || !got.Rules[1].HasDefault || got.Rules[1].Default != nil ||
		got.Rules[1].Nullable == nil || !*got.Rules[1].Nullable ||
		!got.Rules[2].HasDefault || got.Rules[2].Default != "ready" {
		t.Fatalf("decoded defaults: absent=%+v explicit-null=%+v value=%+v", got.Rules[0], got.Rules[1], got.Rules[2])
	}

	rules := make([]ddl.FieldRule, len(got.Rules))
	for i, read := range got.Rules {
		rule := ddl.Rule(query.Path(read.Path...), ddl.FieldType(read.Type))
		if read.Nullable != nil && *read.Nullable {
			rule = rule.Nullable()
		}
		if read.HasDefault {
			rule = rule.Default(read.Default)
		}
		rules[i] = rule
	}
	body, err := query.ExecuteRequest("db", query.NewBatch().Add("rules", ddl.SetTableSchema("settings", rules...).ExpectedVersion(got.SchemaVersion))).Named()
	if err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	batch, ok := request["batch"].(map[string]any)
	if !ok {
		t.Fatalf("request has no batch: %s", body)
	}
	queries, ok := batch["queries"].(map[string]any)
	if !ok {
		t.Fatalf("batch has no queries: %s", body)
	}
	setSchema, ok := queries["rules"].(map[string]any)
	if !ok {
		t.Fatalf("query has no schema set: %s", body)
	}
	records, ok := setSchema["schema"].([]any)
	if !ok || len(records) != 3 {
		t.Fatalf("schema rules are %#v", setSchema["schema"])
	}
	absent, ok := records[0].(map[string]any)
	if !ok {
		t.Fatalf("first rule is %#v", records[0])
	}
	explicitNull, ok := records[1].(map[string]any)
	if !ok {
		t.Fatalf("second rule is %#v", records[1])
	}
	if version, ok := setSchema["expected_version"].(float64); !ok || version != 4 {
		t.Errorf("schema version was not carried into the set: %#v", setSchema["expected_version"])
	}
	if _, found := absent["default"]; found {
		t.Errorf("absent default was written: %#v", absent)
	}
	if value, found := explicitNull["default"]; !found || value != nil {
		t.Errorf("explicit null default was not written: %#v", explicitNull)
	}
	if nullable, found := explicitNull["nullable"]; !found || nullable != true {
		t.Errorf("nullable was not written: %#v", explicitNull)
	}
	withValue, ok := records[2].(map[string]any)
	if !ok || withValue["default"] != "ready" {
		t.Errorf("explicit value default was not written: %#v", records[2])
	}
}

func TestDecodeWholeResults(t *testing.T) {
	two := rows(map[string]any{"name": "Ada"}, map[string]any{"name": "Bo"})
	people, err := shamir.Decode[[]person](two)
	if err != nil || len(people) != 2 || people[1].Name != "Bo" || people[1].ID != ada {
		t.Errorf("got %+v, %v", people, err)
	}
	pointers, err := shamir.Decode[[]*person](two)
	if err != nil || len(pointers) != 2 || pointers[0].Name != "Ada" {
		t.Errorf("got %+v, %v", pointers, err)
	}
	maps, err := shamir.Decode[[]map[string]any](two)
	if err != nil || !reflect.DeepEqual(maps, []map[string]any{{"name": "Ada"}, {"name": "Bo"}}) {
		t.Errorf("got %+v, %v", maps, err)
	}
	none, err := shamir.Decode[[]person](rows())
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("no records are %#v, %v", none, err)
	}
	one, err := shamir.Decode[*person](two.Rows[1])
	if err != nil || one.Name != "Bo" {
		t.Errorf("a row became %+v, %v", one, err)
	}
	// A field of that name takes the place of the record id.
	own, err := shamir.Decode[struct {
		ID string `shamir:"_id"`
	}](rows(map[string]any{"_id": "own"}))
	if err != nil || own.ID != "own" {
		t.Errorf("got %+v, %v", own, err)
	}

	count, err := shamir.Decode[int64](&shamir.Result{Value: int64(3)})
	if err != nil || count != 3 {
		t.Errorf("the value of a function is %d, %v", count, err)
	}
	change, err := shamir.Decode[receipt.Change](&shamir.Result{Receipt: map[string]any{"dropped_table": "t", "existed": true}})
	if err != nil || change.Existed == nil || !*change.Existed || change.Created != nil || change.Rest["dropped_table"] != "t" {
		t.Errorf("the receipt is %+v, %v", change, err)
	}
	opened, err := shamir.Decode[receipt.SessionsEnded](&shamir.Reply{Kind: "sessions_ended", Members: map[string]any{"count": int64(2)}})
	if err != nil || opened.Count != 2 {
		t.Errorf("the reply is %+v, %v", opened, err)
	}
	page, err := shamir.Decode[[]person](&shamir.Reply{Kind: "cursor_page", Page: two})
	if err != nil || len(page) != 2 {
		t.Errorf("the page is %+v, %v", page, err)
	}
}

func TestDecodeSaysWhatDoesNotFit(t *testing.T) {
	field := func(name string, v any) *shamir.Result { return rows(map[string]any{name: v}) }
	decode := func(from shamir.Answer) error {
		_, err := shamir.Decode[person](from)
		return err
	}
	const secret = "secret"
	corrupt := field("name", "Ada")
	corrupt.Corrupt = []shamir.CorruptRecord{{Table: "users"}}
	for _, test := range []struct {
		name  string
		err   error
		code  shamir.Code
		place string
		says  string
	}{
		{"null", decode(field("name", nil)), shamir.ErrDecode, `field "name"`, "null does not fit a string"},
		{"a float", decode(field("age", 1.5)), shamir.ErrDecode, `field "age"`, "a float does not fit a int"},
		{"an integer that is too large", decode(field("version", int64(256))), shamir.ErrDecode, `field "version"`, "an integer does not fit a uint8"},
		{"a negative one", decode(field("version", int64(-1))), shamir.ErrDecode, `field "version"`, "an integer does not fit a uint8"},
		{"an inexact float", decode(field("score", int64(1<<53+1))), shamir.ErrDecode, `field "score"`, "an integer does not fit a float64"},
		{"the largest integer", decode(field("score", int64(math.MaxInt64))), shamir.ErrDecode, `field "score"`, "an integer does not fit"},
		{"a float32", decode(field("share", 1e300)), shamir.ErrDecode, `field "share"`, "a float does not fit a float32"},
		{"a text for a number", decode(field("age", secret)), shamir.ErrDecode, `field "age"`, "a text does not fit"},
		{"bytes for a text", decode(field("name", []byte(secret))), shamir.ErrDecode, `field "name"`, "bytes (6) does not fit"},
		{"a float for a decimal", decode(field("balance", 1.5)), shamir.ErrDecode, `field "balance"`, "a float is no exact decimal"},
		{"a text for a decimal", decode(field("balance", secret)), shamir.ErrDecode, `field "balance"`, "a text is no exact decimal"},
		{"a text for an integer", decode(field("huge", secret)), shamir.ErrDecode, `field "huge"`, "a text is no integer"},
		{"a text for a record id", decode(field("friend", secret)), shamir.ErrDecode, `field "friend"`, "a text is no record id"},
		{"a text for a time", decode(field("created_at", secret)), shamir.ErrDecode, `field "created_at"`, "the text is no time.Time"},
		{"an integer for a time", decode(field("created_at", int64(1))), shamir.ErrDecode, `field "created_at"`, "an integer does not fit a time.Time"},
		{"bytes of another length", decode(field("digest", []byte{1})), shamir.ErrDecode, `field "digest"`, "1 bytes do not fit"},
		{"a list for an object", decode(field("home", []any{})), shamir.ErrDecode, `field "home"`, "a list does not fit"},
		{"an object for a list", decode(field("others", map[string]any{})), shamir.ErrDecode, `field "others"`, "an object does not fit"},
		{"a place inside", decode(field("others", []any{map[string]any{}, map[string]any{"zip": secret}})), shamir.ErrDecode,
			`field "others", item 1, field "zip"`, "a text does not fit a int32"},
		{"a place in a map", decode(field("counts", map[string]any{"a": secret})), shamir.ErrDecode, `field "counts", field "a"`, "a text does not fit a int64"},
		{"no record", decode(rows()), shamir.ErrNotFound, "", "there is no record"},
		{"two records", decode(rows(nil, nil)), shamir.ErrDecode, "", "there are 2 records"},
		{"no result", decode((*shamir.Result)(nil)), shamir.ErrDecode, "", "there is no result"},
		{"absent alias", decode((&shamir.Results{}).Get("missing")), shamir.ErrDecode, "", "there is no result"},
		{"no reply", decode((*shamir.Reply)(nil)), shamir.ErrDecode, "", "there is no reply"},
		{"nothing", decode(nil), shamir.ErrDecode, "", "nothing to decode"},
		{"a batch", decode(&shamir.Reply{Kind: "batch", Results: &shamir.Results{}}), shamir.ErrDecode, "", "a batch has a result for each operation"},
		{"a skipped operation", decode(&shamir.Result{Skipped: true}), shamir.ErrDecode, "", "was skipped"},
		{"records that the server could not read", decode(corrupt), shamir.ErrDecode, "", "could not read 1 records"},
		{"a batch inside", decode(&shamir.Result{Results: &shamir.Results{}}), shamir.ErrDecode, "", "decode those of its Results"},
		{"a loop without a turn", decode(&shamir.Result{Turns: []*shamir.Results{}}), shamir.ErrDecode, "", "the results of its Turns"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var failure *shamir.Error
			if !errors.As(test.err, &failure) || !errors.Is(test.err, test.code) {
				t.Fatalf("got %v, want %s", test.err, test.code)
			}
			if failure.Place != test.place || !strings.Contains(failure.Message, test.says) {
				t.Errorf("got %q at %q, want %q at %q", failure.Message, failure.Place, test.says, test.place)
			}
			wantOutcome := shamir.Applied
			if test.name == "no result" || test.name == "absent alias" || test.name == "no reply" || test.name == "nothing" {
				wantOutcome = shamir.OutcomeUnknown
			}
			if failure.Outcome != wantOutcome || failure.Retryable {
				t.Errorf("the request itself has run: %+v", failure)
			}
			if strings.Contains(test.err.Error(), secret) {
				t.Errorf("the error shows a value: %v", test.err)
			}
		})
	}
	_, err := shamir.Decode[[]person](rows(map[string]any{}, map[string]any{"name": int64(1)}))
	var failure *shamir.Error
	if !errors.As(err, &failure) || failure.Place != `row 1, field "name"` {
		t.Errorf("got %v", err)
	}
}

// texted is a struct for a record that is read from a text elsewhere.
type texted struct {
	Name string `shamir:"name"`
}

func (*texted) UnmarshalText([]byte) error { return errors.New("this is no text") }

// The tags decide how a record is read, also where the type can be read from a text.
func TestDecodeByTheTags(t *testing.T) {
	from := rows(map[string]any{"name": "Ada"})
	if own, err := shamir.Decode[[]texted](from); err != nil || own[0].Name != "Ada" {
		t.Errorf("got %+v, %v", own, err)
	}
	if promoted, err := shamir.Decode[struct {
		time.Time
		Name string `shamir:"name"`
	}](from); err != nil || promoted.Name != "Ada" {
		t.Errorf("got %+v, %v", promoted, err)
	}
}

// The option omitzero is for writing. It stands beside the other one in any order.
func TestDecodeWithTheOptionsOfWriting(t *testing.T) {
	type digit uint8
	type counted struct {
		Name   string   `shamir:"name,omitzero"`
		Nick   string   `shamir:"nick,omitzero,nullzero"`
		Mail   string   `shamir:"mail,nullzero,omitzero"`
		Digits [2]digit `shamir:"digits,omitzero"`
	}
	got, err := shamir.Decode[counted](rows(map[string]any{"name": "Ada", "nick": nil, "mail": nil, "digits": []byte{1, 2}}))
	if want := (counted{Name: "Ada", Digits: [2]digit{1, 2}}); err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	if _, err := shamir.Decode[counted](rows(map[string]any{"name": nil})); !errors.Is(err, shamir.ErrDecode) {
		t.Errorf("null for a field without nullzero: %v", err)
	}
}

// A type that Decode cannot use is refused, whatever the record has.
func TestDecodeRefusesTypes(t *testing.T) {
	from := rows(map[string]any{"name": "Ada"})
	for name, test := range map[string]struct {
		decode func() error
		says   string
	}{
		"without a tag": {func() error { _, err := shamir.Decode[struct{ Name string }](from); return err }, "has no name"},
		"an unknown option": {func() error {
			_, err := shamir.Decode[struct {
				Name string `shamir:"name,nullzero,other"`
			}](from)
			return err
		}, `unknown option "other"`},
		"an option of package json": {func() error {
			_, err := shamir.Decode[struct {
				Name string `shamir:"name,omitempty"`
			}](from)
			return err
		}, `the option "omitempty": write omitzero`},
		"twice the same": {func() error {
			_, err := shamir.Decode[struct {
				A string `shamir:"name"`
				B string `shamir:"name"`
			}](from)
			return err
		}, `two fields`},
		"a rest that is no map": {func() error {
			_, err := shamir.Decode[struct {
				Rest map[string]string `shamir:",rest"`
			}](from)
			return err
		}, "for the rest"},
		"a pointer to a struct that is embedded": {func() error {
			_, err := shamir.Decode[struct {
				*stamps
				Name string `shamir:"name"`
			}](from)
			return err
		}, "embeds a pointer"},
		"nothing for a record": {func() error {
			_, err := shamir.Decode[struct{ hidden string }](from)
			return err
		}, "no field with a tag"},
		"a time":          {func() error { _, err := shamir.Decode[time.Time](from); return err }, "the struct time.Time has no field with a tag"},
		"a large integer": {func() error { _, err := shamir.Decode[*big.Int](from); return err }, "the struct big.Int has no field with a tag"},
		"a list of times": {func() error { _, err := shamir.Decode[[]time.Time](from); return err }, "the struct time.Time has no field with a tag"},
		"a record id":     {func() error { _, err := shamir.Decode[value.RecordID](from); return err }, "an object is no record id"},
		"a skipped call": {func() error {
			_, err := shamir.Decode[*int](&shamir.Result{Skipped: true})
			return err
		}, "was skipped"},
		"a function": {func() error {
			_, err := shamir.Decode[struct {
				Name func() `shamir:"name"`
			}](from)
			return err
		}, "does not fit a func()"},
	} {
		if err := test.decode(); !errors.Is(err, shamir.ErrDecode) || !strings.Contains(err.Error(), test.says) {
			t.Errorf("%s: got %v, want %q", name, err, test.says)
		}
	}
}
