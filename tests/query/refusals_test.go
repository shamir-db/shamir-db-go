package query_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// refused is a request with a mistake, the place of it and the reason.
type refused struct {
	name          string
	request       query.Request
	place, reason string
}

func check(t *testing.T, rows []refused) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			text, err := row.request.Named()
			var mistake *query.Error
			if !errors.As(err, &mistake) {
				t.Fatalf("got %s and %v", text, err)
			}
			if mistake.Place != row.place || mistake.Reason != row.reason {
				t.Errorf("\ngot  %q, %q\nwant %q, %q", mistake.Place, mistake.Reason, row.place, row.reason)
			}
			if lowered, again := form.Lower(row.request); lowered != nil || again == nil || again.Error() != err.Error() {
				t.Errorf("the client gets %v, Named gives %v", again, err)
			}
		})
	}
}

// in is an operation with the alias `a`.
func in(op query.Operation) query.Request { return of(query.NewBatch().Add("a", op)) }

// filtered compares in the operation `a`.
func filtered(filter query.Filter) query.Request { return in(users.Where(filter)) }

// inserted writes a value as the field `body`.
func inserted(stored any) query.Request {
	return in(query.Insert("users", map[string]any{"body": stored}))
}

func of(body query.Batch) query.Request { return query.ExecuteRequest("app", body) }

// What several refusals say.
const (
	noForm      = "a value of the Go type struct {} has no form in a request"
	noFilter    = "the filter is empty: a variable of the type Filter was never set"
	notFinite   = "NaN and the infinities have no form in a request"
	noMap       = "a map is no value here: only a record that is written holds maps"
	noCopy      = "a record that is written cannot copy a field: only the arguments of Fn read fields, and they read the new values, not the stored record. Read that record first and take the old value from its Result"
	noIdentity  = "the server has no filter on the record id: GetRecordRequest reads a record by it, and to change or delete one ask for a field of its own"
	noDecimal   = `a decimal has no order here, because it is stored and compared as text, where "9.5" comes after "10": keep such numbers as integers of a smaller unit, or compare with a float64 if the field holds numbers`
	noWide      = "an integer outside of int64 has no order here, because it is compared as text and finds no smaller number: compare with an int64 or a float64"
	noList      = "a list is equal to nothing on the server: ask with In, ContainsAny or ContainsAll for its items"
	ofRecordID  = "no field has this name: the record id is Identity()"
	noPlain     = "the text of the decimal is no plain number: it has digits and a fraction behind a point, no exponent and no `+`"
	noReturn    = "only Insert gives the record id back; here the server would leave it out: read it before"
	noID        = "the record id is given by the server and cannot be written or used as a key"
	noKey       = `a struct is no key, because a record is found only when all of its fields are equal: give a map of the fields that find it, such as map[string]any{"email": user.Email}`
	readID      = noID + ": clear the field. Only the changes of an Update and the record of an Upsert may have one that was read, and leave it out"
	noKeyType   = " is no key: give a map[string]any or a value.Object of the fields that find the record"
	noRecord    = " is no record: give a map[string]any, a value.Object, or a struct whose fields have the tag shamir"
	noWord      = "the server takes no new record with a field of this name, which is a word of its expressions"
	noRows      = "a result and a row of it are equal to no value: compare a Column, a Field of a row, or the Count"
	wholeCursor = "a cursor gives all rows, page by page, and the server would ignore this"
	noFolder    = "the functions of the server itself have a folder, such as datetime/now; a stored function is called by Call"
	cursorTime  = "a cursor reads the moment in which it was opened, and the server refuses this"
)

func TestRefusedValues(t *testing.T) {
	deep := any(1)
	for range 300 {
		deep = []any{deep}
	}
	own := map[string]any{}
	own["own"] = own
	var nilExpr *query.Expr
	var nilField *query.FieldPath
	type document map[string]any
	const (
		compared = `operation "a": Where: field "age": Eq`
		body     = `operation "a": record 0: "body"`
	)
	check(t, []refused{
		{"Go type without a form", filtered(age.Eq(time.Second)), compared, "a value of the Go type time.Duration has no form in a request"},
		{"type of the program", filtered(age.Eq(query.Isolation("x"))), compared, "a value of the Go type query.Isolation has no form in a request"},
		{"filter as a value", filtered(age.Eq(name.IsNull())), compared, "a value of the Go type query.Filter has no form in a request"},
		{"slice of another type", inserted([]int32{1}), body, "a value of the Go type []int32 has no form in a request: make a list of it with query.List"},
		{"map of another type", inserted(document{}), body, "a value of the Go type query_test.document has no form in a request: convert it to map[string]any"},
		{"value of a type based on an object", inserted(object{{Name: "a"}}), body,
			"a value of the Go type query_test.object has no form in a request: convert it to value.Object"},
		{"nil expression", filtered(age.Eq(nilExpr)), compared, "a nil *query.Expr is no value"},
		{"nil field", filtered(age.Eq(nilField)), compared, "a nil *query.FieldPath is no value"},
		{"map in a filter", filtered(age.Eq(map[string]any{})), compared, noMap},
		{"ordered map in a filter", filtered(age.In(1, value.Object{})), `operation "a": Where: field "age": In: value 1`, noMap},
		{"maps to loop over", in(query.ForEach([]map[string]any{{}}, "x", query.NewBatch())), `operation "a": list: item 0`, noMap},
		{"NaN", filtered(age.Eq(math.NaN())), compared, notFinite},
		{"stored infinity", inserted(float32(math.Inf(1))), body, notFinite},
		{"stored set", inserted(value.Set{1}), body, "a request carries no sets: give a list"},
		{"nil big integer", inserted((*big.Int)(nil)), body, "a nil *big.Int is no number"},
		{"text that is not UTF-8", inserted("a\xff"), body, "the text is not valid UTF-8"},
		{"decimal with an exponent", inserted(value.Decimal("1e5")), body, noPlain},
		{"decimal of something else", inserted(value.Decimal("five")), body, noPlain},
		{"json.Number that is none", inserted(json.Number("05")), body, "the text of the json.Number is no number of JSON"},
		{"json.Number of a word", inserted(json.Number("true")), body, "the json.Number does not fit into 64 bits"},
		{"json.Number that is too large", inserted(json.Number("1e999")), body, "the json.Number does not fit into 64 bits"},
		{"mistake deep inside", inserted([]any{1, map[string]any{"at": struct{}{}}}), body + `: item 1: "at"`, noForm},
		{"value deeper than any request", filtered(age.Eq(deep)), compared + strings.Repeat(": item 0", 4) + ": ...", "values are nested deeper than 256 levels"},
		{"map that contains itself", inserted(own), body + strings.Repeat(`: "own"`, 5) + ": ...", "values are nested deeper than 256 levels"},
		{"field of the record beside a function", inserted(age), body, noCopy},
		{"field of the record in an operator that is stored", inserted(query.Apply(query.OpAdd, age, 1)), body, noCopy},
		{"field of the record in a list of a function", inserted(query.Fn("a/f", []any{age})), body, noCopy},
		{"field of the record in a choice that is stored", inserted([]any{query.Cond(query.Literal(1).Eq(1), age, 1)}), body + ": item 0", noCopy},
		{"record id as a value", filtered(age.Eq(query.Identity())), compared,
			"the record id is no value: the server gives it only to Select, OrderBy and the Returning of an Insert, and a Result has it"},
		{"expression in the key of a page", in(users.After(query.Param("p"))), `operation "a": After: item 0`, "only data may stand here, not an expression"},
		{"expression that nobody made", filtered(age.Eq(query.Expr{})), compared, "the expression is empty: a variable of the Go type query.Expr was never set"},
		{"stored integer beyond 64 bits", inserted(power(64)), body, "an integer beyond 64 bits has no form on the wire"},
		{"argument beyond i64", in(query.Call("f", uint64(math.MaxUint64))), `operation "a": Call "f": argument 0`,
			"an integer beyond i64 has no literal here: write it as a value of a record, or its decimal text to compare it"},
		{"constant that is an expression", filtered(age.Eq(query.Literal(query.Fn("datetime/now")))), compared + ": Literal", "only data may stand here, not an expression"},
	})
}

