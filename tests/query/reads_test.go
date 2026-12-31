package query_test

import (
	"encoding/json"
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// recordID has the text recordText.
var recordID = value.RecordID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

const recordText = "8DfbjXLth7APvt3qQPgtf"

var (
	age   = query.Field("age")
	name  = query.Field("name")
	score = query.Field("score")
	tags  = query.Field("tags")
	email = query.Field("email")
	city  = query.Path("address", "city")
	users = query.From("users")
)

func power(exponent uint) *big.Int { return new(big.Int).Lsh(big.NewInt(1), exponent) }

func filterCases() []testCase {
	return []testCase{
		where("read eq", age.Eq(30), `{"op": "eq", "field": ["age"], "value": 30}`),
		where("read ne", city.Ne("Z"), `{"op": "ne", "field": ["address", "city"], "value": "Z"}`),
		where("read gt", age.Gt(18), `{"op": "gt", "field": ["age"], "value": 18}`),
		where("read gte", age.Gte(18), `{"op": "gte", "field": ["age"], "value": 18}`),
		where("read lt", age.Lt(90), `{"op": "lt", "field": ["age"], "value": 90}`),
		where("read lte", age.Lte(90), `{"op": "lte", "field": ["age"], "value": 90}`),
		where("read in", age.In(18, 30, 42), `{"op": "in", "field": ["age"], "values": [18, 30, 42]}`),
		where("go: in a slice", age.In(query.List([]int32{18, 30})...), `{"op": "in", "field": ["age"], "values": [18, 30]}`),
		where("read not_in", age.NotIn(0, 1), `{"op": "not_in", "field": ["age"], "values": [0, 1]}`),
		where("read like", name.Like("A%"), `{"op": "like", "field": ["name"], "pattern": "A%"}`),
		where("read i_like", name.ILike("a%"), `{"op": "i_like", "field": ["name"], "pattern": "a%"}`),
		where("read regex", name.Regex("^[A-Z]"), `{"op": "regex", "field": ["name"], "pattern": "^[A-Z]"}`),
		where("read is_null", name.IsNull(), `{"op": "is_null", "field": ["name"]}`),
		where("read is_not_null", name.IsNotNull(), `{"op": "is_not_null", "field": ["name"]}`),
		where("read exists", name.Exists(), `{"op": "exists", "field": ["name"]}`),
		where("read not_exists", email.NotExists(), `{"op": "not_exists", "field": ["email"]}`),
		where("read contains", tags.Contains("blue"), `{"op": "contains", "field": ["tags"], "value": "blue"}`),
		where("read contains_any", tags.ContainsAny("blue", "green"), `{"op": "contains_any", "field": ["tags"], "values": ["blue", "green"]}`),
		where("read contains_all", tags.ContainsAll("blue", "green"), `{"op": "contains_all", "field": ["tags"], "values": ["blue", "green"]}`),
		where("read between", age.Between(18, 65), `{"op": "between", "field": ["age"], "from": 18, "to": 65}`),
		where("read fts", query.Field("body").FTS("red fox", query.MatchAny()), `{"op": "fts", "field": ["body"], "query": "red fox", "mode": "or"}`),
		where("read fts with a limit", query.Field("body").FTS("red fox", query.TextLimit(5)),
			`{"op": "fts", "field": ["body"], "query": "red fox", "mode": "and", "limit": 5}`),
		where("read vector_similarity",
			query.Field("embedding").VectorSimilarity([]float32{0.1, 1, -2.5}, 5, query.EfSearch(64), query.Oversample(2)),
			`{"op": "vector_similarity", "field": ["embedding"], "query": [0.1, 1, -2.5], "k": 5, "ef_search": 64, "oversample": 2}`),
		where("read vector_similarity of floats that look like integers",
			query.Field("embedding").VectorSimilarity([]float32{1, 1 << 60, float32(math.Copysign(0, -1))}, 5),
			`{"op": "vector_similarity", "field": ["embedding"], "query": [1, {"$f64": "1152921500000000000"}, {"$f64": "-0"}], "k": 5}`),
		where("go: vector_similarity with numbers of every size",
			query.Field("embedding").VectorSimilarity([]float32{16777216, 1e10, 1e20, float32(math.Copysign(0, -1)), 1e-7}, 1, nil, query.Oversample(1.5)),
			`{
				"op": "vector_similarity",
				"field": ["embedding"],
				"query": [16777216, 10000000000, {"$f64": "100000000000000000000"}, {"$f64": "-0"}, 1e-7],
				"k": 1,
				"oversample": 1.5
			}`),
		refusedByServer("a computed comparison takes no further arguments", where("go: computed with an argument", name.Computed("trim", 2).Eq("ada"),
			`{"op": "computed", "expr_op": "trim", "field": ["name"], "cmp": "eq", "value": "ada", "expr_args": [2]}`)),
		where("go: computed with every comparison", query.And(
			name.Computed("lower").Ne("ada"), name.Computed("length").Gt(1), name.Computed("length").Gte(2),
			name.Computed("length").Lt(9), name.Computed("length").Lte(8),
		), `{"op": "and", "filters": [
			{"op": "computed", "expr_op": "lower", "field": ["name"], "cmp": "ne", "value": "ada"},
			{"op": "computed", "expr_op": "length", "field": ["name"], "cmp": "gt", "value": 1},
			{"op": "computed", "expr_op": "length", "field": ["name"], "cmp": "gte", "value": 2},
			{"op": "computed", "expr_op": "length", "field": ["name"], "cmp": "lt", "value": 9},
			{"op": "computed", "expr_op": "length", "field": ["name"], "cmp": "lte", "value": 8}
		]}`),
		where("go: two fields", name.Eq(email), `{"op": "eq", "field": ["name"], "value": {"$ref": ["email"]}}`),
		where("read and, or, not", query.And(query.Or(age.Eq(30), age.Eq(31)), query.Not(name.IsNull())), `{
			"op": "and",
			"filters": [
				{"op": "or", "filters": [
					{"op": "eq", "field": ["age"], "value": 30},
					{"op": "eq", "field": ["age"], "value": 31}
				]},
				{"op": "not", "filter": {"op": "is_null", "field": ["name"]}}
			]
		}`),
		where("read value_compare eq", query.Literal(1).Eq(2), `{"op": "value_compare", "left": 1, "cmp": "eq", "right": 2}`),
		where("read value_compare ne", query.Literal(1).Ne(2), `{"op": "value_compare", "left": 1, "cmp": "ne", "right": 2}`),
		where("read value_compare gt", query.Literal(1).Gt(2), `{"op": "value_compare", "left": 1, "cmp": "gt", "right": 2}`),
		where("read value_compare gte", query.Literal(1).Gte(2), `{"op": "value_compare", "left": 1, "cmp": "gte", "right": 2}`),
		where("read value_compare lt", query.Literal(1).Lt(2), `{"op": "value_compare", "left": 1, "cmp": "lt", "right": 2}`),
		where("read value_compare lte", query.Literal(1).Lte(2), `{"op": "value_compare", "left": 1, "cmp": "lte", "right": 2}`),
		where("go: a name with a dot is one field", query.Field("address.city").Exists(), `{"op": "exists", "field": ["address.city"]}`),
		operation("go: several conditions in one list", users.Where(age.Gte(18), age.Lt(65)).Where(name.Exists()), `{
			"from": "users",
			"where": {"op": "and", "filters": [
				{"op": "gte", "field": ["age"], "value": 18},
				{"op": "lt", "field": ["age"], "value": 65},
				{"op": "exists", "field": ["name"]}
			]}
		}`),
		operation("go: conditions and alternatives", users.Where(age.Eq(1)).OrWhere(age.Eq(2)).OrWhere(age.Eq(3)).Where(name.Exists()), `{
			"from": "users",
			"where": {"op": "and", "filters": [
				{"op": "or", "filters": [
					{"op": "eq", "field": ["age"], "value": 1},
					{"op": "eq", "field": ["age"], "value": 2},
					{"op": "eq", "field": ["age"], "value": 3}
				]},
				{"op": "exists", "field": ["name"]}
			]}
		}`),
		operation("go: no conditions", users.Where(), `{"from": "users"}`),
	}
}

// literal compares the field `score` with a value.
func literal(name string, given any, want string) testCase {
	return where(name, score.Eq(given), `{"op": "eq", "field": ["score"], "value": `+want+`}`)
}

// arguments gives several values to a function, whose result is compared.
func arguments(name string, given []any, want string) testCase {
	return literal(name, query.Fn("a/f", given...), `{"$fn": {"name": "a/f", "args": `+want+`}}`)
}

func literalCases() []testCase {
	beyond := new(big.Int).Add(power(64), big.NewInt(1))
	return []testCase{
		literal("read literal null", nil, `null`),
		literal("read literal bool", true, `true`),
		literal("read literal int", int64(1<<53-1), `9007199254740991`),
		literal("read literal int beyond 2^53", int64(-1<<53), `{"$i64": "-9007199254740992"}`),
		literal("read literal least i64", int64(math.MinInt64), `{"$i64": "-9223372036854775808"}`),
		literal("read literal float", 1.25, `1.25`),
		literal("read literal whole float", 5.0, `{"$f64": "5"}`),
		literal("read literal bytes", []byte{1, 2, 3}, `{"$bin": "AQID"}`),
		literal("read literal text", "Ada", `"Ada"`),
		literal("read literal text of the greatest u64", uint64(math.MaxUint64), `{"$u64": "18446744073709551615"}`),
		literal("read literal text of an integer beyond 64 bits", beyond, `{"$big": "18446744073709551617"}`),
		arguments("go: literal of a list", []any{[]any{nil, true, 3, []any{1.5}}}, `[[null, true, 3, [1.5]]]`),
		arguments("go: literal of the common slices",
			[]any{[]string{"a"}, []int{1}, []int64{2}, []float64{0.5}, []bool{true}, []string(nil)},
			`[["a"], [1], [2], [0.5], [true], []]`),
		arguments("go: literal of a number that json has read",
			[]any{json.Number("5"), json.Number("-0"), json.Number("0.5"), json.Number("1e3"), json.Number("9223372036854775808"), json.Number("18446744073709551616")},
			`[5, 0, 0.5, {"$f64": "1000"}, {"$u64": "9223372036854775808"}, {"$big": "18446744073709551616"}]`),
		arguments("go: literal of every integer type",
			[]any{int8(-8), int16(-16), int32(-32), int64(-64), uint(1), uint8(8), uint16(16), uint32(32), uint64(64)},
			`[-8, -16, -32, -64, 1, 8, 16, 32, 64]`),
		arguments("go: literal of floats",
			[]any{float32(0.5), 5.0, math.Copysign(0, -1), 1e21, 1e-7, -0.25},
			`[0.5, {"$f64": "5"}, {"$f64": "-0"}, {"$f64": "1e+21"}, 1e-7, -0.25]`),
		arguments("go: literal of big integers",
			[]any{*big.NewInt(7), big.NewInt(-7), power(63), new(big.Int).Neg(power(64))},
			`[7, -7, {"$u64": "9223372036854775808"}, {"$big": "-18446744073709551616"}]`),
		literal("go: literal of a decimal", value.Decimal("-0.10"), `{"$dec": "-0.10"}`),
		literal("go: literal of a record id", recordID, `"`+recordText+`"`),
		arguments("go: literal of a list value", []any{value.List{1, "x"}}, `[[1, "x"]]`),
		literal("go: literal of an integer beyond i64", power(63), `{"$u64": "9223372036854775808"}`),
		literal("go: literal of a constant expression", query.Literal("x"), `"x"`),
	}
}

func expressionCases() []testCase {
	cases := []testCase{
		where("read $ref", age.Eq(query.Path("address", "zip")), `{"op": "eq", "field": ["age"], "value": {"$ref": ["address", "zip"]}}`),
		where("go: $fn", query.Field("created_at").Lt(query.Fn("datetime/now")), `{"op": "lt", "field": ["created_at"], "value": {"$fn": "datetime/now"}}`),
		where("go: $fn with arguments", name.Eq(query.Fn("strings/concat", "A", email, query.Fn("datetime/now"))), `{
			"op": "eq",
			"field": ["name"],
			"value": {"$fn": {"name": "strings/concat", "args": ["A", {"$ref": ["email"]}, {"$fn": "datetime/now"}]}}
		}`),
		where("read $cond", score.Eq(query.Cond(age.Gte(65), "senior", query.Cond(age.Gte(18), "adult", nil))), choice),
		where("go: choices", score.Eq(query.Choose([]query.Choice{
			{If: age.Gte(65), Then: "senior"},
			{If: age.Gte(18), Then: "adult"},
		}, nil)), choice),
		where("go: no choice", score.Eq(query.Choose(nil, "other")), `{"op": "eq", "field": ["score"], "value": "other"}`),
	}
	unary := map[query.ExprOp]bool{
		query.OpNeg: true, query.OpLower: true, query.OpUpper: true, query.OpTrim: true, query.OpLength: true, query.OpNot: true,
	}
	for _, op := range []query.ExprOp{
		query.OpAdd, query.OpSub, query.OpMul, query.OpDiv, query.OpMod, query.OpNeg, query.OpConcat, query.OpLower,
		query.OpUpper, query.OpTrim, query.OpLength, query.OpAnd, query.OpOr, query.OpNot, query.OpEq, query.OpNe,
		query.OpGt, query.OpGte, query.OpLt, query.OpLte,
	} {
		applied, args := query.Apply(op, age, 2), `[{"$ref": ["age"]}, 2]`
		if unary[op] {
			applied, args = query.Apply(op, age), `[{"$ref": ["age"]}]`
		}
		cases = append(cases, where("read $expr "+string(op), score.Eq(applied),
			`{"op": "eq", "field": ["score"], "value": {"$expr": {"op": "`+string(op)+`", "args": `+args+`}}}`))
	}
	return cases
}

var smallRequestBenchmarkBytes []byte

// BenchmarkSmallRequest compares the named request-building and numeric wire-encoding stages.
// CI does not run benchmarks.
func BenchmarkSmallRequest(b *testing.B) {
	b.Run("BuildAndName", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			request := query.ExecuteRequest("app", query.NewBatch().Add("users", query.From("users").Where(query.Field("age").Eq(18))))
			body, err := request.Named()
			if err != nil {
				b.Fatal(err)
			}
			smallRequestBenchmarkBytes = body
		}
	})

	b.Run("WireEncode", func(b *testing.B) {
		b.ReportAllocs()
		request := query.ExecuteRequest("app", query.NewBatch().Add("users", query.From("users").Where(query.Field("age").Eq(18))))
		lowered := lower(b, request)
		names := named.Names{}
		for i, wanted := range lowered.Wanted() {
			dictionary := named.Dictionary{Incarnation: [16]byte{byte(i + 1)}, IDs: map[string]uint64{}}
			for at, field := range wanted.Fields {
				dictionary.IDs[field.Name] = uint64(at + 1)
			}
			names[wanted.Repo] = dictionary
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			encoded, err := lowered.Encode(names)
			if err != nil {
				b.Fatal(err)
			}
			smallRequestBenchmarkBytes = encoded.Body
		}
	})
}

