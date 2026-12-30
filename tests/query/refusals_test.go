package query_test

import (
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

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
			if lowered, again := row.request.Lower(); lowered != nil || again == nil || again.Error() != err.Error() {
				t.Errorf("Lower gives %v, Named %v", again, err)
			}
		})
	}
}

// in is an operation with the alias `a`.
func in(op query.Operation) query.Request { return query.Execute("app", query.NewBatch().Add("a", op)) }

// filtered compares in the operation `a`.
func filtered(filter query.Filter) query.Request { return in(users.Where(filter)) }

// inserted writes a value as the field `body`.
func inserted(stored any) query.Request {
	return in(query.Insert("users", map[string]any{"body": stored}))
}

func of(body query.Batch) query.Request { return query.Execute("app", body) }

func TestRefusedValues(t *testing.T) {
	deep := any(1)
	for range 300 {
		deep = []any{deep}
	}
	own := map[string]any{}
	own["own"] = own
	const (
		compared = `operation "a": where: field "age": eq`
		body     = `operation "a": record 0: "body"`
		notFloat = "NaN and the infinities have no form in a request"
		noMap    = "a map is no value here: only a record that is written holds maps"
	)
	check(t, []refused{
		{"Go type without a form", filtered(age.Eq(time.Second)), compared, "a value of the Go type time.Duration has no form in a request"},
		{"type of the program", filtered(age.Eq(query.Isolation("x"))), compared, "a value of the Go type query.Isolation has no form in a request"},
		{"filter as a value", filtered(age.Eq(name.IsNull())), compared, "a value of the Go type query.Filter has no form in a request"},
		{"map in a filter", filtered(age.Eq(map[string]any{})), compared, noMap},
		{"ordered map in a filter", filtered(age.In(1, value.Object{})), `operation "a": where: field "age": in: value 1`, noMap},
		{"NaN", filtered(age.Eq(math.NaN())), compared, notFloat},
		{"stored infinity", inserted(float32(math.Inf(1))), body, notFloat},
		{"stored set", inserted(value.Set{1}), body, "a request carries no sets: give a list"},
		{"nil big integer", inserted((*big.Int)(nil)), body, "a nil *big.Int is no number"},
		{"text that is not UTF-8", inserted("a\xff"), body, `the text "a\xff" is not valid UTF-8`},
		{"decimal with an exponent", inserted(value.Decimal("1e5")), body, `"1e5" is not a decimal number: write its digits without an exponent`},
		{"decimal of something else", inserted(value.Decimal("five")), body, `"five" is not a decimal number: write its digits without an exponent`},
		{"mistake deep inside", inserted([]any{1, map[string]any{"at": struct{}{}}}), body + `: item 1: "at"`, "a value of the Go type struct {} has no form in a request"},
		{"value deeper than any request", filtered(age.Eq(deep)), compared + strings.Repeat(": item 0", 257), "values are nested deeper than 256 levels"},
		{"map that contains itself", inserted(own), body + strings.Repeat(`: "own"`, 256), "values are nested deeper than 256 levels"},
		{"field of the record beside a function", inserted(age), body, "a field of the record can be read only by the arguments of a function here"},
		{"field of the record in an operator that is stored", inserted(query.Apply(query.OpAdd, age, 1)),
			`operation "a": values[0].body.$expr.args[0].$ref`, "a field of the record is readable only as an argument of $fn here"},
		{"expression in the key of a page", in(users.After(query.Param("p"))), `operation "a": after: item 0`, "only data may stand here, not an expression"},
		{"expression that nobody made", filtered(age.Eq(query.Expr{})), compared, "the expression is empty: a variable of the Go type query.Expr was never set"},
		{"stored integer beyond 64 bits", inserted(power(64)), `operation "a": values[0].body`, "an integer beyond 64 bits has no form on the wire"},
		{"argument beyond i64", in(query.Call("f", uint64(math.MaxUint64))), `operation "a": params[0]`,
			"an integer beyond i64 has no literal here: write it as a value of a record, or its decimal text to compare it"},
		{"constant that is an expression", filtered(age.Eq(query.Literal(query.Fn("NOW")))), compared + ": literal", "only data may stand here, not an expression"},
	})
}