// What the server would take and answer in another way than the call reads.
func TestRefusedComparisons(t *testing.T) {
	at := func(call string) string { return `operation "a": Where: field "age": ` + call }
	spread := func(call string) string {
		return "a list is equal to nothing: give its items, " + call + "(values...), or " + call + "(query.List(values)...) for a slice of another type"
	}
	notInGroup := func(field string) string {
		return "a group has no " + field + " for a value: only a single name of GroupBy, or of a field that Select has as it is, is found there, no computed column"
	}
	keep := query.Result("keep")
	kept := func(filter query.Filter, options ...query.AddOption) query.Request {
		return of(query.NewBatch().
			Add("keep", users.Select(name)).
			Add("all", query.SubBatch(query.NewBatch().Add("inner", users))).
			Add("turns", query.ForEach([]any{1}, "x", query.NewBatch().Add("inner", users))).
			Add("a", query.Delete("sessions", filter), options...))
	}
	whole := func(call string) string { return `operation "a": where: field "age": ` + call }
	decimal, wide, negative := value.Decimal("10"), uint64(math.MaxInt64)+1, new(big.Int).Neg(power(80))
	rows := []refused{
		{"In of a list", filtered(age.In([]any{1, 2})), at("In: value 0"), spread("In")},
		{"NotIn of a list", in(query.Delete("sessions", age.NotIn(query.List([]int{1})))), `operation "a": where: field "age": NotIn: value 0`, spread("NotIn")},
		{"NotIn of a slice", filtered(age.NotIn(1, []string{"a"})), at("NotIn: value 1"), spread("NotIn")},
		{"ContainsAny of a list", filtered(age.ContainsAny([]string{"a"})), at("ContainsAny: value 0"), spread("ContainsAny")},
		{"ContainsAll of a constant list", filtered(age.ContainsAll(query.Literal([]any{}))), at("ContainsAll: value 0"), spread("ContainsAll")},
		{"Eq of a list", filtered(age.Eq([]string{"a"})), at("Eq"), noList},
		{"Ne of a list", in(query.Delete("sessions", age.Ne([]any{1}))), `operation "a": where: field "age": Ne`, noList},
		{"Contains of a list", filtered(age.Contains([]any{1})), at("Contains"), noList},
		{"computed list", filtered(age.Computed("lower").Ne([]any{1})), at("Computed"), noList},
		{"condition on a list", filtered(query.Result("a").Column(age).Eq([]any{})), `operation "a": Where: Eq: right`, noList},
		{"condition of a list", filtered(query.Literal([]any{}).Ne(1)), `operation "a": Where: Ne: left`, noList},
		{"Between of decimals", filtered(age.Between(1, decimal)), at("Between: to"), noDecimal},
		{"Between of integers", filtered(age.Between(negative, 1)), at("Between: from"), noWide},
		{"computed decimal", filtered(age.Computed("lower").Gte(decimal)), at("Computed"), noDecimal},
		{"condition on a decimal", filtered(query.Param("x").Lt(decimal)), `operation "a": Where: Lt: right`, noDecimal},
		{"filter on the record id", filtered(query.Identity().Ne("x")), `operation "a": Where: record id: Ne`, noIdentity},
		{"computed record id", filtered(query.Identity().Computed("lower").Eq("x")), `operation "a": Where: record id: Computed`, noIdentity},
		{"record id by its name", in(query.Delete("sessions", query.Field("_id").Ne("x"))), `operation "a": where: field "_id": Ne`, noIdentity},
		{"field inside of the record id", filtered(query.Path("_id", "x").Exists()), `operation "a": Where: field "_id"."x": Exists`, noIdentity},
		{"column of the record id by its name", in(users.Select(query.Field("_id"))), `operation "a": Select: column 0`, ofRecordID},
		{"group compared with a computed column",
			in(users.Select(query.Sum(age).As("spent"), query.Max(score).As("cap")).GroupBy(name).Having(query.Field("spent").Gt(query.Field("cap")))),
			`operation "a": Having`, notInGroup(`field "cap"`)},
		{"group compared with a renamed column", in(users.Select(name.As("who")).GroupBy(age).Having(age.Gt(query.Field("who")))), `operation "a": Having`, notInGroup(`field "who"`)},
		{"group compared with a name that two have",
			in(users.Select(name.As("who"), query.Sum(age).As("name")).GroupBy(age).Having(age.Gt(name))), `operation "a": Having`, notInGroup(`field "name"`)},
		{"group compared with a field inside of another", in(users.GroupBy(city).Having(score.Gt(city))), `operation "a": Having`, notInGroup(`field "address"."city"`)},
		{"group compared with a function of a field",
			in(users.GroupBy(age).Having(query.Or(score.Eq(1), query.Not(score.In(1, query.Fn("a/f", name)))))), `operation "a": Having`, notInGroup(`field "name"`)},
		{"group compared with a choice by a field", in(users.GroupBy(age).Having(score.Eq(query.Cond(name.Exists(), 1, 2)))), `operation "a": Having`, notInGroup(`field "name"`)},
		{"three numbers to add", filtered(age.Gt(query.Apply(query.OpAdd, 1, 2, 3))), at(`Gt: Apply "add"`), "the operator takes two arguments, not 3"},
		{"two texts to trim", filtered(age.Ne(query.Apply(query.OpTrim, "a", "b"))), at(`Ne: Apply "trim"`), "the operator takes one argument, not 2"},
		{"nothing to compare", filtered(age.Ne(query.Apply(query.OpLte))), at(`Ne: Apply "lte"`), "the operator takes two arguments, not 0"},
		{"decimal to multiply", filtered(age.Ne(query.Apply(query.OpMul, age, decimal))), at(`Ne: Apply "mul": argument 1`),
			"a decimal is a text for the server, which cannot calculate with it: give an integer or a float64"},
		{"large integer to negate", filtered(age.Ne(query.Apply(query.OpNeg, wide))), at(`Ne: Apply "neg": argument 0`),
			"an integer outside of int64 is a text for the server, which cannot calculate with it: give a float64"},
		{"decimal in an operator for an order", filtered(age.Eq(query.Apply(query.OpGt, age, decimal))), at(`Eq: Apply "gt": argument 1`), noDecimal},
		{"list in an operator", filtered(age.Ne(query.Apply(query.OpConcat, "a", []any{"b"}))), at(`Ne: Apply "concat": argument 1`), "no operator takes a list"},
		{"NotIn of a whole result", kept(age.NotIn(1, keep)), whole(`NotIn: value 1: Result "keep"`), noRows},
		{"NotIn of a whole row", kept(age.NotIn(keep.First())), whole(`NotIn: value 0: Result "keep"`), noRows},
		{"Ne of a whole result", kept(age.Ne(query.Result("@keep"))), whole(`Ne: Result "@keep"`), noRows},
		{"Eq of all rows", kept(age.Eq(keep.Path("records[]"))), whole(`Eq: Result "keep"`), noRows},
		{"Between of rows", kept(age.Between(1, keep)), whole(`Between: to: Result "keep"`), noRows},
		{"computed rows", kept(age.Computed("lower").Ne(keep)), whole(`Computed: Result "keep"`), noRows},
		{"condition on rows", kept(age.Eq(1), query.When(query.Not(keep.Column(name).Eq(keep)))), `operation "a": When: Eq: right: Result "keep"`, noRows},
		{"operator on rows", kept(age.Ne(query.Apply(query.OpAdd, 1, keep))), whole(`Ne: Apply "add": argument 1: Result "keep"`), noRows},
		{"rows in the condition of a choice", kept(age.Ne(query.Cond(query.Literal(1).Ne(keep), 1, 2))), whole(`Ne: Cond: condition: Ne: right: Result "keep"`), noRows},
		{"rows of a nested batch", kept(age.Ne(query.Result("all").Path("inner"))), whole(`Ne: Result "all"`), noRows},
		{"result of a nested batch", kept(age.Ne(query.Result("all"))), whole(`Ne: Result "all"`), noRows},
		{"rows of a turn", kept(age.Ne(query.Result("turns").Path("[0].inner[2]"))), whole(`Ne: Result "turns"`), noRows},
		{"rows in a condition on groups",
			of(query.NewBatch().Add("keep", users).Add("a", users.GroupBy(age).Having(age.Ne(keep)))), `operation "a": Having: field "age": Ne: Result "keep"`, noRows},
		{"rows in a stored choice",
			of(query.NewBatch().Add("keep", users).Add("a", query.Insert("users", map[string]any{"$i64": []any{query.Cond(query.Literal(1).Eq(keep), 1, 2)}}))),
			`operation "a": record 0: "$i64": item 0: Cond: condition: Eq: right: Result "keep"`, noRows},
		{"rows in a column", of(query.NewBatch().Add("keep", users).Add("a", users.Select(query.Fn("a/f", query.Apply(query.OpEq, keep, 1))))),
			`operation "a": Select: column 0: Fn "a/f": argument 0: Apply "eq": argument 0: Result "keep"`, noRows},
		{"insert with a record id", in(query.Insert("users", ada, ordered("_id", "x"))), `operation "a": record 1: "_id"`, noID},
		{"insert with a record id beside a word of the server", in(query.Insert("users", map[string]any{"_id": "x", "$fn": 1})), `operation "a": record 0: "_id"`, noID},
		{"insert with a word of the server", in(query.Insert("users", ada, ordered("n", 1, "$fn", 1))), `operation "a": record 1: "$fn"`, noWord},
		{"insert with such a word alone", inserted(map[string]any{"$event": 1}), `operation "a": record 0: "body": "$event"`, noWord},
		{"insert with a word that reads like a field", inserted(ordered("$ref", "x", "n", 1)), `operation "a": record 0: "body": "$ref"`, noWord},
		{"insert with a word deep inside", inserted([]any{1, map[string]any{"at": []any{map[string]any{"$cond": 1}}}}),
			`operation "a": record 0: "body": item 1: "at": item 0: "$cond"`, noWord},
		{"insert with a word in a constant", inserted(query.Literal(map[string]any{"$query": "x"})), `operation "a": record 0: "body": "$query"`, noWord},
		{"update of the record id", in(query.UpdateAll("users", ordered("_id", 1))), `operation "a": changes: "_id"`, noID},
		{"upsert by the record id", in(query.Upsert("users", map[string]any{"_id": "x"}, ada)), `operation "a": key: "_id"`, noID},
		{"upsert with a record id", in(query.Upsert("users", ada, map[string]any{"_id": "x"})), `operation "a": record: "_id"`, noID},
		{"update without a condition", in(query.Update("users", ada, query.Filter{})), `operation "a": where`, noFilter},
		{"subscription without its condition", in(query.Subscribe(query.Watch("t").Where())), `operation "a": Watch "t": Where`,
			"there is no filter: leave the call out to watch every change"},
		{"index visibility without a transaction", of(query.NewBatch().IndexVisibility(query.IndexAsync)), "IndexVisibility",
			"only a transaction has it: add Transactional or Isolation"},
	}
	for call, filter := range map[string]func(any) query.Filter{"Gt": age.Gt, "Gte": age.Gte, "Lt": age.Lt, "Lte": age.Lte} {
		rows = append(rows,
			refused{call + " of a decimal", filtered(filter(decimal)), at(call), noDecimal},
			refused{call + " of a large integer", filtered(filter(wide)), at(call), noWide},
			refused{call + " of a list", filtered(filter([]any{1})), at(call), noList})
	}
	for call, read := range map[string]query.Query{
		"Limit": users.Limit(1), "Offset": users.Offset(1), "Page": users.Page(1, 1), "After": users.OrderBy(age.Asc()).After(1),
	} {
		rows = append(rows, refused{"cursor with " + call, query.CreateCursorRequest("app", read, 1), "query: " + call, wholeCursor})
	}
	for call, read := range map[string]query.Query{
		"AsOf": users.AsOf(query.AtVersion(1)), "History": users.History(), "WithVersion": users.WithVersion(), "Explain": users.Explain(),
	} {
		rows = append(rows, refused{"cursor with " + call, query.CreateCursorRequest("app", read, 1), "query: " + call, cursorTime})
	}
	check(t, rows)
}