const choice = `{"op": "eq", "field": ["score"], "value": {"$cond": {
	"if": {"op": "gte", "field": ["age"], "value": 65},
	"then": "senior",
	"else": {"$cond": {
		"if": {"op": "gte", "field": ["age"], "value": 18},
		"then": "adult",
		"else": null
	}}
}}}`

// reference reads `source` by an operation that compares `age` with a part of its result.
func reference(name string, source query.Query, part any, sourceWant, partWant string) testCase {
	return queries("read $query "+name, query.NewBatch().Add("source", source).Add("reader", users.Where(age.Eq(part))),
		`{"source": `+sourceWant+`, "reader": {"from": "users", "where": {"op": "eq", "field": ["age"], "value": `+partWant+`}}}`)
}

// least reads the users whose age is at least the parameter `least`.
func least() query.Batch {
	return query.NewBatch().Add("found", users.Where(age.Gte(query.Param("least"))))
}

const leastWant = `{"id": 1, "queries": {"found": {
	"from": "users",
	"where": {"op": "gte", "field": ["age"], "value": {"$param": "least"}}
}}}`

func referenceCases() []testCase {
	source := query.Result("@source")
	return []testCase{
		reference("of a field of a row", users, source.Row(0).Field(age),
			`{"from": "users"}`, `{"$query": "@source", "path": "[0].age"}`),
		reference("of a column", users.Select(age.As("years")), source.Column(query.Field("years")),
			`{"from": "users", "select": {"items": [{"type": "field", "path": ["age"], "alias": "years"}], "distinct": false}}`,
			`{"$query": "@source", "path": "[].years"}`),
		reference("of the record ids", users, source.Column(query.Identity()), `{"from": "users"}`, `{"$query": "@source", "path": "[]._id"}`),
		reference("of the number of records", users, source.Count(), `{"from": "users"}`, `{"$query": "@source", "path": "count"}`),
		reference("of records by their long name", users, source.Path("records[1].score"),
			`{"from": "users"}`, `{"$query": "@source", "path": "records[1].score"}`),
		reference("of another repository", users.Repo("second"), source.First().Field(age),
			`{"from": ["second", "users"]}`, `{"$query": "@source", "path": "[0].age"}`),
		queries("go: $query of a whole row and of a nested field", query.NewBatch().
			Add("reader", users.Where(tags.In(
				query.Fn("a/f", query.Result("source"), query.Result("source").Row(2)), query.Result("source").Row(0).Field(city),
			))).
			Add("source", users), `{
				"reader": {
					"from": "users",
					"where": {"op": "in", "field": ["tags"], "values": [
						{"$fn": {"name": "a/f", "args": [{"$query": "source"}, {"$query": "source", "path": "[2]"}]}},
						{"$query": "source", "path": "[0].address.city"}
					]}
				},
				"source": {"from": "users"}
			}`),
		queries("go: $query of what a call gives", query.NewBatch().
			Add("one", query.Call("f")).
			Add("all", query.SubBatch(query.NewBatch().Add("inner", query.Call("g")))).
			Add("reader", users.Where(age.In(query.Result("one"), query.Result("one").Row(0), query.Result("all").Path("@inner")))), `{
				"one": {"call": "f", "repo": "main"},
				"all": {"batch": {"id": 1, "queries": {"inner": {"call": "g", "repo": "main"}}}},
				"reader": {
					"from": "users",
					"where": {"op": "in", "field": ["age"], "values": [
						{"$query": "one"}, {"$query": "one", "path": "[0]"}, {"$query": "all", "path": "@inner"}
					]}
				}
			}`),
		queries("read $query into a nested batch", query.NewBatch().
			Add("nested", query.SubBatch(least()).Bind("least", 18)).
			Add("reader", users.Where(age.Eq(query.Result("nested").Path("found[0].age")))), `{
				"nested": {"batch": `+leastWant+`, "bind": {"least": 18}},
				"reader": {
					"from": "users",
					"where": {"op": "eq", "field": ["age"], "value": {"$query": "nested", "path": "found[0].age"}}
				}
			}`),
		queries("read $query into a loop", query.NewBatch().
			Add("loop", query.ForEach([]any{18, 65}, "least", least())).
			Add("reader", users.Where(age.Eq(query.Result("loop").Path("[1].found.count")))), `{
				"loop": {"over": [18, 65], "bind_row": "least", "for_each": `+leastWant+`},
				"reader": {
					"from": "users",
					"where": {"op": "eq", "field": ["age"], "value": {"$query": "loop", "path": "[1].found.count"}}
				}
			}`),
	}
}