func TestRefusedReads(t *testing.T) {
	const where, selected, from = `operation "a": where: `, `operation "a": select`, `operation "a": from`
	const pages = "Page stands alone, without Limit, Offset and After"
	sum := query.Apply(query.OpAdd, 1, 1)
	for range 70 {
		sum = query.Apply(query.OpAdd, sum, 1)
	}
	check(t, []refused{
		{"table without a name", in(query.From("")), from, "a table has no name"},
		{"query without a table", in(query.Query{}), from, "no table is named"},
		{"repository without a name", in(users.Repo("")), `operation "a": repo`, "a repository has no name"},
		{"field without a name", filtered(query.Field("").Eq(1)), where + `field "": eq`, "a field has no name"},
		{"path of nothing", filtered(query.Path().Exists()), where + "field: exists", "a path names at least one field"},
		{"path with a gap", filtered(query.Path("address", "").Exists()), where + `field "address"."": exists`, "a field has no name"},
		{"field that nobody made", filtered(query.FieldPath{}.Exists()), where + "field: exists", "the field is empty: a FieldPath is made by Field, Path or Identity"},
		{"filter that nobody made", filtered(query.Filter{}), `operation "a": where`, "the filter is empty: a variable of the type Filter was never set"},
		{"filter that nobody made, after another one", in(users.Where(age.Eq(1)).Where(query.Filter{})), `operation "a": where`,
			"the filter is empty: a variable of the type Filter was never set"},
		{"first of two mistakes", in(users.Where(query.Field("").Eq(1)).Where(query.Filter{}).Select()), where + `field "": eq`, "a field has no name"},
		{"nothing to combine", filtered(query.And()), where + "and", "there are no filters to combine"},
		{"mistake inside of filters", filtered(query.Not(query.Or(age.Eq(1), age.Between(1, []any{struct{}{}})))),
			where + `not: or: field "age": between: to: item 0`, "a value of the Go type struct {} has no form in a request"},
		{"no neighbours", filtered(tags.VectorSimilarity([]float32{1}, 0)), where + `field "tags": vector_similarity`, "k is 0, which finds nothing"},
		{"empty vector", filtered(tags.VectorSimilarity(nil, 1)), where + `field "tags": vector_similarity`, "the vector is empty"},
		{"vector with NaN", filtered(tags.VectorSimilarity([]float32{float32(math.NaN())}, 1)), where + `field "tags": vector_similarity: query`,
			"NaN and the infinities have no form in a request"},
		{"width that the server cuts", filtered(tags.VectorSimilarity([]float32{1}, 1, query.EfSearch(10_001))), where + `field "tags": vector_similarity`,
			"EfSearch is 10001, and the server takes at most 10000"},
		{"factor that is no number", filtered(tags.VectorSimilarity([]float32{1}, 1, query.Oversample(float32(math.NaN())))),
			where + `field "tags": vector_similarity: oversample`, "NaN and the infinities have no form in a request"},
		{"computed without a function", filtered(age.Computed("").Eq(1)), where + `field "age": computed`, "a function has no name"},
		{"computed with a wrong argument", filtered(age.Computed("mod", struct{}{}).Eq(1)), where + `field "age": computed: argument 0`,
			"a value of the Go type struct {} has no form in a request"},
		{"function without a name", filtered(age.Eq(query.Fn(""))), where + `field "age": eq: function ""`, "a function has no name"},
		{"wrong argument of a function", filtered(age.Eq(query.Fn("f", 1, struct{}{}))), where + `field "age": eq: function "f": argument 1`,
			"a value of the Go type struct {} has no form in a request"},
		{"operator that is none", filtered(age.Eq(query.Apply("pow", 1, 2))), `operation "a": where.value.$expr.op`,
			`"pow" is not one of add, sub, mul, div, mod, neg, concat, lower, upper, trim, length, and, or, not, eq, ne, gt, gte, lt, lte`},
		{"choice without a condition", filtered(age.Eq(query.Choose([]query.Choice{{If: age.Eq(1)}, {Then: 1}}, 2))),
			where + `field "age": eq: choice 1: cond: if`, "the filter is empty: a variable of the type Filter was never set"},
		{"last choice", filtered(age.Eq(query.Choose([]query.Choice{{If: age.Eq(1)}}, struct{}{}))), where + `field "age": eq: otherwise`,
			"a value of the Go type struct {} has no form in a request"},
		{"no column", in(users.Select()), selected, "no column is selected"},
		{"nil column", in(users.Select(nil)), selected, "a column is nil"},
		{"column that nobody made", in(users.Select(query.Column{})), selected, "the column is empty: a variable of the type Column was never set"},
		{"aggregate that nobody made", in(users.Select(query.Aggregate{})), selected, "the aggregate is empty: a variable of the type Aggregate was never set"},
		{"column without a name", in(users.Select(age.As(""))), selected, "a column has no name"},
		{"two columns of one name", in(users.Select(name, query.Path("address", "name"))), selected + ".items[1]", `two columns have the label "name": give one an alias`},
		{"column of a parameter", in(users.Select(query.Param("p"))), selected,
			"only fields, functions, arithmetic and plain constants make a column; give anything else to a function"},
		{"column of another operator", in(users.Select(query.Apply(query.OpMod, age, 2))), selected, `the operator "mod" makes no column: only add, sub, mul and div do`},
		{"column of too many arguments", in(users.Select(query.Apply(query.OpAdd, 1, 2, 3))), selected, `the operator "add" takes 2 arguments, not 3`},
		{"column of deep arithmetic", in(users.Select(sum)), selected, "arithmetic is nested deeper than 64 levels"},
		{"aggregate of nothing", in(users.Select(query.Sum(nil))), selected + ": sum", "the input is nil: give a field, an expression or Star"},
		{"aggregate of null", in(users.Select(query.Max(query.Literal(nil)))), selected + ": max", "null has no aggregate"},
		{"distinct rows", in(users.Select(query.CountAll().Distinct())), selected, "CountAll counts rows and cannot leave out equal ones: use Count of a field"},
		{"wrong argument of an aggregate", in(users.Select(query.AggregateFn("percentile", age, struct{}{}))), selected + `: aggregate "percentile": argument 0`,
			"a value of the Go type struct {} has no form in a request"},
		{"group of record ids", in(users.GroupBy(query.Identity())), `operation "a": group_by`, "the record id makes no groups: every record has its own"},
		{"condition on groups that are not there", in(users.Having(age.Gt(1))), `operation "a": having`, "Having is a condition on groups and needs GroupBy"},
		{"wrong condition on groups", in(users.GroupBy(age).Having(query.Filter{})), `operation "a": having`,
			"the filter is empty: a variable of the type Filter was never set"},
		{"order that nobody made", in(users.OrderBy(query.Order{})), `operation "a": order_by`, "the field is empty: a FieldPath is made by Field, Path or Identity"},
		{"page 0", in(users.Page(0, 10)), `operation "a": pagination`, "the first page is 1 and a page has at least one row, not page 0 of 10 rows"},
		{"page of nothing", in(users.Page(1, 0)), `operation "a": pagination`, "the first page is 1 and a page has at least one row, not page 1 of 0 rows"},
		{"page and limit", in(users.Limit(1).Page(1, 1)), `operation "a": pagination`, pages},
		{"page and key", in(users.Page(1, 1).After(1)), `operation "a": pagination`, pages},
		{"key and offset", in(users.After(1).Offset(1)), `operation "a": pagination`, "After and Offset exclude each other"},
		{"key of nothing", in(users.After()), `operation "a": after`, "the key is empty: it has the values that the last row has for OrderBy"},
		{"record id without a key", in(users.AfterID(recordID)), `operation "a": pagination`, "AfterID needs the key of the same row, see After"},
		{"moment that nobody made", in(users.AsOf(query.At{})), `operation "a": as_of: at`, "the moment is empty: an At is made by AtVersion or AtTime"},
		{"moment before the first one", in(users.History(query.Since(query.AtTime(time.Unix(-1, 0))))), `operation "a": history: from`,
			"the time 1969-12-31T23:59:59Z is before 1970"},
	})
}