func TestRefusedReads(t *testing.T) {
	const where, selected, from = `operation "a": Where: `, `operation "a": Select`, `operation "a": From`
	sum := query.Apply(query.OpAdd, 1, 1)
	for range 70 {
		sum = query.Apply(query.OpAdd, sum, 1)
	}
	var nilField *query.FieldPath
	const vectors = where + `field "tags": VectorSimilarity`
	const after, oneRow = `operation "a": After`, "it goes on behind a record, and an aggregate makes one row of all"
	const ofHistory = "it goes on in the order of OrderBy, and History has an order of its own"
	check(t, []refused{
		{"table without a name", in(query.From("")), from, "a table has no name"},
		{"query without a table", in(query.Query{}), from, "no table is named"},
		{"repository without a name", in(users.Repo("")), `operation "a": Repo`, "a repository has no name"},
		{"field without a name", filtered(query.Field("").Eq(1)), where + `field "": Eq`, "a field has no name"},
		{"field whose name is not UTF-8", filtered(query.Field("\xff").Eq(1)), where + `field "\xff": Eq`, `the name "\xff" is not valid UTF-8`},
		{"path of nothing", filtered(query.Path().Exists()), where + "field: Exists", "a path names at least one field"},
		{"path with a gap", filtered(query.Path("address", "").Exists()), where + `field "address"."": Exists`, "a field has no name"},
		{"field that nobody made", filtered(query.FieldPath{}.Exists()), where + "field: Exists", "the field is empty: a FieldPath is made by Field, Path or Identity"},
		{"filter that nobody made", filtered(query.Filter{}), `operation "a": Where`, noFilter},
		{"filter that nobody made, after another one", in(users.Where(age.Eq(1)).Where(query.Filter{})), `operation "a": Where`, noFilter},
		{"alternative that nobody made", in(users.OrWhere(query.Filter{})), `operation "a": OrWhere`, noFilter},
		{"first of two mistakes", in(users.Where(query.Field("").Eq(1)).Where(query.Filter{}).Select()), where + `field "": Eq`, "a field has no name"},
		{"nothing to combine", filtered(query.And()), where + "And", "there are no filters to combine"},
		{"mistake inside of filters", filtered(query.Not(query.Or(age.Eq(1), age.Between(1, struct{}{})))), where + `field "age": Between: to`, noForm},
		{"no neighbours", filtered(tags.VectorSimilarity([]float32{1}, 0)), vectors, "k is 0, which finds nothing"},
		{"empty vector", filtered(tags.VectorSimilarity(nil, 1)), vectors, "the vector is empty"},
		{"vector with NaN", filtered(tags.VectorSimilarity([]float32{1, float32(math.NaN())}, 1)), vectors + ": number 1", notFinite},
		{"width that the server cuts", filtered(tags.VectorSimilarity([]float32{1}, 1, query.EfSearch(10_001))), vectors + ": EfSearch", "the server takes at most 10000, not 10001"},
		{"factor that is no number", filtered(tags.VectorSimilarity([]float32{1}, 1, query.Oversample(float32(math.NaN())))), vectors + ": Oversample", notFinite},
		{"computed without a function", filtered(age.Computed("").Eq(1)), where + `field "age": Computed`,
			`"" is not one of lower, upper, trim, length: another function is compared by Fn`},
		{"computed by another function", in(query.Delete("sessions", age.Computed("strings/reverse").Ne(1))), `operation "a": where: field "age": Computed`,
			`"strings/reverse" is not one of lower, upper, trim, length: another function is compared by Fn`},
		{"computed with a wrong argument", filtered(age.Computed("lower", struct{}{}).Eq(1)), where + `field "age": Computed: argument 0`, noForm},
		{"function without a name", filtered(age.Eq(query.Fn(""))), where + `field "age": Eq: Fn ""`, "a function has no name"},
		{"function without a folder", in(query.Delete("sessions", age.Ne(query.Fn("NOW")))), `operation "a": where: field "age": Ne: Fn "NOW"`, noFolder},
		{"folder without a function", filtered(age.Eq(query.Fn("datetime/"))), where + `field "age": Eq: Fn "datetime/"`, noFolder},
		{"function without the name of its folder", in(users.Select(query.Fn("/now", 1).As("x"))), `operation "a": Select: column 0: Fn "/now"`, noFolder},
		{"wrong argument of a function", filtered(age.Eq(query.Fn("a/f", 1, struct{}{}))), where + `field "age": Eq: Fn "a/f": argument 1`, noForm},
		{"operator that is none", filtered(age.Eq(query.Apply("pow", 1, 2))), where + `field "age": Eq: Apply "pow"`,
			`"pow" is not one of add, sub, mul, div, mod, neg, concat, lower, upper, trim, length, and, or, not, eq, ne, gt, gte, lt, lte`},
		{"wrong condition of a value", filtered(age.Eq(query.Cond(query.Filter{}, 1, 2))), where + `field "age": Eq: Cond: condition`, noFilter},
		{"choice without a condition", filtered(age.Eq(query.Choose([]query.Choice{{If: age.Eq(1)}, {Then: 1}}, 2))), where + `field "age": Eq: Choose: choice 1`, noFilter},
		{"last choice", filtered(age.Eq(query.Choose([]query.Choice{{If: age.Eq(1)}}, struct{}{}))), where + `field "age": Eq: Choose: otherwise`, noForm},
		{"no column", in(users.Select()), selected, "no column is selected"},
		{"nil column", in(users.Select(age, nil)), selected + ": column 1", "the column is nil"},
		{"nil field as a column", in(users.Select(nilField)), selected + ": column 0", "the column is nil"},
		{"column that nobody made", in(users.Select(query.Column{})), selected + ": column 0", "the column is empty: a variable of the type Column was never set"},
		{"aggregate that nobody made", in(users.Select(query.Aggregate{})), selected + ": column 0", "the aggregate is empty: a variable of the type Aggregate was never set"},
		{"column without a name", in(users.Select(age.As(""))), selected + ": column 0", "a column has no name"},
		{"two columns of one name", in(users.Select(name).Select(query.Path("address", "name"))), selected + ": column 1", `two columns have the label "name": give one an alias`},
		{"column of a parameter", in(users.Select(query.Param("p"))), selected + ": column 0",
			"only fields, functions, arithmetic and plain constants make a column; give anything else to a function"},
		{"column of another operator", in(users.Select(query.Apply(query.OpMod, age, 2))), selected + ": column 0", `the operator "mod" makes no column: only add, sub, mul and div do`},
		{"column of deep arithmetic", in(users.Select(sum)), selected + ": column 0", "arithmetic is nested deeper than 64 levels"},
		{"result that is not there in a column", in(users.Select(query.Fn("a/f", 1, query.Result("b")))), selected + `: column 0: Fn "a/f": argument 1: Result "b"`, `there is no operation "b" here`},
		{"aggregate of nothing", in(users.Select(query.Sum(nil))), selected + ": column 0: Sum", "the input is nil: give a field, an expression or Star"},
		{"aggregate of a nil field", in(users.Select(query.Sum(nilField))), selected + ": column 0: Sum", "the input is nil: give a field, an expression or Star"},
		{"aggregate of null", in(users.Select(query.Max(query.Literal(nil)))), selected + ": column 0: Max", "null has no aggregate"},
		{"aggregate of the record id", in(users.Select(query.Count(query.Identity()))), selected + ": column 0: Count", "the record id has no aggregate: CountAll counts the records"},
		{"distinct rows", in(users.Select(query.CountAll().Distinct())), selected + ": column 0: CountAll", "it counts rows and cannot leave out equal ones: use Count of a field"},
		{"wrong argument of an aggregate", in(users.Select(query.AggregateFn("percentile", age, struct{}{}))), selected + `: column 0: AggregateFn "percentile": argument 0`, noForm},
		{"group of record ids", in(users.GroupBy(query.Identity())), `operation "a": GroupBy`, "the record id makes no groups: every record has its own"},
		{"condition on groups that are not there", in(users.Having(age.Gt(1))), `operation "a": Having`, "it is a condition on groups and needs GroupBy"},
		{"wrong condition on groups", in(users.GroupBy(age).Having(query.Filter{})), `operation "a": Having`, noFilter},
		{"order that nobody made", in(users.OrderBy(query.Order{})), `operation "a": OrderBy`, "the field is empty: a FieldPath is made by Field, Path or Identity"},
		{"page 0", in(users.Page(0, 10)), `operation "a": Page`, "the first page is 1 and a page has at least one row, not page 0 of 10 rows"},
		{"page of nothing", in(users.Page(1, 0)), `operation "a": Page`, "the first page is 1 and a page has at least one row, not page 1 of 0 rows"},
		{"page and limit", in(users.Limit(1).Page(1, 1)), `operation "a": Page`, "it stands alone, without Limit, Offset and After"},
		{"page and key", in(users.Page(1, 1).After(1)), `operation "a": Page`, "it stands alone, without Limit, Offset and After"},
		{"key and offset", in(users.After(1).Offset(1)), `operation "a": After`, "it excludes Offset"},
		{"list as a key", in(users.After(1, []any{2})), `operation "a": After: item 1`, "a key has plain values, no lists and no maps; a slice is spread, After(values...)"},
		{"map as a key", in(users.After(map[string]any{"x": 1})), `operation "a": After: item 0`, "a key has plain values, no lists and no maps; a slice is spread, After(values...)"},
		{"key of nothing", in(users.After()), `operation "a": After`, "the key is empty: it has the values that the last row has for OrderBy"},
		{"record id without a key", in(users.AfterID(recordID)), `operation "a": AfterID`, "it needs the key of the same row, see After"},
		{"key without an order", in(users.After(1).Limit(1)), after, "it goes on in an order, so the query needs OrderBy"},
		{"key with too much", in(users.OrderBy(age.Asc()).After(1, 2)), after, "the key has one value for each field of OrderBy, not 2 for 1"},
		{"key with too little", in(users.After(1).OrderBy(age.Asc()).OrderBy(name.Asc())), after, "the key has one value for each field of OrderBy, not 1 for 2"},
		{"key and groups", in(users.Select(age).OrderBy(age.Asc()).After(1).GroupBy(age)), after, "it goes on behind a record, and GroupBy makes groups of them"},
		{"key and distinct rows", in(users.OrderBy(age.Asc()).After(1).Distinct()), after, "it goes on behind a record, and Distinct makes one row of several"},
		{"key and an aggregate", in(users.Select(age, query.Max(age)).OrderBy(age.Asc()).After(1)), after, oneRow},
		{"key and a count", in(users.OrderBy(age.Asc()).After(1).Select(query.CountAll())), after, oneRow},
		{"key and an aggregate of the library", in(users.Select(query.AggregateFn("median", age)).OrderBy(age.Asc()).After(1)), after, oneRow},
		{"key and a history", in(users.OrderBy(age.Asc()).After(1).History()), after, ofHistory},
		{"key and a history without an order", in(users.History().After(1)), after, ofHistory},
		{"key and a condition at an earlier moment", in(users.Where(name.Eq("Ada")).AsOf(query.AtVersion(1)).OrderBy(age.Asc()).After(1)), after,
			"beside AsOf it takes no Where"},
		{"moment that nobody made", in(users.AsOf(query.At{})), `operation "a": AsOf`, "the moment is empty: an At is made by AtVersion or AtTime"},
		{"moment before the first one", in(users.History(query.Since(query.AtTime(time.Unix(-1, 0))))), `operation "a": History: Since`,
			"the time 1969-12-31T23:59:59Z is before 1970"},
	})
}