// columns selects columns of the table `users`; want are the items.
func columns(name string, want string, items ...query.Selection) testCase {
	return operation(name, users.Select(items...), `{"from": "users", "select": {"items": `+want+`, "distinct": false}}`)
}

func selectionCases() []testCase {
	return []testCase{
		operation("read select all", users.SelectAll(), `{"from": "users", "select": {"items": [{"type": "all"}], "distinct": false}}`),
		operation("go: select all again", users.Select(age).SelectAll().Distinct(), `{"from": "users", "select": {"items": [{"type": "all"}], "distinct": true}}`),
		operation("go: distinct records", users.Distinct(), `{"from": "users", "select": {"items": [{"type": "all"}], "distinct": true}}`),
		operation("go: select in two steps", users.SelectAll().Select(age).Select(name), `{
			"from": "users",
			"select": {"items": [{"type": "field", "path": ["age"]}, {"type": "field", "path": ["name"]}], "distinct": false}
		}`),
		operation("read select distinct", users.Select(name).Distinct(),
			`{"from": "users", "select": {"items": [{"type": "field", "path": ["name"]}], "distinct": true}}`),
		columns("read select fields", `[
			{"type": "field", "path": ["age"], "alias": "years"},
			{"type": "field", "path": ["address", "city"]},
			{"type": "field", "path": {"identity": true}, "alias": "key"}
		]`, age.As("years"), city, query.Identity().As("key")),
		columns("read select count_all", `[{"type": "count_all"}]`, query.CountAll()),
		columns("read select count", `[{"type": "aggregate", "func": "count", "field": ["age"], "distinct": true, "alias": "age_count"}]`,
			query.Count(age).Distinct().As("age_count")),
		columns("read select sum", `[{"type": "aggregate", "func": "sum", "field": ["age"], "distinct": false, "alias": "age_sum"}]`,
			query.Sum(age).As("age_sum")),
		columns("read select avg", `[{"type": "aggregate", "func": "avg", "field": ["age"], "distinct": false, "alias": "age_avg"}]`,
			query.Avg(age).As("age_avg")),
		columns("read select min", `[{"type": "aggregate", "func": "min", "field": ["age"], "distinct": false, "alias": "age_min"}]`,
			query.Min(age).As("age_min")),
		columns("read select max", `[{"type": "aggregate", "func": "max", "field": ["age"], "distinct": false, "alias": "age_max"}]`,
			query.Max(age).As("age_max")),
		columns("read select an aggregate of the row", `[{"type": "aggregate", "func": "count", "field": null, "distinct": false}]`,
			query.Count(query.Star())),
		columns("read select an aggregate of a value", `[{
			"type": "aggregate",
			"func": "max",
			"field": null,
			"distinct": false,
			"input": {"$expr": {"op": "add", "args": [{"$ref": ["age"]}, 1]}}
		}]`, query.Max(query.Apply(query.OpAdd, age, 1))),
		columns("read select an aggregate of the value null", `[
			{"type": "aggregate", "func": "count", "field": null, "distinct": false, "input": null},
			{"type": "aggregate_fn", "name": "median", "field": null, "args": [], "distinct": false, "input": null}
		]`, query.Count(query.Literal(nil)), query.AggregateFn("median", query.Literal(nil))),
		columns("read select aggregate_fn", `[{"type": "aggregate_fn", "name": "percentile", "field": ["age"], "args": [0.9], "distinct": false}]`,
			query.AggregateFn("percentile", age, 0.9)),
		columns("go: select aggregate_fn of a value", `[{
			"type": "aggregate_fn",
			"name": "median",
			"field": null,
			"args": [],
			"distinct": true,
			"input": {"$fn": {"name": "math/abs", "args": [{"$ref": ["age"]}]}},
			"alias": "middle"
		}]`, query.AggregateFn("median", query.Fn("math/abs", age)).Distinct().As("middle")),
		columns("go: select function", `[
			{"type": "function", "name": "strings/upper", "args": [{"$ref": ["name"]}], "alias": "loud"},
			{"type": "function", "name": "datetime/now", "args": []}
		]`, query.Fn("strings/upper", name).As("loud"), query.Fn("datetime/now")),
		columns("read select expr", `[{"type": "expr", "expr": {
			"op": "add",
			"left": {
				"op": "sub",
				"left": {"op": "field", "path": ["age"]},
				"right": {"op": "literal", "value": 1}
			},
			"right": {
				"op": "mul",
				"left": {
					"op": "div",
					"left": {"op": "field", "path": ["total"]},
					"right": {"op": "literal", "value": 3}
				},
				"right": {"op": "literal", "value": 1.5}
			}
		}}]`, query.Apply(query.OpAdd,
			query.Apply(query.OpSub, age, 1),
			query.Apply(query.OpMul, query.Apply(query.OpDiv, query.Field("total"), 3), 1.5))),
		columns("read select constants", `[
			{"type": "expr", "expr": {"op": "literal", "value": null}, "alias": "nothing"},
			{"type": "expr", "expr": {"op": "literal", "value": false}, "alias": "no"},
			{"type": "expr", "expr": {"op": "literal", "value": "text"}, "alias": "word"}
		]`, query.Literal(nil).As("nothing"), query.Literal(false).As("no"), query.Literal("text").As("word")),
	}
}

