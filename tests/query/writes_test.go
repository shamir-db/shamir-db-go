package query_test

import (
	"bytes"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// ada has the order of the TypeScript cases, which JavaScript keeps.
var ada = ordered("name", "Ada", "age", 37)

const (
	adaWant    = `{"name": "Ada", "age": 37}`
	insertAda  = `{"insert_into": "users", "values": [` + adaWant + `]}`
	adultsWant = `{"op": "gte", "field": ["age"], "value": 18}`
)

func changeCases() []testCase {
	adults := age.Gte(18)
	source := query.NewBatch().Add("source", users.Select(name))
	return []testCase{
		operation("insert", query.Insert("users", ada), insertAda),
		operation("go: insert a Go map", query.Insert("users", map[string]any{"name": "Ada", "age": 37}),
			`{"insert_into": "users", "values": [{"age": 37, "name": "Ada"}]}`),
		operation("insert two records", query.Insert("users", ada, ordered("name", "Bob")),
			`{"insert_into": "users", "values": [`+adaWant+`, {"name": "Bob"}]}`),
		operation("insert into another repository", query.Insert("users", ada).Repo("second").Returning(age, query.Identity()),
			`{"insert_into": ["second", "users"], "values": [`+adaWant+`], "select": {"fields": ["age", {"identity": true}]}}`),
		operation("go: insert returning whole records", query.Insert("users", ada).Returning(),
			`{"insert_into": "users", "values": [`+adaWant+`], "select": {}}`),
		operation("insert or select on conflict", query.Insert("users", ada).OnConflictSelect(name, age), `{
			"insert_into": "users",
			"values": [`+adaWant+`],
			"on_conflict": {"target": ["name", "age"], "action": "select"}
		}`),
		operation("update", query.Update("users", map[string]any{"name": "Ada"}, adults),
			`{"update": "users", "set": {"name": "Ada"}, "where": `+adultsWant+`}`),
		operation("update returning all", query.Update("users", map[string]any{"name": "Ada"}, adults).
			Repo("second").
			Returning(query.ReturnAll, name).
			ExpectedVersion(math.MaxUint64), `{
				"update": ["second", "users"],
				"set": {"name": "Ada"},
				"where": `+adultsWant+`,
				"select": {"return_mode": "all", "fields": ["name"]},
				"expected_version": {"$u64": "18446744073709551615"}
			}`),
		operation("update returning changed", query.UpdateAll("users", map[string]any{"name": "Ada"}).Returning(query.ReturnChanged),
			`{"update": "users", "set": {"name": "Ada"}, "select": {"return_mode": "changed"}}`),
		operation("update returning unchanged", query.UpdateAll("users", map[string]any{"name": "Ada"}).Returning(query.ReturnUnchanged),
			`{"update": "users", "set": {"name": "Ada"}, "select": {"return_mode": "unchanged"}}`),
		operation("go: update with two conditions", query.Update("users", ada, query.And(adults, name.Exists())), `{
			"update": "users",
			"set": `+adaWant+`,
			"where": {"op": "and", "filters": [`+adultsWant+`, {"op": "exists", "field": ["name"]}]}
		}`),
		operation("upsert", query.Upsert("users", map[string]any{"id": 1}, ordered("id", 1, "name", "Ada", "age", 37)),
			`{"set": "users", "key": {"id": 1}, "value": {"id": 1, "name": "Ada", "age": 37}}`),
		refusedByServer("a key is a map of fields", operation("upsert by a scalar key",
			query.Upsert("users", query.Literal("ada"), ada).Repo("second"),
			`{"set": ["second", "users"], "key": "ada", "value": `+adaWant+`}`)),
		operation("delete", query.Delete("users", adults), `{"delete_from": "users", "where": `+adultsWant+`}`),
		operation("go: delete everything", query.DeleteAll("users"),
			`{"delete_from": "users", "where": {"op": "value_compare", "left": true, "cmp": "eq", "right": true}}`),
		operation("delete returning fields", query.Delete("users", adults).Returning(name).ExpectedVersion(9),
			`{"delete_from": "users", "where": `+adultsWant+`, "select": {"fields": ["name"]}, "expected_version": 9}`),
		operation("delete returning records", query.Delete("users", adults).Repo("second").Returning(),
			`{"delete_from": ["second", "users"], "where": `+adultsWant+`, "select": {}}`),
		operation("go: call with arguments", query.Call("people.reindex", 37, "Ada", nil, query.Fn("datetime/now")),
			`{"call": "people.reindex", "repo": "main", "params": [37, "Ada", null, {"$fn": "datetime/now"}]}`),
		operation("call without arguments", query.Call("people.audit").Repo("second"), `{"call": "people.audit", "repo": "second"}`),
		queries("call with a result", source.Add("audit", query.Call("people.audit", query.Result("source").Column(name))), `{
			"source": {
				"from": "users",
				"select": {"items": [{"type": "field", "path": ["name"]}], "distinct": false}
			},
			"audit": {"call": "people.audit", "repo": "main", "params": [{"$query": "source", "path": "[].name"}]}
		}`),
	}
}

// storedCases write a value both ways: in a record of an insert and by an update.
func storedCases() []testCase {
	var cases []testCase
	for _, stored := range []struct {
		name  string
		value any
		want  string
	}{
		{"null", nil, `null`},
		{"booleans", []any{true, false}, `[true, false]`},
		{
			"integers",
			[]any{0, -1, 127, 128, 255, 256, 65_536, -129, -32_769, int64(1<<53 - 1), int64(-(1<<53 - 1))},
			`[0, -1, 127, 128, 255, 256, 65536, -129, -32769, 9007199254740991, -9007199254740991]`,
		},
		{
			"integers beyond 2^53",
			[]any{int64(1 << 53), int64(-1 << 53), int64(1<<53 + 1), int64(math.MaxInt64), int64(math.MinInt64)},
			`[
				{"$i64": "9007199254740992"}, {"$i64": "-9007199254740992"}, {"$i64": "9007199254740993"},
				{"$i64": "9223372036854775807"}, {"$i64": "-9223372036854775808"}
			]`,
		},
		{"integers beyond i64", []any{uint64(1 << 63), uint64(math.MaxUint64)}, `[{"$u64": "9223372036854775808"}, {"$u64": "18446744073709551615"}]`},
		{"a small bigint", big.NewInt(5), `5`},
		{"floats", []any{1.25, -0.1, 1e-7, 5e-324, 123_456.789}, `[1.25, -0.1, 1e-7, 5e-324, 123456.789]`},
		{"floats given as such", []any{5.0, math.Copysign(0, -1), 1e300}, `[{"$f64": "5"}, {"$f64": "-0"}, {"$f64": "1e+300"}]`},
		{
			"texts",
			[]any{"", "Ада \"Ada\" \\ \n \x00 \U0001f600", strings.Repeat("x", 300)},
			`["", "Ада \"Ada\" \\ \n \u0000 😀", "` + strings.Repeat("x", 300) + `"]`,
		},
		{"the text of a decimal", "12345678901234567890.00100", `"12345678901234567890.00100"`},
		{"bytes", []any{[]byte(nil), []byte{250, 251, 252, 253, 254}}, `[{"$bin": ""}, {"$bin": "-vv8_f4"}]`},
		{"an empty list and an empty map", []any{[]any{}, map[string]any{}}, `[[], {}]`},
		{
			"nested maps",
			map[string]any{
				"42":      "a name, not an id",
				"address": map[string]any{"city": "Z", "zip": []any{1, map[string]any{"id": 2}}},
			},
			`{"42": "a name, not an id", "address": {"city": "Z", "zip": [1, {"id": 2}]}}`,
		},
		{
			"maps that look like tags",
			[]any{
				map[string]any{"$i64": "no tag"}, map[string]any{"$i64": "no tag", "id": 1},
				map[string]any{"$i64": map[string]any{"$i64": nil}},
			},
			`[{"$map": {"$i64": "no tag"}}, {"$i64": "no tag", "id": 1}, {"$map": {"$i64": {"$map": {"$i64": null}}}}]`,
		},
		{"a map with the key $ref", map[string]any{"$ref": "no field"}, `{"$map": {"$ref": "no field"}}`},
		{
			"go: computed values",
			map[string]any{
				"created_at": query.Fn("datetime/now"),
				"name":       query.Fn("strings/concat", email, city, "x", 1.5, nil),
				"score":      query.Apply(query.OpAdd, 1, query.Apply(query.OpNeg, 2)),
				"tags":       []any{query.Cond(query.Literal(2).Gt(1), "yes", "no")},
			},
			`{
				"created_at": {"$fn": "datetime/now"},
				"name": {"$fn": {
					"name": "strings/concat",
					"args": [{"$ref": ["email"]}, {"$ref": ["address", "city"]}, "x", 1.5, null]
				}},
				"score": {"$expr": {"op": "add", "args": [1, {"$expr": {"op": "neg", "args": [2]}}]}},
				"tags": [{"$cond": {
					"if": {"op": "value_compare", "left": 2, "cmp": "gt", "right": 1},
					"then": "yes",
					"else": "no"
				}}]
			}`,
		},
		{
			"go: maps that look like expressions",
			[]any{
				map[string]any{"$fn": "x", "note": 1}, ordered("path", "[0].name", "$query", "adults"),
				map[string]any{"$map": 1}, ordered("$fn", ordered("$expr", 1)),
			},
			`[
				{"$map": {"$fn": "x", "note": 1}}, {"$map": {"path": "[0].name", "$query": "adults"}},
				{"$map": {"$map": 1}}, {"$map": {"$fn": {"$map": {"$expr": 1}}}}
			]`,
		},
		{
			"go: the common slices",
			[]any{[]string{"a", "b"}, []int{1}, []int64{2}, []float64{0.5}, []float32{0.25}, []bool{false}, []map[string]any{{"$i64": 1}, {}}},
			`[["a", "b"], [1], [2], [0.5], [0.25], [false], [{"$map": {"$i64": 1}}, {}]]`,
		},
		{"go: a decimal and a record id", value.List{value.Decimal("0.10"), recordID}, `[{"$dec": "0.10"}, "` + recordText + `"]`},
	} {
		mark := ""
		if inner, own := strings.CutPrefix(stored.name, "go: "); own {
			mark, stored.name = "go: ", inner
		}
		body := map[string]any{"body": stored.value}
		cases = append(cases, operation(mark+"update to "+stored.name, query.UpdateAll("users", body), `{"update": "users", "set": {"body": `+stored.want+`}}`))
		if strings.Contains(stored.want, `{"$map": {"$ref"`) || strings.Contains(stored.want, `{"$map": {"$fn"`) {
			// Insert refuses a word of the server as a field, see TestRefusedComparisons.
			continue
		}
		cases = append(cases, operation(mark+"insert "+stored.name, query.Insert("users", body), `{"insert_into": "users", "values": [{"body": `+stored.want+`}]}`))
	}
	return cases
}

type town struct {
	City string `shamir:"city"`
	Zip  *int32 `shamir:"zip"`
}

type member struct {
	ID    value.RecordID `shamir:"_id"`
	Name  string         `shamir:"name"`
	Phone string         `shamir:"phone,omitzero"`
	Nick  string         `shamir:"nick,nullzero"`
	Home  *town          `shamir:"home"`
	Extra any            `shamir:"extra"`
	Rest  map[string]any `shamir:",rest"`
}

func structCases() []testCase {
	zip := int32(75001)
	bob := member{Name: "Bob"}
	eve := member{
		ID: recordID, Name: "Eve", Phone: "1", Nick: "e", Home: &town{City: "Paris", Zip: &zip},
		Extra: query.Fn("datetime/now"), Rest: map[string]any{"b": true, "zz": query.Param("p")},
	}
	unknown := eve
	unknown.ID, unknown.Rest = value.RecordID{}, nil
	const (
		bobWant  = `{"extra": null, "home": null, "name": "Bob", "nick": null}`
		eveWant  = `{"extra": {"$fn": "datetime/now"}, "home": {"city": "Paris", "zip": 75001}, "name": "Eve", "nick": "e", "phone": "1"}`
		restWant = `{"b": true, "extra": {"$fn": "datetime/now"}, "home": {"city": "Paris", "zip": 75001}, "name": "Eve", "nick": "e", "phone": "1", "zz": {"$param": "p"}}`
	)
	inserts := func(records string) string { return `{"insert_into": "users", "values": [` + records + `]}` }
	return []testCase{
		operation("go: insert a struct", query.Insert("users", bob), inserts(bobWant)),
		operation("go: insert pointers to structs", query.Insert("users", &bob, &unknown), inserts(bobWant+`, `+eveWant)),
		operation("go: insert the structs of a slice", query.Insert("users", []member{bob, unknown}...), inserts(bobWant+`, `+eveWant)),
		operation("go: insert a slice of structs", query.Insert("users", []member{bob, unknown}), inserts(bobWant+`, `+eveWant)),
		operation("go: insert two slices of pointers", query.Insert("users", []*member{&bob}, []*member{&unknown, &bob}),
			inserts(bobWant+`, `+eveWant+`, `+bobWant)),
		operation("go: insert a slice of maps", query.Insert("users", []map[string]any{{"a": 1}, {}}), inserts(`{"a": 1}, {}`)),
		operation("go: insert the slice behind a pointer", query.Insert("users", &[]member{bob, unknown}), inserts(bobWant+`, `+eveWant)),
		operation("go: insert records of several types", query.Insert[any]("users", bob, map[string]any{"a": 1}, []any{ada, &unknown}),
			inserts(bobWant+`, {"a": 1}, `+adaWant+`, `+eveWant)),
		// The id that was read stays behind.
		operation("go: update to a struct", query.UpdateAll("users", member{ID: recordID, Name: "Bob"}), `{"update": "users", "set": `+bobWant+`}`),
		queries("go: upsert a struct", query.NewBatch().Add("all", query.SubBatch(query.NewBatch().Add("a",
			query.Upsert("users", map[string]any{"name": "Eve"}, &eve))).Bind("p", 1)),
			`{"all": {"batch": {"id": 1, "queries": {"a": {"set": "users", "key": {"name": "Eve"}, "value": `+restWant+`}}}, "bind": {"p": 1}}}`),
		// The offset has seconds, which only the text of a time.Time would lose.
		operation("go: a day in a type of its own", query.UpdateAll("users", struct {
			Born day `shamir:"born"`
		}{day{time.Date(1930, time.May, 10, 0, 0, 0, 0, time.FixedZone("AMT", 1172))}}), `{"update": "users", "set": {"born": "1930-05-10"}}`),
		// Its type could not be written, and does not have to be.
		operation("go: a struct with an id of a type of its own", query.Insert("users", struct {
			ID   halfText `shamir:"_id"`
			Name string   `shamir:"name"`
		}{Name: "Ada"}), inserts(`{"name": "Ada"}`)),
		operation("go: a struct around an expression", query.UpdateAll("users", struct{ query.Expr }{query.Literal(map[string]any{"a": 1})}),
			`{"update": "users", "set": {"a": 1}}`),
		operation("go: nil in a map and in a struct", query.UpdateAll("users", map[string]any{
			"bytes": []byte(nil), "list": []string(nil), "object": map[string]any(nil), "structs": []town(nil),
			"struct": struct {
				Any    any            `shamir:"any"`
				Bytes  []byte         `shamir:"bytes"`
				List   []string       `shamir:"list"`
				Object map[string]any `shamir:"object"`
			}{Any: []string(nil)},
		}), `{"update": "users", "set": {
			"bytes": {"$bin": ""}, "list": [], "object": {},
			"struct": {"any": [], "bytes": null, "list": null, "object": null},
			"structs": null
		}}`),
		queries("go: update to a row and to a result", query.NewBatch().
			Add("row", users).
			Add("call", query.Call("people.newest")).
			Add("a", query.UpdateAll("users", query.Result("row").First())).
			Add("b", query.UpdateAll("users", query.Result("call"))), `{
				"row": {"from": "users"},
				"call": {"call": "people.newest", "repo": "main"},
				"a": {"update": "users", "set": {"$query": "row", "path": "[0]"}},
				"b": {"update": "users", "set": {"$query": "call"}}
			}`),
		operation("go: structs inside of a map", query.UpdateAll("users", map[string]any{
			"one": town{City: "Bonn"}, "pointer": &town{City: "Rome"}, "none": (*town)(nil),
			"list": []town{{City: "Bonn"}}, "map": map[string]*town{"b": nil, "a": {City: "Rome"}}, "deep": []any{[1][]town{{{City: "Bonn"}}}},
		}), `{"update": "users", "set": {
			"deep": [[[{"city": "Bonn", "zip": null}]]],
			"list": [{"city": "Bonn", "zip": null}],
			"map": {"a": {"city": "Rome", "zip": null}, "b": null},
			"none": null,
			"one": {"city": "Bonn", "zip": null},
			"pointer": {"city": "Rome", "zip": null}
		}}`),
		// The record id of a struct inside of the record is a field like others.
		operation("go: a struct with an id inside of another one", query.Insert("users", struct {
			Friend struct {
				ID   value.RecordID `shamir:"_id"`
				Name string         `shamir:"name"`
			} `shamir:"friend"`
		}{struct {
			ID   value.RecordID `shamir:"_id"`
			Name string         `shamir:"name"`
		}{recordID, "Ada"}}), inserts(`{"friend": {"_id": "`+recordText+`", "name": "Ada"}}`)),
		operation("go: a struct that looks like a tag", query.UpdateAll("users", struct {
			Inner struct {
				Number string `shamir:"$i64"`
			} `shamir:"inner"`
			Word int `shamir:"$fn"`
		}{Word: 1}), `{"update": "users", "set": {"$map": {"$fn": 1, "inner": {"$map": {"$i64": ""}}}}}`),
		operation("go: a struct with an embedded time that has a name", query.UpdateAll("users", struct {
			time.Time `shamir:"at"`
			Name      string `shamir:"name"`
		}{time.Unix(0, 0).UTC(), "Ada"}), `{"update": "users", "set": {"at": "1970-01-01T00:00:00Z", "name": "Ada"}}`),
		// A type that only wraps another one is the text of that.
		operation("go: a struct around a time", query.UpdateAll("users", struct {
			At struct{ time.Time } `shamir:"at"`
		}{struct{ time.Time }{time.Unix(0, 0).UTC()}}), `{"update": "users", "set": {"at": "1970-01-01T00:00:00Z"}}`),
		operation("go: a zero value by the method IsZero", query.UpdateAll("users", struct {
			Local   time.Time  `shamir:"local,omitzero"`
			Pointer *time.Time `shamir:"pointer,omitzero"`
			Null    time.Time  `shamir:"null,nullzero"`
			Both    []int      `shamir:"both,nullzero,omitzero"`
			Empty   []int      `shamir:"empty,omitzero"`
		}{Local: time.Time{}.Local(), Pointer: new(time.Time), Empty: []int{}}), `{"update": "users", "set": {"empty": [], "null": null}}`),
	}
}

// day is written without a time and an offset.
type day struct{ time.Time }

func (d day) MarshalText() ([]byte, error) { return []byte(d.Format(time.DateOnly)), nil }

func (d *day) UnmarshalText(text []byte) (err error) {
	d.Time, err = time.Parse(time.DateOnly, string(text))
	return err
}

type level string

type origin struct {
	Version uint8     `shamir:"version"`
	Created time.Time `shamir:"created_at"`
}

// everything has a field of each type that Decode reads.
type everything struct {
	origin
	Active   bool                 `shamir:"active"`
	Age      *int                 `shamir:"age"`
	Small    int8                 `shamir:"small"`
	Most     uint64               `shamir:"most"`
	Wait     time.Duration        `shamir:"wait"`
	Level    level                `shamir:"level"`
	Score    float64              `shamir:"score"`
	Share    float32              `shamir:"share"`
	Balance  value.Decimal        `shamir:"balance"`
	Huge     big.Int              `shamir:"huge"`
	Hugest   *big.Int             `shamir:"hugest"`
	Friend   value.RecordID       `shamir:"friend"`
	Friends  []value.RecordID     `shamir:"friends"`
	Key      []byte               `shamir:"key"`
	Digest   [2]byte              `shamir:"digest"`
	Flags    [2]flag              `shamir:"flags"`
	Levels   []level              `shamir:"levels"`
	Pair     [2]int32             `shamir:"pair"`
	Home     town                 `shamir:"home"`
	Others   []*town              `shamir:"others"`
	Counts   map[level]int64      `shamir:"counts"`
	Moments  map[string]time.Time `shamir:"moments"`
	List     value.List           `shamir:"list"`
	Anything any                  `shamir:"anything"`
	Local    func()               `shamir:"-"`
	hidden   int
}

type flag uint8

// A struct gives the same request as the map with the same values, text and bytes.
func TestAStructIsWrittenLikeAMap(t *testing.T) {
	number, created := 37, time.Date(2026, time.March, 1, 9, 30, 0, 5_000_000, time.FixedZone("", 3600))
	given := everything{
		origin: origin{Version: 255, Created: created},
		Active: true, Age: &number, Small: -128, Most: math.MaxUint64, Wait: time.Second, Level: "high", Score: 5, Share: 0.1,
		Balance: "12.50", Huge: *big.NewInt(-5), Hugest: big.NewInt(7), Friend: recordID, Friends: []value.RecordID{recordID, {}},
		Key: []byte{1, 2}, Digest: [2]byte{3, 4}, Flags: [2]flag{5, 6}, Levels: []level{"low", ""}, Pair: [2]int32{7, 8},
		Home: town{City: "Paris"}, Others: []*town{nil, {City: "Bonn"}}, Counts: map[level]int64{"b": 2, "a": 1},
		Moments: map[string]time.Time{"end": created.UTC()}, List: value.List{1, "a"}, Anything: map[string]any{"x": []any{1.5}},
		Local: func() {}, hidden: 1,
	}
	want := map[string]any{
		"version": 255, "created_at": "2026-03-01T09:30:00.005+01:00",
		"active": true, "age": 37, "small": -128, "most": uint64(math.MaxUint64), "wait": int64(time.Second), "level": "high", "score": 5.0, "share": float32(0.1),
		"balance": value.Decimal("12.50"), "huge": -5, "hugest": big.NewInt(7), "friend": recordID, "friends": []any{recordID, value.RecordID{}},
		"key": []byte{1, 2}, "digest": []byte{3, 4}, "flags": []byte{5, 6}, "levels": []string{"low", ""}, "pair": []int{7, 8},
		"home": map[string]any{"city": "Paris", "zip": nil}, "others": []any{nil, map[string]any{"city": "Bonn", "zip": nil}},
		"counts": map[string]any{"a": 1, "b": 2}, "moments": map[string]any{"end": "2026-03-01T08:30:00.005Z"},
		"list": []any{1, "a"}, "anything": map[string]any{"x": []any{1.5}},
	}
	none := map[string]any{}
	for name := range want {
		none[name] = nil
	}
	for name, zero := range map[string]any{
		"version": 0, "created_at": "0001-01-01T00:00:00Z", "active": false, "small": 0, "most": 0, "wait": 0, "level": "", "score": 0.0, "share": 0.0,
		"balance": value.Decimal("0"), "huge": 0, "friend": value.RecordID{}, "digest": []byte{0, 0}, "flags": []byte{0, 0}, "pair": []int{0, 0},
		"home": map[string]any{"city": "", "zip": nil},
	} {
		none[name] = zero
	}
	for name, pair := range map[string][2]query.Operation{
		"insert":                 {query.Insert("users", given), query.Insert("users", want)},
		"insert of a pointer":    {query.Insert("users", &given), query.Insert("users", want)},
		"insert of a slice":      {query.Insert("users", []everything{given, given}), query.Insert("users", want, want)},
		"update":                 {query.UpdateAll("users", given), query.UpdateAll("users", want)},
		"upsert":                 {query.Upsert("users", ada, given), query.Upsert("users", ada, want)},
		"a struct without data":  {query.Insert("users", everything{Balance: "0"}), query.Insert("users", none)},
		"a struct inside of any": {query.Insert("users", map[string]any{"in": []any{&given}}), query.Insert("users", map[string]any{"in": []any{want}})},
	} {
		structs, maps := in(pair[0]), in(pair[1])
		if got, want := namedText(t, structs), namedText(t, maps); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", name, got, want)
		} else if !bytes.Equal(encode(t, lower(t, structs)), encode(t, lower(t, maps))) {
			t.Errorf("%s: the same text has other bytes", name)
		}
	}
}