func TestRefusedWrites(t *testing.T) {
	record := map[string]any{"name": "Ada"}
	insert := query.Insert("users", record)
	all := query.UpdateAll("users", record)
	check(t, []refused{
		{"insert of nothing", in(query.Insert[map[string]any]("users")), `operation "a": Insert`, "there is no record to insert"},
		{"insert into nothing", in(query.Insert("", record)), `operation "a": Insert`, "a table has no name"},
		{"insert that nobody made", in(query.InsertOp{}), `operation "a": Insert`, "no table is named"},
		{"second record", in(query.Insert("users", record, map[string]any{"x": struct{}{}})), `operation "a": record 1: "x"`, noForm},
		{"conflict of nothing", in(insert.OnConflictSelect()), `operation "a": OnConflictSelect`, "it needs the fields of a unique index"},
		{"conflict of a field without a name", in(insert.OnConflictSelect(query.Field(""))), `operation "a": OnConflictSelect: field ""`, "a field has no name"},
		{"conflict of a path", in(insert.OnConflictSelect(city)), `operation "a": OnConflictSelect: field "address"."city"`,
			"only a field of the record itself can stand here, not one inside of it"},
		{"conflict of the record id", in(insert.OnConflictSelect(query.Identity())), `operation "a": OnConflictSelect: record id`, "no unique index has it"},
		{"conflict of one field twice", in(insert.OnConflictSelect(name, name)), `operation "a": OnConflictSelect: field "name"`, "the field is given twice"},
		{"path in the returned fields", in(insert.Returning(age, city)), `operation "a": Returning: field "address"."city"`,
			"only a field of the record itself can stand here, not one inside of it"},
		{"record id from an update", in(all.Returning(query.ReturnAll, name, query.Identity())), `operation "a": Returning: record id`, noReturn},
		{"record id from a delete", in(query.DeleteAll("users").Returning(query.Identity())), `operation "a": Returning: record id`, noReturn},
		{"field given twice", in(query.Insert("users", ordered("name", 1, "name", 2))), `operation "a": record 0: "name"`, "the member is given twice"},
		{"update of nothing", in(query.UpdateAll("", record)), `operation "a": Update`, "a table has no name"},
		{"update that nobody made", in(query.UpdateOp{}), `operation "a": Update`, "no table is named"},
		{"update to an unset expression", in(query.UpdateAll("users", query.Expr{})), `operation "a": changes`,
			"the expression is empty: a variable of the Go type query.Expr was never set"},
		{"update that copies a field", in(query.UpdateAll("users", map[string]any{"old": name})), `operation "a": changes: "old"`, noCopy},
		{"update with a counter", in(query.UpdateAll("users", map[string]any{"n": query.Apply(query.OpAdd, query.Field("n"), 1)})), `operation "a": changes: "n"`, noCopy},
		{"update with a parameter that is not there", in(query.UpdateAll("users", map[string]any{"two words": []any{query.Fn("a/f", query.Param("p"))}})),
			`operation "a": changes: "two words": item 0: Fn "a/f": argument 0: Param "p"`, `there is no binding "p" here`},
		{"update returning in no mode", in(all.Returning("")), `operation "a": Returning`, "the mode is empty: give ReturnChanged, ReturnUnchanged or ReturnAll"},
		{"update returning in another mode", in(all.Returning("some")), `operation "a": Returning`, `"some" is not one of all, changed, unchanged`},
		{"upsert into nothing", in(query.Upsert("", record, record)), `operation "a": Upsert`, "a table has no name"},
		{"upsert that nobody made", in(query.UpsertOp{}), `operation "a": Upsert`, "no table is named"},
		{"upsert by a wrong key", in(query.Upsert("users", map[string]any{"id": struct{}{}}, record)), `operation "a": key: "id"`, noForm},
		{"upsert of a wrong value", in(query.Upsert("users", record, map[string]any{"id": struct{}{}})), `operation "a": record: "id"`, noForm},
		{"upsert by a parameter that is not there", in(query.Upsert("users", query.Param("p"), record)), `operation "a": key: Param "p"`, `there is no binding "p" here`},
		{"upsert of a parameter that is not there", in(query.Upsert("users", record, map[string]any{"id": query.Param("p")})), `operation "a": record: "id": Param "p"`,
			`there is no binding "p" here`},
		{"delete without a filter", in(query.Delete("users", query.Filter{})), `operation "a": where`, noFilter},
		{"delete that nobody made", in(query.DeleteOp{}), `operation "a": Delete`, "no table is named"},
		{"delete with a parameter that is not there", in(query.Delete("users", query.And(age.Eq(1), age.Eq(query.Param("p"))))), `operation "a": where: field "age": Eq: Param "p"`,
			`there is no binding "p" here`},
		{"call without a name", in(query.Call("")), `operation "a": Call ""`, "a function has no name"},
		{"call that nobody made", in(query.CallOp{}), `operation "a"`, "the call is empty: a CallOp is made by Call"},
		{"call with a wrong argument", in(query.Call("f", struct{}{})), `operation "a": Call "f": argument 0`, noForm},
		{"call in no repository", in(query.Call("f").Repo("")), `operation "a": Call "f": Repo`, "a repository has no name"},
		{"subscription to nothing", in(query.Subscribe()), `operation "a": Subscribe`, "there is no table to watch"},
		{"subscription that nobody made", in(query.SubscribeOp{}), `operation "a"`, "the subscription is empty: a SubscribeOp is made by Subscribe"},
		{"subscription to a table without a name", in(query.Subscribe(query.Watch(""))), `operation "a": Watch ""`, "a table has no name"},
		{"subscription to a source that nobody made", in(query.Subscribe(query.Source{})), `operation "a": Watch ""`, "no table is named"},
		{"subscription to no change", in(query.Subscribe(query.Watch("t").On(""))), `operation "a": Watch "t": On`, "the kind of change is empty"},
		{"subscription to another change", in(query.Subscribe(query.Watch("t").Repo("second").On("touch"))), `operation "a": Watch "t": On`, `"touch" is not one of all, put, delete`},
		{"subscription with a parameter that is not there", in(query.Subscribe(query.Watch("t").Where(age.In(1, query.Param("p"))))),
			`operation "a": Watch "t": Where: field "age": In: value 1: Param "p"`, `there is no binding "p" here`},
		{"subscription with a wrong call", in(query.Subscribe(query.Watch("t")).DeliverCall(query.Call(""))), `operation "a": DeliverCall: Call ""`, "a function has no name"},
		{"subscription with a call that nobody made", in(query.Subscribe(query.Watch("t")).DeliverCall(query.CallOp{})), `operation "a": DeliverCall`,
			"the call is empty: a CallOp is made by Call"},
		{"subscription with a wrong batch", in(query.Subscribe(query.Watch("t")).DeliverBatch(query.SubBatch(query.NewBatch().Add("b", waitsFor("c"))))),
			`operation "a": DeliverBatch: operation "b": Where: field "age": Eq: Result "c"`, `there is no operation "c" here`},
		{"end of no subscription", in(query.UnsubscribeOp{}), `operation "a"`, "the operation is empty: an UnsubscribeOp is made by Unsubscribe"},
		{"part of an event that is none", in(query.Subscribe(query.Watch("t")).DeliverCall(query.Call("f", query.Event("time")))),
			`operation "a": DeliverCall: Call "f": argument 0: Event "time"`, `"time" is not one of table, op, key, commit_version`},
	})
}