func clauseCases() []testCase {
	clause := func(name string, op query.Query, want string) testCase {
		return operation(name, op, `{"from": "users", `+want+`}`)
	}
	moment := time.UnixMilli(1_700_000_000_000)
	return []testCase{
		clause("read grouped", users.
			Select(city, query.Sum(age), query.CountAll().As("people")).
			GroupBy(city, query.Field("active")).
			Having(query.Field("sum_age").Gt(20)).
			OrderBy(query.Field("people").Desc()), `
			"select": {
				"items": [
					{"type": "field", "path": ["address", "city"]},
					{"type": "aggregate", "func": "sum", "field": ["age"], "distinct": false},
					{"type": "count_all", "alias": "people"}
				],
				"distinct": false
			},
			"group_by": {
				"fields": [["address", "city"], ["active"]],
				"having": {"op": "gt", "field": ["sum_age"], "value": 20}
			},
			"order_by": {"items": [{"field": ["people"], "direction": "desc"}]}`),
		clause("go: groups in two steps", users.GroupBy(city).GroupBy(age).Having(age.Gt(1)).Having(age.Lt(9)), `
			"group_by": {
				"fields": [["address", "city"], ["age"]],
				"having": {"op": "and", "filters": [
					{"op": "gt", "field": ["age"], "value": 1},
					{"op": "lt", "field": ["age"], "value": 9}
				]}
			}`),
		clause("go: groups compared with their fields", users.
			Select(name.As("who"), query.Path("home", "zip"), query.Sum(age).As("years")).
			GroupBy(city, score).
			Having(query.Field("years").Gt(score), query.Field("years").Ne(query.Field("city")), query.Field("years").Lt(query.Field("zip"))).
			Having(query.Apply(query.OpLength, name).Gt(3)), `
			"select": {
				"items": [
					{"type": "field", "path": ["name"], "alias": "who"},
					{"type": "field", "path": ["home", "zip"]},
					{"type": "aggregate", "func": "sum", "field": ["age"], "distinct": false, "alias": "years"}
				],
				"distinct": false
			},
			"group_by": {
				"fields": [["address", "city"], ["score"]],
				"having": {"op": "and", "filters": [
					{"op": "gt", "field": ["years"], "value": {"$ref": ["score"]}},
					{"op": "ne", "field": ["years"], "value": {"$ref": ["city"]}},
					{"op": "lt", "field": ["years"], "value": {"$ref": ["zip"]}},
					{
						"op": "value_compare",
						"left": {"$expr": {"op": "length", "args": [{"$ref": ["name"]}]}},
						"cmp": "gt",
						"right": 3
					}
				]}
			}`),
		clause("read ordered", users.
			OrderBy(name.Asc().NullsFirst(), query.Path("address", "zip").Desc().NullsLast()).
			OrderBy(query.Identity().Asc()), `
			"order_by": {"items": [
				{"field": ["name"], "direction": "asc", "nulls": "first"},
				{"field": ["address", "zip"], "direction": "desc", "nulls": "last"},
				{"field": {"identity": true}, "direction": "asc"}
			]}`),
		clause("read limit and offset", users.Limit(10).Offset(20), `"pagination": {"mode": "LimitOffset", "offset": 20, "limit": 10}`),
		clause("go: limit alone", users.Limit(0), `"pagination": {"mode": "LimitOffset", "offset": 0, "limit": 0}`),
		clause("go: offset alone", users.Offset(5), `"pagination": {"mode": "LimitOffset", "offset": 5}`),
		clause("read page", users.Page(2, 25), `"pagination": {"mode": "Page", "page": 2, "page_size": 25}`),
		clause("go: after a key of every kind", users.
			OrderBy(age.Asc(), name.Desc()).
			After(30, "Ada", nil, 1.5, int64(1<<53+1)).
			AfterID(recordID).
			OrderBy(email.Asc(), score.Asc(), query.Identity().Asc()).
			Limit(10), `
			"order_by": {"items": [
				{"field": ["age"], "direction": "asc"},
				{"field": ["name"], "direction": "desc"},
				{"field": ["email"], "direction": "asc"},
				{"field": ["score"], "direction": "asc"},
				{"field": {"identity": true}, "direction": "asc"}
			]},
			"pagination": {
				"mode": "After",
				"key": [30, "Ada", null, 1.5, {"$i64": "9007199254740993"}],
				"limit": 10,
				"after_id": "`+recordText+`"
			}`),
		clause("go: after a key alone", users.OrderBy(age.Asc()).After(uint64(1<<63)), `
			"order_by": {"items": [{"field": ["age"], "direction": "asc"}]},
			"pagination": {"mode": "After", "key": [{"$u64": "9223372036854775808"}]}`),
		clause("go: after a key with a condition and a count", users.Where(name.Eq("Ada")).OrderBy(age.Asc()).After(1).CountTotal(), `
			"where": {"op": "eq", "field": ["name"], "value": "Ada"},
			"order_by": {"items": [{"field": ["age"], "direction": "asc"}]},
			"pagination": {"mode": "After", "key": [1]},
			"count_total": true`),
		clause("go: after a key at an earlier moment", users.Select(age).AsOf(query.AtVersion(7)).OrderBy(age.Asc()).After(1), `
			"select": {"items": [{"type": "field", "path": ["age"]}], "distinct": false},
			"order_by": {"items": [{"field": ["age"], "direction": "asc"}]},
			"pagination": {"mode": "After", "key": [1]},
			"temporal": {"kind": "as_of", "at": {"version": 7}}`),
		clause("read as of a version", users.AsOf(query.AtVersion(1<<53+1)),
			`"temporal": {"kind": "as_of", "at": {"version": {"$i64": "9007199254740993"}}}`),
		clause("read as of a time", users.AsOf(query.AtTime(moment)), `"temporal": {"kind": "as_of", "at": {"timestamp": 1700000000000}}`),
		clause("read history", users.History(
			query.Since(query.AtVersion(10)), query.Until(query.AtTime(moment)), query.MaxVersions(50), query.NewestFirst(),
		), `"temporal": {
			"kind": "history",
			"order": "desc",
			"from": {"version": 10},
			"to": {"timestamp": 1700000000000},
			"limit": 50
		}`),
		clause("read history of a column", users.Select(age).History(), `
			"select": {"items": [{"type": "field", "path": ["age"]}], "distinct": false},
			"temporal": {"kind": "history", "order": "asc"}`),
		clause("read total and versions", users.Where(age.Gte(18)).CountTotal().WithVersion(), `
			"where": {"op": "gte", "field": ["age"], "value": 18},
			"count_total": true,
			"with_version": true`),
		clause("read explain", users.Where(age.Eq(30)).Explain(), `
			"where": {"op": "eq", "field": ["age"], "value": 30},
			"explain": true`),
		operation("read everything", users, `{"from": "users"}`),
		operation("go: the repository main has no name", users.Repo("second").Repo("main"), `{"from": "users"}`),
		columns("read renamed columns", `[
			{"type": "field", "path": ["age"], "alias": "years"},
			{"type": "count_all", "alias": "n"}
		]`, age.As("years"), query.CountAll().As("n")),
		columns("read a column named like an expression", `[{"type": "field", "path": ["body"], "alias": "$fn"}]`, query.Field("body").As("$fn")),
		batch("read two repositories", query.NewBatch().TextID("two-repositories").
			Add("here", users.Where(age.Eq(1))).
			Add("there", users.Repo("second").Where(age.Eq(1))), `{"id": "two-repositories", "queries": {
				"here": {"from": "users", "where": {"op": "eq", "field": ["age"], "value": 1}},
				"there": {"from": ["second", "users"], "where": {"op": "eq", "field": ["age"], "value": 1}}
			}}`),
		queries("read in a nested batch", query.NewBatch().Add("nested", query.SubBatch(least()).Bind("least", 18)),
			`{"nested": {"batch": `+leastWant+`, "bind": {"least": 18}}}`),
		queries("read in a loop", query.NewBatch().
			Add("source", users.Select(age)).
			Add("loop", query.ForEach(query.Result("source").Column(age), "least", least())), `{
				"source": {
					"from": "users",
					"select": {"items": [{"type": "field", "path": ["age"]}], "distinct": false}
				},
				"loop": {
					"over": {"$query": "source", "path": "[].age"},
					"bind_row": "least",
					"for_each": `+leastWant+`
				}
			}`),
		where("read unknown names", query.Field("never").Eq(7), `{"op": "eq", "field": ["never"], "value": 7}`),
		queries("read unknown names in two repositories", query.NewBatch().
			Add("source", users.Repo("second")).
			Add("reader", users.Where(query.Path("never", "deeper").Eq(query.Result("source").First().Field(query.Field("there"))))), `{
				"source": {"from": ["second", "users"]},
				"reader": {
					"from": "users",
					"where": {
						"op": "eq",
						"field": ["never", "deeper"],
						"value": {"$query": "source", "path": "[0].there"}
					}
				}
			}`),
	}
}