func TestRefusedWrites(t *testing.T) {
	record := map[string]any{"name": "Ada"}
	check(t, []refused{
		{"insert of nothing", in(query.Insert[map[string]any]("users")), `operation "a"`, "there is no record to insert"},
		{"insert into nothing", in(query.Insert("", record)), `operation "a": insert_into`, "a table has no name"},
		{"second record", in(query.Insert("users", record, map[string]any{"x": struct{}{}})), `operation "a": record 1: "x"`,
			"a value of the Go type struct {} has no form in a request"},
		{"conflict of nothing", in(query.Insert("users", record).OnConflictSelect()), `operation "a": on_conflict`, "it needs the fields of a unique index"},
		{"conflict of a field without a name", in(query.Insert("users", record).OnConflictSelect("")), `operation "a": on_conflict`, "a field has no name"},
		{"conflict of one field twice", in(query.Insert("users", record).OnConflictSelect("name", "name")), `operation "a": on_conflict`, `the field "name" is given twice`},
		{"path in the returned fields", in(query.Insert("users", record).Returning(age, city)), `operation "a": returning: field "address"."city"`,
			"only a field of the record itself can stand here, not one inside of it"},
		{"record given twice", in(query.Insert("users", ordered("name", 1, "name", 2))), `operation "a": values[0].name`, "the member is given twice"},
		{"update to an unset expression", in(query.Update("users", query.Expr{})), `operation "a": set`,
			"the expression is empty: a variable of the Go type query.Expr was never set"},
		{"update with an unset filter", in(query.Update("users", record).Where(query.Filter{})), `operation "a": where`,
			"the filter is empty: a variable of the type Filter was never set"},
		{"update returning in no mode", in(query.Update("users", record).Returning("")), `operation "a": returning`,
			"the mode is empty: give ReturnChanged, ReturnUnchanged or ReturnAll"},
		{"update returning in another mode", in(query.Update("users", record).Returning("some")), `operation "a": select.return_mode`,
			`"some" is not one of all, changed, unchanged`},
		{"upsert by a wrong key", in(query.Upsert("users", map[string]any{"id": struct{}{}}, record)), `operation "a": key: "id"`,
			"a value of the Go type struct {} has no form in a request"},
		{"upsert of a wrong value", in(query.Upsert("users", record, map[string]any{"id": struct{}{}})), `operation "a": value: "id"`,
			"a value of the Go type struct {} has no form in a request"},
		{"delete without a filter", in(query.Delete("users", query.Filter{})), `operation "a": where`,
			"the filter is empty: a variable of the type Filter was never set"},
		{"call without a name", in(query.Call("")), `operation "a": call ""`, "a function has no name"},
		{"call with a wrong argument", in(query.Call("f", struct{}{})), `operation "a": call "f": argument 0`,
			"a value of the Go type struct {} has no form in a request"},
		{"call in no repository", in(query.Call("f").Repo("")), `operation "a": call "f": repo`, "a repository has no name"},
		{"subscription to nothing", in(query.Subscribe()), `operation "a": subscribe`, "there is no table to watch"},
		{"subscription that nobody made", in(query.SubscribeOp{}), `operation "a"`, "the subscription is empty: a SubscribeOp is made by Subscribe"},
		{"subscription to a table without a name", in(query.Subscribe(query.Watch(""))), `operation "a": watch "": table`, "a table has no name"},
		{"subscription to no change", in(query.Subscribe(query.Watch("t").On(""))), `operation "a": watch "t": events`, "the kind of change is empty"},
		{"subscription to another change", in(query.Subscribe(query.Watch("t").On("touch"))), `operation "a": subscribe[0].events`,
			`"touch" is not one of all, put, delete`},
		{"subscription with a wrong call", in(query.Subscribe(query.Watch("t")).DeliverCall(query.Call(""))), `operation "a": deliver: call ""`, "a function has no name"},
		{"end of no subscription", in(query.UnsubscribeOp{}), `operation "a"`, "the operation is empty: an UnsubscribeOp is made by Unsubscribe"},
		{"part of an event that is none", in(query.Subscribe(query.Watch("t")).DeliverCall(query.Call("f", query.Event("time")))),
			`operation "a": deliver.call.params[0].$event`, `"time" is not one of table, op, key, commit_version`},
	})
}