// waitsFor compares with the result of another operation.
func waitsFor(alias string) query.Query { return users.Where(age.Eq(query.Result(alias))) }

func TestRefusedBatches(t *testing.T) {
	two := query.NewBatch().Add("a", users).Add("b", users)
	result := func(part query.Expr) query.Query { return users.Where(age.Eq(part)) }
	a := query.Result("a")
	var nilQuery *query.Query
	const compared = `operation "c": Where: field "age": Eq`
	check(t, []refused{
		{"alias without a name", of(query.NewBatch().Add("", users)), `operation ""`, "an operation has no name"},
		{"alias that is only a marker", of(query.NewBatch().Add("@", users)), `operation "@"`, "an operation has no name"},
		{"alias that is a number", of(query.NewBatch().Add("0", users)), `operation "0"`, `"0" is a number: it would be taken for a slot, not for a name`},
		{"alias given twice", of(two.Add("@b", users)), `operation "@b"`, "the alias is given twice; a leading `@` is no part of it"},
		{"no operation", of(query.NewBatch().Add("a", nil)), `operation "a"`, "the operation is nil"},
		{"nil query", of(query.NewBatch().Add("a", nilQuery)), `operation "a"`, "the operation is nil"},
		{"dependency that is not there", of(two.Add("c", users, query.DependsOn("d"))), `operation "c": DependsOn`, `there is no operation "d" here`},
		{"dependency without a name", of(two.Add("c", users, query.DependsOn("@"))), `operation "c": DependsOn`, "an operation has no name"},
		{"unset condition", of(two.Add("c", users, query.When(query.Filter{}))), `operation "c": When`, noFilter},
		{"condition on a result that is not there", of(two.Add("c", users, query.When(query.Result("d").Count().Gt(0)))), `operation "c": When: Gt: left: Result "d"`,
			`there is no operation "d" here`},
		{"result that is not there", of(two.Add("c", waitsFor("d"))), compared + `: Result "d"`, `there is no operation "d" here`},
		{"result without an alias", of(two.Add("c", waitsFor(""))), compared + `: Result ""`, "the operation has no name"},
		{"path that is broken off", of(two.Add("c", result(a.Path("[0")))), compared + `: Result "a"`, `the path is malformed at "[0"`},
		{"path of nothing", of(two.Add("c", result(a.Path("")))), compared + `: Result "a"`, "the path is empty"},
		{"path that is not UTF-8", of(two.Add("c", result(a.Path("\xff")))), compared + `: Result "a"`, "the text is not valid UTF-8"},
		{"column that nobody made", of(two.Add("c", result(a.Column(query.FieldPath{})))), compared + `: Result "a"`,
			"the field is empty: a FieldPath is made by Field, Path or Identity"},
		{"column with a dot", of(two.Add("c", result(a.First().Field(query.Field("x.y"))))), compared + `: Result "a"`,
			"the path of a result cannot name the field \"x.y\": it has one of `.`, `[`, `]`"},
		{"operation that waits for itself", of(query.NewBatch().Add("a", waitsFor("@a"))), `operation "a"`, "it waits for itself"},
		{"operations that wait for each other", of(query.NewBatch().
			Add("a", users, query.DependsOn("@c")).
			Add("b", query.Insert("users", map[string]any{"x": []any{query.Fn("a/f", a)}})).
			Add("c", users, query.When(query.Result("b").Count().Gt(0)))), `operation "a"`, `it waits for "c", which waits for "b", which waits for it`},
		{"loop over its own result", of(query.NewBatch().Add("a", query.ForEach(a, "x", two))), `operation "a"`, "it waits for itself"},
		{"binding of its own result", of(query.NewBatch().Add("a", query.SubBatch(two).Bind("x", a))), `operation "a"`, "it waits for itself"},
		{"result of the batch around", of(two.Add("c", query.SubBatch(query.NewBatch().Add("d", waitsFor("a"))))),
			`operation "c": operation "d": Where: field "age": Eq: Result "a"`, `there is no operation "a" here`},
		{"parameter that is not bound", of(two.Add("c", query.SubBatch(query.NewBatch().Add("d", result(query.Param("x")))).Bind("y", 1))),
			`operation "c": operation "d": Where: field "age": Eq: Param "x"`, `there is no binding "x" here`},
		{"parameter without a name", filtered(age.Eq(query.Param(""))), `operation "a": Where: field "age": Eq: Param`, "a parameter has no name"},
		{"mistake in a nested batch", of(two.Add("c", query.SubBatch(query.NewBatch().Add("d", query.From(""))))), `operation "c": operation "d": From`, "a table has no name"},
		{"mistake in a loop", of(two.Add("two words", query.ForEach([]any{1}, "x", query.NewBatch().Add("d e", waitsFor("f"))))),
			`operation "two words": operation "d e": Where: field "age": Eq: Result "f"`, `there is no operation "f" here`},
		{"mistake in an operation with a long alias", of(two.Add(strings.Repeat("x", 70), waitsFor("d"))),
			`operation "` + strings.Repeat("x", 64) + `...": Where: field "age": Eq: Result "d"`, `there is no operation "d" here`},
		{"nested batch that nobody made", of(two.Add("c", query.SubBatchOp{})), `operation "c"`, "the batch inside is empty: a SubBatchOp is made by SubBatch"},
		{"loop that nobody made", of(two.Add("c", query.ForEachOp{})), `operation "c"`, "the loop is empty: a ForEachOp is made by ForEach"},
		{"binding without a name", of(two.Add("c", query.SubBatch(two).Bind("", 1))), `operation "c": Bind ""`, "a binding has no name"},
		{"binding of a wrong value", of(two.Add("c", query.SubBatch(two).Bind("x", struct{}{}))), `operation "c": Bind "x"`, noForm},
		{"binding of a result that is not there", of(two.Add("c", query.SubBatch(two).Bind("x", []any{1, query.Result("d")}))), `operation "c": Bind "x": item 1: Result "d"`,
			`there is no operation "d" here`},
		{"binding given twice", of(two.Add("c", query.SubBatch(two).Bind("x", 1).Bind("@x", 2))), `operation "c": Bind "@x"`,
			"\"x\" is given twice; a leading `@` is no part of the name"},
		{"loop over a wrong value", of(two.Add("c", query.ForEach(struct{}{}, "x", two))), `operation "c": list`, noForm},
		{"loop over a result that is not there", of(two.Add("c", query.ForEach(query.Result("d"), "x", two))), `operation "c": list: Result "d"`, `there is no operation "d" here`},
		{"loop without a name for the item", of(two.Add("c", query.ForEach([]any{1}, "", two))), `operation "c": row`, "the item has no name"},
		{"switch without branches", of(two.Switch(nil, query.Branch{Alias: "c", Op: users})), "Switch", "there are no branches"},
		{"branch without a condition", of(two.Switch([]query.Branch{{Alias: "c", Op: users}}, query.Branch{Alias: "d", Op: users})), `operation "c": When`, noFilter},
		{"last branch with a condition", of(two.Switch([]query.Branch{{Alias: "c", If: age.Eq(1), Op: users}}, query.Branch{Alias: "d", If: age.Eq(2), Op: users})),
			`Switch: operation "d"`, "the last branch has no condition"},
		{"name that is empty", of(two.Name("")), "Name", "the batch has no name"},
		{"id that is not UTF-8", of(two.TextID("\xff")), "TextID", "the text is not valid UTF-8"},
		{"isolation of nothing", of(two.Isolation("")), "Isolation", "the level is empty"},
		{"isolation nobody knows", of(two.Isolation("none")), "Isolation", `"none" is not one of snapshot, serializable, pessimistic`},
		{"durability of nothing", of(two.Durability("")), "Durability", "the level is empty"},
		{"index visibility of nothing", of(two.IndexVisibility("")), "IndexVisibility", "the kind is empty"},
		{"wait of a negative time", of(two.WaitVisibleFor(-time.Second)), "WaitVisibleFor", "-1s is not a number of whole milliseconds"},
		{"wait of less than a millisecond", of(two.WaitVisibleFor(time.Microsecond)), "WaitVisibleFor", "1µs is not a number of whole milliseconds"},
		{"limit of a part of a second", of(two.Limits(query.MaxExecutionTime(time.Millisecond))), "Limits: MaxExecutionTime", "1ms is not a number of whole seconds"},
		{"result of an operation that is not there", of(two.ReturnOnly("a", "c")), "ReturnOnly", `there is no operation "c" here`},
		{"result of an operation without a name", of(two.ReturnOnly("")), "ReturnOnly", "an operation has no name"},
	})
}