// Decode reads more kinds than the types of the fields have, and what it has not found is zero.
// A write-back gives each field the kind of its Go type. The guide warns of all this.
func TestWhatAWriteBackChanges(t *testing.T) {
	type kinds struct {
		Price  value.Decimal `shamir:"price"`
		Count  big.Int       `shamir:"count"`
		Share  float64       `shamir:"share"`
		Small  float32       `shamir:"small"`
		Bits   []flag        `shamir:"bits"`
		Bytes  []byte        `shamir:"bytes"`
		Moment time.Time     `shamir:"moment"`
		Age    int           `shamir:"age"`
		Height *int          `shamir:"height"`
		Since  time.Time     `shamir:"since,nullzero"`
		Nick   string        `shamir:"nick,omitzero"`
	}
	read, err := shamir.Decode[kinds](shamir.Row{ID: recordID, Fields: map[string]any{
		"price": int64(20), "count": "123", "share": int64(5), "small": 0.1, "bits": []any{int64(1), int64(2)},
		"bytes": []any{int64(3)}, "moment": "2026-03-01T09:30:00.500Z",
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"price": value.Decimal("20"), "count": 123, "share": 5.0, "small": float64(float32(0.1)), "bits": []byte{1, 2},
		"bytes": []byte{3}, "moment": "2026-03-01T09:30:00.5Z",
		"age": 0, "height": nil, "since": nil,
	}
	if got, want := namedText(t, in(query.UpdateAll("users", read))), namedText(t, in(query.UpdateAll("users", want))); got != want {
		t.Errorf("\ngot  %s\nwant %s", got, want)
	}
}
