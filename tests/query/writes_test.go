package query_test

import (
	"math"
	"math/big"
	"strings"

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
			[]any{0, -1, 127, 128, 255, 256, 65_536, -129, -32_769, 1<<53 - 1, -(1<<53 - 1)},
			`[0, -1, 127, 128, 255, 256, 65536, -129, -32769, 9007199254740991, -9007199254740991]`,
		},
		{
			"integers beyond 2^53",
			[]any{1 << 53, -1 << 53, 1<<53 + 1, int64(math.MaxInt64), int64(math.MinInt64)},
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