func TestRefusedRequests(t *testing.T) {
	check(t, []refused{
		{"batch in no database", query.ExecuteRequest("", query.NewBatch()), "db", "the database has no name"},
		{"record in no database", query.GetRecordRequest("", "main", "users", recordID), "db", "the database has no name"},
		{"record in no repository", query.GetRecordRequest("app", "", "users", recordID), "repo", "a repository has no name"},
		{"record of no table", query.GetRecordRequest("app", "main", "", recordID), "table", "a table has no name"},
		{"cursor in no database", query.CreateCursorRequest("", users, 1), "db", "the database has no name"},
		{"cursor of empty pages", query.CreateCursorRequest("app", users, 0), "pageSize", "a page has at least one record"},
		{"cursor with a mistake", query.CreateCursorRequest("app", query.From(""), 1), "query: From", "a table has no name"},
		{"cursor with a parameter", query.CreateCursorRequest("app", users.Where(age.Eq(query.Param("x"))), 1), `query: Where: field "age": Eq: Param "x"`,
			`there is no binding "x" here`},
		{"request that nobody made", query.Request{}, "", "the request is empty: a variable of the type Request was never set"},
	})
	if lowered, err := form.Lower(5); lowered != nil || err == nil || err.Error() != "a value of the Go type int is no request" {
		t.Errorf("a number as a request: got %v, %v", lowered, err)
	}
}