func TestRefusedBatches(t *testing.T) {
	two := query.NewBatch().Add("a", users).Add("b", users)
	waits := func(alias string) query.Query { return users.Where(age.Eq(query.Result(alias))) }
	check(t, []refused{
		{"alias without a name", of(query.NewBatch().Add("", users)), `operation ""`, "an operation has no name"},
		{"alias that is only a marker", of(query.NewBatch().Add("@", users)), `operation "@"`, "an operation has no name"},
		{"alias that is a number", of(query.NewBatch().Add("0", users)), `operation "0"`, `"0" is a number: it would be taken for a slot, not for a name`},
		{"alias given twice", of(two.Add("@b", users)), `operation "@b"`, "the alias is given twice; a leading `@` is no part of it"},
		{"no operation", of(query.NewBatch().Add("a", nil)), `operation "a"`, "the operation is nil"},
		{"dependency that is not there", of(two.Add("c", users, query.DependsOn("d"))), `operation "c": after[0]`, `there is no operation "d" here`},
		{"dependency without a name", of(two.Add("c", users, query.DependsOn("@"))), `operation "c": after`, "an operation has no name"},
		{"unset condition", of(two.Add("c", users, query.When(query.Filter{}))), `operation "c": when`,
			"the filter is empty: a variable of the type Filter was never set"},
		{"result that is not there", of(two.Add("c", waits("d"))), `operation "c": where.value.$query`, `there is no operation "d" here`},
		{"result without an alias", of(two.Add("c", waits(""))), `operation "c": where: field "age": eq: result ""`, "an operation has no name"},
		{"path that is broken off", of(two.Add("c", users.Where(age.Eq(query.Result("a").Path("[0"))))), `operation "c": where.value.path`, `the path is malformed at "[0"`},
		{"path of nothing", of(two.Add("c", users.Where(age.Eq(query.Result("a").Path(""))))), `operation "c": where: field "age": eq: result "a"`, "the path is empty"},
		{"path that is not UTF-8", of(two.Add("c", users.Where(age.Eq(query.Result("a").Path("\xff"))))), `operation "c": where: field "age": eq: result "a"`,
			`the text "\xff" is not valid UTF-8`},
		{"column of nothing", of(two.Add("c", users.Where(age.Eq(query.Result("a").Column())))), `operation "c": where: field "age": eq: result "a"`, "no field is named"},
		{"column with a dot", of(two.Add("c", users.Where(age.Eq(query.Result("a").First().Field("x.y"))))), `operation "c": where: field "age": eq: result "a"`,
			"the path of a result cannot name the field \"x.y\": it is empty or has one of `.`, `[`, `]`"},
		{"operation that waits for itself", of(query.NewBatch().Add("a", waits("@a"))), `operation "a"`, "it waits for itself"},
		{"operations that wait for each other", of(query.NewBatch().
			Add("a", users, query.DependsOn("@c")).
			Add("b", query.Insert("users", map[string]any{"x": []any{query.Fn("f", query.Result("a"))}})).
			Add("c", users, query.When(query.Result("b").Count().Gt(0)))), `operation "a"`, `it waits for "c", which waits for "b", which waits for it`},
		{"loop over its own result", of(query.NewBatch().Add("a", query.ForEach(query.Result("a"), "x", two))), `operation "a"`, "it waits for itself"},
		{"binding of its own result", of(query.NewBatch().Add("a", query.SubBatch(two).Bind("x", query.Result("a")))), `operation "a"`, "it waits for itself"},
		{"result of the batch around", of(two.Add("c", query.SubBatch(query.NewBatch().Add("d", waits("a"))))),
			`operation "c": operation "d": where.value.$query`, `there is no operation "a" here`},
		{"parameter that is not bound", of(two.Add("c", query.SubBatch(query.NewBatch().Add("d", users.Where(age.Eq(query.Param("x"))))).Bind("y", 1))),
			`operation "c": operation "d": where.value.$param`, `there is no binding "x" here`},
		{"parameter without a name", filtered(age.Eq(query.Param(""))), `operation "a": where: field "age": eq`, "a parameter has no name"},
		{"mistake in a nested batch", of(two.Add("c", query.SubBatch(query.NewBatch().Add("d", query.From(""))))), `operation "c": operation "d": from`, "a table has no name"},
		{"mistake in a loop", of(two.Add("two words", query.ForEach([]any{1}, "x", query.NewBatch().Add("d e", waits("f"))))),
			`operation "two words": operation "d e": where.value.$query`, `there is no operation "f" here`},
		{"mistake in an operation with a long alias", of(two.Add(strings.Repeat("x", 70), waits("d"))),
			`operation "` + strings.Repeat("x", 64) + `...": where.value.$query`, `there is no operation "d" here`},
		{"binding without a name", of(two.Add("c", query.SubBatch(two).Bind("", 1))), `operation "c": bind ""`, "a binding has no name"},
		{"binding of a wrong value", of(two.Add("c", query.SubBatch(two).Bind("x", struct{}{}))), `operation "c": bind "x"`,
			"a value of the Go type struct {} has no form in a request"},
		{"binding given twice", of(two.Add("c", query.SubBatch(two).Bind("x", 1).Bind("@x", 2))), `operation "c": bind.@x`,
			"\"x\" is given twice; a leading `@` is no part of the name"},
		{"loop over a wrong value", of(two.Add("c", query.ForEach(struct{}{}, "x", two))), `operation "c": over`, "a value of the Go type struct {} has no form in a request"},
		{"loop without a name for the item", of(two.Add("c", query.ForEach([]any{1}, "", two))), `operation "c": bind_row`, "the item has no name"},
		{"switch without branches", of(two.Switch(nil, query.Branch{Alias: "c", Op: users})), "", "Switch has no branches"},
		{"branch without a condition", of(two.Switch([]query.Branch{{Alias: "c", Op: users}}, query.Branch{Alias: "d", Op: users})), `operation "c": when`,
			"the filter is empty: a variable of the type Filter was never set"},
		{"last branch with a condition", of(two.Switch([]query.Branch{{Alias: "c", If: age.Eq(1), Op: users}}, query.Branch{Alias: "d", If: age.Eq(2), Op: users})),
			`operation "d"`, "the last branch of Switch has no condition"},
		{"name that is empty", of(two.Name("")), "name", "the batch has no name"},
		{"id that is not UTF-8", of(two.TextID("\xff")), "id", `the text "\xff" is not valid UTF-8`},
		{"isolation of nothing", of(two.Isolation("")), "isolation", "the level is empty"},
		{"isolation nobody knows", of(two.Isolation("none")), "batch.isolation", `"none" is not one of snapshot, serializable, pessimistic`},
		{"durability of nothing", of(two.Durability("")), "durability", "the level is empty"},
		{"index visibility of nothing", of(two.IndexVisibility("")), "index_visibility", "the kind is empty"},
		{"wait of a negative time", of(two.WaitVisibleFor(-time.Second)), "visibility_wait", "-1s is not a number of whole milliseconds"},
		{"wait of less than a millisecond", of(two.WaitVisibleFor(time.Microsecond)), "visibility_wait", "1µs is not a number of whole milliseconds"},
		{"limit of a part of a second", of(two.Limits(query.MaxExecutionTime(time.Millisecond))), "limits: max_execution_time_secs", "1ms is not a number of whole seconds"},
		{"result of an operation that is not there", of(two.ReturnOnly("a", "c")), "batch.return_only[1]", `there is no operation "c" here`},
		{"result of an operation without a name", of(two.ReturnOnly("")), "return_only", "an operation has no name"},
	})
}

func TestRefusedRequests(t *testing.T) {
	check(t, []refused{
		{"batch in no database", query.Execute("", query.NewBatch()), "", "a database has no name"},
		{"cursor in no database", query.CreateCursor("", users, 1), "", "a database has no name"},
		{"cursor of empty pages", query.CreateCursor("app", users, 0), "page_size", "a page has at least one record"},
		{"cursor with a mistake", query.CreateCursor("app", query.From(""), 1), "query: from", "a table has no name"},
		{"cursor with a parameter", query.CreateCursor("app", users.Where(age.Eq(query.Param("x"))), 1), "query.where.value.$param", `there is no binding "x" here`},
		{"request that nobody made", query.Request{}, "op", "a request names itself in this member"},
	})
}

func TestTextOfAMistake(t *testing.T) {
	_, err := filtered(age.Gte(time.Time{})).Named()
	const want = `query: operation "a": where: field "age": gte: a value of the Go type time.Time has no form in a request`
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
	_, err = query.Execute("", query.NewBatch()).Named()
	if err == nil || err.Error() != "query: a database has no name" {
		t.Errorf("got %v", err)
	}
}