// Types that a struct may not have in a field, or not be.
type (
	halfText struct{}
	badText  struct{ secret string }
	stamped  struct {
		time.Time
		Name string `shamir:"name"`
	}
	pointed  struct{ *time.Time }
	untagged struct{ Name string }
	lazy     struct {
		Name string `shamir:"name,omitempty"`
	}
	odd struct {
		Name string `shamir:"name,omitzero,other"`
	}
	node struct {
		Score float64 `shamir:"score"`
		Next  *node   `shamir:"next"`
	}
	broken struct {
		Work func()  `shamir:"work"`
		Next *broken `shamir:"next"`
	}
	// labelled has the method of the expression too.
	labelled struct {
		query.Expr `shamir:"x"`
		Name       string `shamir:"name"`
	}
	object value.Object
	// one is a struct with one field of a type.
	one[T any] struct {
		X T `shamir:"x"`
	}
)

func (*halfText) UnmarshalText([]byte) error { return nil }

func (*badText) UnmarshalText([]byte) error    { return nil }
func (b badText) MarshalText() ([]byte, error) { return nil, errors.New("no text: " + b.secret) }

// What Decode could not read again is refused before it is sent, whatever its value is.
func TestRefusedTypesOfStructs(t *testing.T) {
	const (
		x                = `operation "a": record 0: "x"`
		embedsExpression = "the struct query_test.labelled embeds an expression and would be nothing but that, without its other fields: give it a name in place of embedding it"
	)
	row := func(record any) query.Request { return in(query.Insert("users", record)) }
	check(t, []refused{
		{"function", row(one[func()]{}), x, "Decode reads nothing into a func(), so it is not written"},
		{"pointer to a channel", row(one[*chan int]{}), x, "Decode reads nothing into a chan int, so it is not written"},
		{"complex number", row(one[complex128]{}), x, "Decode reads nothing into a complex128, so it is not written"},
		{"interface with a method", row(one[fmt.Stringer]{}), x, "Decode reads nothing into a fmt.Stringer, so it is not written"},
		{"numbers as names", row(one[map[int]string]{}), x, "the keys of a map[int]string are no texts, and names of fields are"},
		{"expression", row(one[query.Expr]{X: query.Param("p")}), x, "Decode reads no query.Expr: an expression stands in a field of the type any"},
		{"list of fields", row(one[[]query.FieldPath]{}), x, "Decode reads no query.FieldPath: an expression stands in a field of the type any"},
		{"set", row(one[value.Set]{}), x, "a request carries no sets: give a list"},
		{"object", row(one[*value.Object]{}), x, "Decode reads no value.Object: give the field a map[string]any or a struct"},
		{"json.Number", row(one[json.Number]{}), x, "a json.Number is written as a number, and Decode reads none into it: give the field an integer, a float64 or a value.Decimal"},
		{"text that is only read", row(one[halfText]{}), x, "a query_test.halfText is read by its UnmarshalText, and has no MarshalText to be written"},
		{"deep inside of a type", row(one[map[string][]*one[func()]]{}), x + `: "x"`, "Decode reads nothing into a func(), so it is not written"},
		{"type that contains itself", row(&broken{}), `operation "a": record 0: "work"`, "Decode reads nothing into a func(), so it is not written"},
		{"struct in a map", inserted(broken{}), `operation "a": record 0: "body": "work"`, "Decode reads nothing into a func(), so it is not written"},
		{"field without a tag", row(untagged{}), `operation "a": record 0`,
			"the field query_test.untagged.Name has no name: give it a tag such as `shamir:\"name\"`, or `shamir:\"-\"`, or give a map, such as the Fields of a Row"},
		{"field without a tag in a list of a map", inserted([]*untagged{}), `operation "a": record 0: "body"`,
			"the field query_test.untagged.Name has no name: give it a tag such as `shamir:\"name\"`, or `shamir:\"-\"`"},
		{"option of another package", row(one[lazy]{}), x, `the tag of query_test.lazy.Name has the option "omitempty": write omitzero, which leaves out the zero value`},
		{"unknown option", row(odd{}), `operation "a": record 0`, `the tag of query_test.odd.Name has the unknown option "other"`},
		{"struct without fields", row(time.Time{}), `operation "a": record 0`, "the struct time.Time has no field with a tag, so no field of a record belongs to it"},
		{"embedded value without a field", row(stamped{}), `operation "a": record 0`,
			"the struct query_test.stamped embeds a time.Time whose value belongs to no field: give it a tag, or `shamir:\"-\"`"},
		{"fields beside the text of an embedded value", row(one[stamped]{}), x,
			"the struct query_test.stamped embeds a time.Time and is read from a text like that, without its other fields: give it a name in place of embedding it"},
		{"embedded pointer to a text", row(one[pointed]{}), x, "the struct query_test.pointed embeds a *time.Time, which may be nil: embed the type itself"},
		{"embedded expression as a record", row(labelled{Expr: query.Param("p")}), `operation "a": record 0`, embedsExpression},
		{"embedded expression as changes", in(query.UpdateAll("users", &labelled{Expr: query.Param("p")})), `operation "a": changes`, embedsExpression},
		{"embedded expression in a map", inserted(&labelled{Expr: query.Param("p")}), `operation "a": record 0: "body"`, embedsExpression},
		{"embedded expression in a field", row(one[labelled]{}), x, embedsExpression},
		{"field based on an object", row(one[object]{}), x, "Decode reads no query_test.object: give the field a map[string]any or a struct"},
		{"embedded pointer", row(pointed{}), `operation "a": record 0`, "the struct query_test.pointed embeds a pointer: embed the struct itself, or give the field a tag"},
	})
}

func TestRefusedValuesOfStructs(t *testing.T) {
	const x = `operation "a": record 0: "x"`
	row := func(record any) query.Request { return in(query.Insert("users", record)) }
	circle := &node{}
	circle.Next = circle
	var itself any
	itself = &itself
	check(t, []refused{
		{"third record of a slice", in(query.Insert("users", []node{{}, {}, {Next: &node{Score: math.NaN()}}})), `operation "a": record 2: "next": "score"`, notFinite},
		{"third record of two slices", in(query.Insert("users", []node{{}}, []node{{}, {Score: math.Inf(1)}})), `operation "a": record 2: "score"`, notFinite},
		{"item of a list", row(one[[]float32]{X: []float32{1, float32(math.NaN())}}), x + ": item 1", notFinite},
		{"first wrong name of a map", row(one[map[string]level]{X: map[string]level{"b": "\xff", "c": "\xff", "a": ""}}), x + `: "b"`, "the text is not valid UTF-8"},
		{"decimal that was never set", row(one[value.Decimal]{}), x, noPlain},
		{"integer beyond 64 bits", row(one[big.Int]{X: *power(64)}), x, "an integer beyond 64 bits has no form on the wire"},
		{"time beyond the year 9999", row(one[time.Time]{X: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}), x, "the MarshalText of the time.Time has failed"},
		{"time with seconds in its offset", row(one[time.Time]{X: time.Unix(0, 0).In(time.FixedZone("MMT", -2670))}), x,
			"the offset of the time has seconds, which its text would drop: give its UTC()"},
		{"the same in a type around it", row(one[struct{ time.Time }]{X: struct{ time.Time }{time.Unix(0, 0).In(time.FixedZone("", 30))}}), x,
			"the offset of the time has seconds, which its text would drop: give its UTC()"},
		{"text that is not made", row(one[badText]{}), x, "the MarshalText of the query_test.badText has failed"},
		{"field of the record as an expression", row(one[any]{X: name}), x, noCopy},
		{"parameter that is not there", row(one[any]{X: []any{query.Param("p")}}), x + `: item 0: Param "p"`, `there is no binding "p" here`},
		{"parameter in the rest", row(member{Rest: map[string]any{"p": query.Param("p")}}), `operation "a": record 0: "p": Param "p"`, `there is no binding "p" here`},
		{"wrong value in the rest", row(member{Rest: map[string]any{"p": struct{}{}}}), `operation "a": record 0: "p"`, noForm},
		{"field twice", row(member{Rest: map[string]any{"name": 1}}), `operation "a": record 0: "name"`, "the struct has a field of this name, and its rest has one too"},
		{"record id twice", row(member{Rest: map[string]any{"_id": 1}}), `operation "a": record 0: "_id"`, "the struct has a field of this name, and its rest has one too"},
		{"record id in the rest", in(query.UpdateAll("users", struct {
			Rest map[string]any `shamir:",rest"`
		}{map[string]any{"_id": 1}})), `operation "a": changes: "_id"`, noID},
		{"insert with an id that was read", in(query.Insert("users", member{}, member{ID: recordID})), `operation "a": record 1: "_id"`, readID},
		{"upsert by a struct", in(query.Upsert("users", &member{ID: recordID, Name: "Ada"}, member{})), `operation "a": key`, noKey},
		{"upsert by a struct that is no record", in(query.Upsert("users", time.Time{}, member{})), `operation "a": key`, noKey},
		{"insert with a word of the server", row(struct {
			Word int `shamir:"$fn"`
		}{}), `operation "a": record 0: "$fn"`, noWord},
		{"struct that contains itself", row(circle), `operation "a": record 0` + strings.Repeat(`: "next"`, 6) + ": ...", "values are nested deeper than 256 levels"},
		{"pointer to itself", row(itself), `operation "a": record 0`, "nil is no record"},
		{"nil as a record", in(query.Insert("users", (*node)(nil))), `operation "a": record 0`, "nil is no record"},
		{"nil among records", in(query.Insert("users", []*node{{}, nil})), `operation "a": record 1`, "nil is no record"},
		{"nothing as changes", in(query.UpdateAll("users", nil)), `operation "a": changes`, "nil is no record"},
		{"no struct in a slice", in(query.Insert("users", []node{})), `operation "a": Insert`, "there is no record to insert"},
		{"number as a record", row(5), `operation "a": record 0`, "a int" + noRecord},
		{"bytes as a record", row([]byte{1}), `operation "a": record 0`, "a uint8" + noRecord},
		{"record of a type based on an object", row(object{{Name: "a", Value: 1}}), `operation "a": record 0`, "a query_test.object" + noRecord},
		{"slices in a slice", row([][]node{{}}), `operation "a": record 0`, "a []query_test.node" + noRecord},
		{"map of another type as a record", row(map[string]string{}), `operation "a": record 0`, "a map[string]string" + noRecord},
		{"slice as changes", in(query.UpdateAll("users", []node{{}})), `operation "a": changes`, "a []query_test.node" + noRecord},
		{"slice as a key", in(query.Upsert("users", []node{{}}, ada)), `operation "a": key`, "a []query_test.node" + noKeyType},
		{"number as a key", in(query.Upsert("users", 5, ada)), `operation "a": key`, "a int" + noKeyType},
		{"map of another type as a key", in(query.Upsert("users", map[string]string{"email": "x"}, ada)), `operation "a": key`, "a map[string]string" + noKeyType},
		{"row of a reply as changes", in(query.UpdateAll("users", shamir.Row{})), `operation "a": changes`,
			"the field shamir.Row.ID has no name: give it a tag such as `shamir:\"name\"`, or `shamir:\"-\"`, or give a map, such as the Fields of a Row"},
		{"expression as a new record", row(query.Param("p")), `operation "a": record 0`,
			"an expression is no new record: give a map or a struct, which may have expressions in it"},
	})
}

// Forty levels of which each one leads twice to the next are few pointers and more values than
// any request may have. The walk ends long before it has seen them all, and copies no more bytes
// than a request may have.
func TestSharedValuesAreCounted(t *testing.T) {
	type fork struct {
		Left  *fork `shamir:"left"`
		Right *fork `shamir:"right"`
	}
	const tooMany, tooLarge = "a request holds at most 2097152 values", "a request takes at most 16777216 bytes"
	road, list, object := &fork{}, []any{}, map[string]any{}
	expression, filter := query.Fn("a/f"), age.Eq(1)
	for range 40 {
		expression, filter = query.Fn("a/f", expression, expression), query.And(filter, filter)
		road = &fork{Left: road, Right: road}
		list = []any{list, list}
		object = map[string]any{"left": object, "right": object}
	}
	data := make([]byte, 1<<20)
	files, structs := make([]any, 17), make([]one[[]byte], 17)
	for i := range files {
		files[i], structs[i].X = data, data
	}
	for name, row := range map[string]struct {
		request query.Request
		reason  string
	}{
		"structs":          {in(query.Insert("users", road)), tooMany},
		"lists":            {filtered(age.Eq(list)), tooMany},
		"maps":             {inserted(object), tooMany},
		"expressions":      {inserted(expression), tooMany},
		"filters":          {filtered(filter), tooMany},
		"bytes":            {inserted(files), tooLarge},
		"bytes in structs": {in(query.Insert("users", structs)), tooLarge},
	} {
		_, err := row.request.Named()
		var mistake *query.Error
		if !errors.As(err, &mistake) || mistake.Reason != row.reason {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// A value may be a secret, so no mistake shows it.
func TestMistakesShowNoValue(t *testing.T) {
	const secret = "hunter2"
	field := query.Field("password")
	for name, request := range map[string]query.Request{
		"text":            in(query.Insert("users", map[string]any{"password": secret + "\xff"})),
		"decimal":         in(query.Insert("users", map[string]any{"password": value.Decimal(secret)})),
		"json.Number":     in(query.Insert("users", map[string]any{"password": json.Number(secret)})),
		"compared":        filtered(field.Eq(secret + "\xff")),
		"pattern":         filtered(field.Like(secret + "\xff")),
		"list":            filtered(field.NotIn([]string{secret})),
		"order":           filtered(field.Gt(value.Decimal("1234567"))),
		"argument":        in(query.Call("login", secret, value.Decimal(secret))),
		"nothing here":    in(query.Call("login", secret, query.Param("nobody"))),
		"stored too long": in(query.Insert("users", map[string]any{"password": []any{secret, power(80)}})),
		"text of a type":  in(query.Insert("users", one[badText]{X: badText{secret}})),
		"text of a field": in(query.Insert("users", one[level]{X: secret + "\xff"})),
	} {
		_, err := request.Named()
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "1234567") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestTextOfAMistake(t *testing.T) {
	_, err := filtered(age.Gte(time.Time{})).Named()
	const want = `query: operation "a": Where: field "age": Gte: a value of the Go type time.Time has no form in a request`
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
	_, err = query.Request{}.Named()
	if err == nil || err.Error() != "query: the request is empty: a variable of the type Request was never set" {
		t.Errorf("got %v", err)
	}
}
