// Package query builds requests of the query language: reads, writes, calls of stored
// functions, batches of them, cursors and subscriptions.
//
//	adults := query.From("users").
//		Where(query.Field("age").Gte(18)).
//		OrderBy(query.Field("name").Asc()).
//		Limit(10)
//	request := query.Execute("app", query.NewBatch().Add("adults", adults))
//
// # Values that do not change
//
// Every step gives a new value and leaves the old one as it was, so a query, a filter or
// a batch may be kept, extended in several ways and used by many goroutines. What the
// caller gives, a map or a slice, is copied at once.
//
// # Mistakes
//
// A step never panics and returns no error. The first mistake is remembered with its
// place, and Request.Named returns it as an *Error:
//
//	query: operation "adults": where: field "age": gte: a value of the Go type time.Time has no form in a request
//
// # Values and expressions
//
// Where a parameter has the type any, and inside of a record, these Go types are taken:
//
//	nil                              null
//	bool, string                     as they are; a text is UTF-8
//	int, int8 to int64               a 64-bit integer with a sign
//	uint, uint8 to uint64            an unsigned one
//	float32, float64                 a 64-bit float, never NaN or infinite
//	*big.Int, big.Int                an integer; beyond 64 bits it can only be compared
//	value.Decimal                    its exact text, without an exponent
//	[]byte                           bytes
//	value.RecordID                   the text of the id
//	[]any, value.List                a list; List makes one of any other slice
//	map[string]any, value.Object     a map, only in a record; the second one has an order
//	FieldPath, Expr, ResultRef, RowRef
//	                                 what this package makes: a field, an expression, a result
//
// A Go integer stays an integer and a Go float a float: 5 and 5.0 are different values in
// a record, and equal in a comparison. A type of the program that is based on one of
// these has to be converted.
//
// Data and expressions cannot be confused. A map is data whatever its keys are, `$fn`
// included, and an expression comes only from a function of this package. The server
// refuses an inserted record with one of its own words as a key.
package query

import (
	"slices"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// mainRepo is the repository of a table that names none.
const mainRepo = "main"

// table is a table in its repository.
type table struct{ repo, name string }

// part is its name in `main`, else [repository, table].
func (t table) part() form.Part {
	if t.name == "" {
		return form.Part{Err: form.Refuse("no table is named")}
	}
	if t.repo == "" || t.repo == mainRepo {
		return form.Part{Tree: t.name}
	}
	return form.Part{Tree: []any{t.repo, t.name}}
}

// mistake is the first error of a builder.
type mistake struct{ err error }

func (m *mistake) note(err error, steps ...string) {
	if m.err == nil {
		m.err = form.In(err, steps...)
	}
}

// start names the table of a builder; member is where the request has it.
func (m *mistake) start(name, member string) table {
	m.note(form.Name(name, "a table"), member)
	return table{name: name}
}

// add adds conditions to those of a builder; member is where the request has them.
func (m *mistake) add(before *Filter, filters []Filter, member string) *Filter {
	for _, filter := range filters {
		before = joined("and", before, filter)
		m.note(before.part().Err, member)
	}
	return before
}

// inRepo changes the repository of a table.
func (m *mistake) inRepo(t *table, repo string) {
	m.note(form.Name(repo, "a repository"), "repo")
	t.repo = repo
}

// Query reads records of one table. It begins with From.
type Query struct {
	mistake
	table    table
	columns  []any
	selects  selects
	distinct bool
	where    *Filter
	groups   []any
	having   *Filter
	order    []any
	page     page
	temporal value.Object

	countTotal, withVersion, explain bool
}

// selects says what a query gives: whole records when it says nothing.
type selects uint8

const (
	selectsAll selects = iota + 1
	selectsColumns
)

// From reads a table of the repository `main`. Without Select it gives whole records.
func From(name string) Query {
	var q Query
	q.table = q.start(name, "from")
	return q
}

// Repo reads the table of this name in another repository.
func (q Query) Repo(name string) Query {
	q.inRepo(&q.table, name)
	return q
}

// Select adds output columns: fields, aggregates, functions and arithmetic of fields. Two
// columns of the same name are refused, so one of them needs As.
func (q Query) Select(columns ...Selection) Query {
	q.columns, q.selects = slices.Clip(q.columns), selectsColumns
	if len(columns) == 0 {
		q.note(form.Refuse("no column is selected"), "select")
	}
	for _, column := range columns {
		if column == nil {
			q.note(form.Refuse("a column is nil"), "select")
			continue
		}
		part := column.column().part()
		q.note(part.Err, "select")
		q.columns = append(q.columns, part.Tree)
	}
	return q
}

// SelectAll gives whole records again, whatever Select has named before.
func (q Query) SelectAll() Query {
	q.columns, q.selects = nil, selectsAll
	return q
}

// Distinct leaves out rows that are equal to another one.
func (q Query) Distinct() Query {
	q.distinct = true
	return q
}

// Where adds conditions: a row has to meet all that were given. OrWhere widens them.
func (q Query) Where(filters ...Filter) Query {
	q.where = q.add(q.where, filters, "where")
	return q
}

// OrWhere takes also the rows that meet this filter, instead of the conditions before.
func (q Query) OrWhere(filter Filter) Query {
	q.where = joined("or", q.where, filter)
	q.note(q.where.part().Err, "where")
	return q
}

// GroupBy adds fields whose equal values make one group.
func (q Query) GroupBy(fields ...FieldPath) Query {
	q.groups = slices.Clip(q.groups)
	for _, field := range fields {
		err := field.check()
		if err == nil && field.identity {
			err = form.Refuse("the record id makes no groups: every record has its own")
		}
		q.note(err, "group_by")
		q.groups = append(q.groups, field.tree())
	}
	return q
}

// Having adds conditions on the groups. A single name is a column of Select: its alias,
// or `sum_total` for Sum(Field("total")) and `count` for CountAll.
func (q Query) Having(filters ...Filter) Query {
	q.having = q.add(q.having, filters, "having")
	return q
}

// Order is one key of the order of rows, made by FieldPath.Asc or FieldPath.Desc.
type Order struct {
	field            FieldPath
	direction, nulls string
}

// Asc orders by the field, the least value first.
func (f FieldPath) Asc() Order { return Order{field: f, direction: "asc"} }

// Desc orders by the field, the greatest value first.
func (f FieldPath) Desc() Order { return Order{field: f, direction: "desc"} }

// NullsFirst puts rows without a value before all others.
func (o Order) NullsFirst() Order {
	o.nulls = "first"
	return o
}

// NullsLast puts rows without a value after all others.
func (o Order) NullsLast() Order {
	o.nulls = "last"
	return o
}

// OrderBy adds keys of the order. A single name may be a column of Select, as in Having.
func (q Query) OrderBy(keys ...Order) Query {
	q.order = slices.Clip(q.order)
	for _, key := range keys {
		q.note(key.field.check(), "order_by")
		item := value.Object{{Name: "field", Value: key.field.tree()}, {Name: "direction", Value: key.direction}}
		if key.nulls != "" {
			item = append(item, value.Member{Name: "nulls", Value: key.nulls})
		}
		q.order = append(q.order, item)
	}
	return q
}

// page is the part of the rows that a query gives.
type page struct {
	limit, offset *uint64
	number, size  uint64
	numbered      bool
	key           []any
	keyed         bool
	afterID       *value.RecordID
}

// Limit gives at most so many rows.
func (q Query) Limit(rows uint64) Query {
	q.page.limit = &rows
	return q
}

// Offset leaves out the first rows. They are read all the same: for deep pages see After.
func (q Query) Offset(rows uint64) Query {
	q.page.offset = &rows
	return q
}

// Page gives one page of a fixed size; the first page is 1.
func (q Query) Page(number, size uint64) Query {
	q.page.number, q.page.size, q.page.numbered = number, size, true
	return q
}

// After goes on behind a row: the key holds its values of OrderBy, one for each of them.
// Rows with an equal key are lost without AfterID. Limit says how many rows follow.
func (q Query) After(key ...any) Query {
	part := form.Value(key, form.Data)
	if len(key) == 0 {
		part.Err = form.Refuse("the key is empty: it has the values that the last row has for OrderBy")
	}
	q.note(part.Err, "after")
	q.page.key, _ = part.Tree.([]any)
	q.page.keyed = true
	return q
}

// AfterID names the row that After goes on behind, so that others with the same key are
// neither lost nor given twice.
func (q Query) AfterID(id value.RecordID) Query {
	q.page.afterID = &id
	return q
}

func (p page) part() form.Part {
	var o form.Object
	set := func(name string, number *uint64) {
		if number != nil {
			o.Set(name, *number)
		}
	}
	switch {
	case p.numbered && (p.limit != nil || p.offset != nil || p.keyed):
		return form.Part{Err: form.Refuse("Page stands alone, without Limit, Offset and After")}
	case p.keyed && p.offset != nil:
		return form.Part{Err: form.Refuse("After and Offset exclude each other")}
	case p.afterID != nil && !p.keyed:
		return form.Part{Err: form.Refuse("AfterID needs the key of the same row, see After")}
	case p.numbered:
		if p.number == 0 || p.size == 0 {
			return form.Part{Err: form.Refuse("the first page is 1 and a page has at least one row, not page %d of %d rows", p.number, p.size)}
		}
		o.Set("mode", "Page")
		o.Set("page", p.number)
		o.Set("page_size", p.size)
	case p.keyed:
		o.Set("mode", "After")
		o.Set("key", p.key)
		set("limit", p.limit)
		if p.afterID != nil {
			o.Set("after_id", *p.afterID)
		}
	case p.limit != nil || p.offset != nil:
		o.Set("mode", "LimitOffset")
		if p.offset == nil {
			p.offset = new(uint64)
		}
		o.Set("offset", *p.offset)
		set("limit", p.limit)
	default:
		return form.Part{}
	}
	return o.Part()
}

// CountTotal counts all rows that match, not only those of the page. That costs a full
// count.
func (q Query) CountTotal() Query {
	q.countTotal = true
	return q
}

// At is a moment in the history of a table.
type At struct {
	kind  string
	point uint64
	err   error
}

// AtVersion is the moment of an exact version, such as a reply carries.
func AtVersion(version uint64) At { return At{kind: "version", point: version} }

// AtTime is the last version that was committed by this time, counted in milliseconds. A
// clock that was set back makes it less exact than AtVersion.
func AtTime(moment time.Time) At {
	at := At{kind: "timestamp"}
	if since := moment.UnixMilli(); since >= 0 {
		at.point = uint64(since)
	} else {
		at.err = form.Refuse("the time %s is before 1970", moment.UTC().Format(time.RFC3339))
	}
	return at
}

func (at At) part() form.Part {
	if at.kind == "" {
		return form.Part{Err: form.Refuse("the moment is empty: an At is made by AtVersion or AtTime")}
	}
	return form.Part{Tree: value.Object{{Name: at.kind, Value: at.point}}, Err: at.err}
}

// AsOf reads the table as it was. WithVersion and Explain are refused beside it.
func (q Query) AsOf(at At) Query {
	var o form.Object
	o.Set("kind", "as_of")
	o.Put("at", at.part())
	return q.at("as_of", o)
}

// HistoryOption bounds or orders a history.
type HistoryOption func(*history)

type history struct {
	from, to *At
	limit    *uint64
	order    string
}

// Since begins a history at this moment.
func Since(at At) HistoryOption { return func(h *history) { h.from = &at } }

// Until ends a history at this moment.
func Until(at At) HistoryOption { return func(h *history) { h.to = &at } }

// AtMost gives only so many versions.
func AtMost(versions uint64) HistoryOption { return func(h *history) { h.limit = &versions } }

// NewestFirst turns the order of a history round; without it the oldest version is first.
func NewestFirst() HistoryOption { return func(h *history) { h.order = "desc" } }

// History gives the versions of the records instead of their present state, as far as the
// table keeps them. Such a read has no order, groups, aggregates, After or Explain.
func (q Query) History(options ...HistoryOption) Query {
	h := history{order: "asc"}
	apply(&h, options)
	var o form.Object
	o.Set("kind", "history")
	o.Set("order", h.order)
	if h.from != nil {
		o.Put("from", h.from.part())
	}
	if h.to != nil {
		o.Put("to", h.to.part())
	}
	if h.limit != nil {
		o.Set("limit", *h.limit)
	}
	return q.at("history", o)
}

func (q Query) at(step string, o form.Object) Query {
	part := o.Part()
	q.note(part.Err, step)
	q.temporal, _ = part.Tree.(value.Object)
	return q
}

// WithVersion gives the version of each record beside it, for ExpectedVersion of a write.
func (q Query) WithVersion() Query {
	q.withVersion = true
	return q
}

// Explain gives the plan of the query instead of rows: nothing is read.
func (q Query) Explain() Query {
	q.explain = true
	return q
}

// Operation is for the packages of this module.
func (q Query) Operation() form.Part {
	var o form.Object
	o.Fail(q.err)
	o.Put("from", q.table.part())
	if q.selects != 0 || q.distinct {
		columns := q.columns
		if q.selects != selectsColumns {
			columns = []any{value.Object{{Name: "type", Value: "all"}}}
		}
		o.Set("select", value.Object{{Name: "items", Value: columns}, {Name: "distinct", Value: q.distinct}})
	}
	if q.where != nil {
		o.Put("where", q.where.part())
	}
	switch {
	case len(q.groups) > 0:
		var group form.Object
		group.Set("fields", q.groups)
		if q.having != nil {
			group.Put("having", q.having.part())
		}
		o.Put("group_by", group.Part())
	case q.having != nil:
		o.Fail(form.In(form.Refuse("Having is a condition on groups and needs GroupBy"), "having"))
	}
	if len(q.order) > 0 {
		o.Set("order_by", value.Object{{Name: "items", Value: q.order}})
	}
	if pages := q.page.part(); pages.Tree != nil || pages.Err != nil {
		o.Put("pagination", pages)
	}
	flag := func(name string, on bool) {
		if on {
			o.Set(name, true)
		}
	}
	flag("count_total", q.countTotal)
	if q.temporal != nil {
		o.Set("temporal", q.temporal)
	}
	flag("with_version", q.withVersion)
	flag("explain", q.explain)
	return o.Part()
}

// Selection is a column for Select: a FieldPath, an Aggregate, an Expr, or one of them
// with a name of its own, a Column.
type Selection interface {
	column() Column
}

// Column is an output column with its name.
type Column struct {
	item  value.Object
	alias string
	err   error
}

func (c Column) column() Column { return c }

// As gives the column another name.
func (c Column) As(alias string) Column {
	if c.err == nil {
		c.err = form.Name(alias, "a column")
	}
	c.alias = alias
	return c
}

func (c Column) part() form.Part {
	switch {
	case c.err != nil:
		return form.Part{Err: c.err}
	case c.item == nil:
		return form.Part{Err: form.Refuse("the column is empty: a variable of the type Column was never set")}
	case c.alias == "":
		return form.Part{Tree: c.item}
	}
	return form.Part{Tree: append(slices.Clip(c.item), value.Member{Name: "alias", Value: c.alias})}
}

func (f FieldPath) column() Column {
	return Column{item: value.Object{{Name: "type", Value: "field"}, {Name: "path", Value: f.tree()}}, err: f.check()}
}

// As gives the field another name among the columns of a query.
func (f FieldPath) As(alias string) Column { return f.column().As(alias) }

// column makes a column of an expression: a function has a form of its own, arithmetic
// another one. The rest can stand only in the arguments of a function.
func (e Expr) column() Column {
	part := form.Value(e, form.Operand)
	if part.Err != nil {
		return Column{err: part.Err}
	}
	if call, isCall := memberOf(part.Tree, "$fn"); isCall {
		name, args := call, any([]any{})
		if members, hasArgs := call.(value.Object); hasArgs {
			name, args = members[0].Value, members[1].Value
		}
		return Column{item: value.Object{{Name: "type", Value: "function"}, {Name: "name", Value: name}, {Name: "args", Value: args}}}
	}
	tree, err := arithmetic(part.Tree, 0)
	return Column{item: value.Object{{Name: "type", Value: "expr"}, {Name: "expr", Value: tree}}, err: err}
}

// memberOf is the value of an object that has only this member.
func memberOf(node any, name string) (inner any, ok bool) {
	object, _ := node.(value.Object)
	if len(object) != 1 || object[0].Name != name {
		return nil, false
	}
	return object[0].Value, true
}

// maxArithmetic is how deep arithmetic of a column is nested; the server takes no more.
const maxArithmetic = 64

// arithmetic gives an expression in the form that a column has for it.
func arithmetic(node any, depth int) (any, error) {
	if depth > maxArithmetic {
		return nil, form.Refuse("arithmetic is nested deeper than %d levels", maxArithmetic)
	}
	if path, isField := memberOf(node, "$ref"); isField {
		return value.Object{{Name: "op", Value: "field"}, {Name: "path", Value: path}}, nil
	}
	expression, isExpression := memberOf(node, "$expr")
	if !isExpression {
		switch node.(type) {
		case nil, bool, string, int64, uint64, float64:
			return value.Object{{Name: "op", Value: "literal"}, {Name: "value", Value: node}}, nil
		}
		return nil, form.Refuse("only fields, functions, arithmetic and plain constants make a column; give anything else to a function")
	}
	members, _ := expression.(value.Object)
	op, args := members[0].Value, members[1].Value.([]any)
	switch op {
	case string(OpAdd), string(OpSub), string(OpMul), string(OpDiv):
	default:
		return nil, form.Refuse("the operator %q makes no column: only add, sub, mul and div do", op)
	}
	if len(args) != 2 {
		return nil, form.Refuse("the operator %q takes 2 arguments, not %d", op, len(args))
	}
	left, err := arithmetic(args[0], depth+1)
	if err != nil {
		return nil, err
	}
	right, err := arithmetic(args[1], depth+1)
	if err != nil {
		return nil, err
	}
	return value.Object{{Name: "op", Value: op}, {Name: "left", Value: left}, {Name: "right", Value: right}}, nil
}

// Input is what an aggregate works on: a FieldPath, an Expr that is worked out for each
// row, or Star.
type Input interface {
	// input gives the field, or the expression in the place of one.
	input() (field, expression any, err error)
}

func (f FieldPath) input() (field, expression any, err error) { return f.tree(), nil, f.check() }

func (e Expr) input() (field, expression any, err error) {
	part := form.Value(e, form.Operand)
	if part.Err == nil && part.Tree == nil {
		// Without an expression the wire means whole rows.
		part.Err = form.Refuse("null has no aggregate")
	}
	return nil, part.Tree, part.Err
}

type star struct{}

func (star) input() (field, expression any, err error) { return nil, nil, nil }

// Star is the whole row, the `*` of COUNT(*).
func Star() Input { return star{} }

// Aggregate is a value of all rows, or of all rows of a group.
type Aggregate struct {
	// head are the members before `distinct`, input is what stands for the field.
	head     value.Object
	input    any
	distinct bool
	// rows: this is CountAll, which has no other members.
	rows bool
	err  error
}

// CountAll counts rows.
func CountAll() Aggregate {
	return Aggregate{head: value.Object{{Name: "type", Value: "count_all"}}, rows: true}
}

// Count counts the rows whose value is not null.
func Count(of Input) Aggregate { return aggregate("count", of) }

// Sum adds up the values.
func Sum(of Input) Aggregate { return aggregate("sum", of) }

// Avg is the mean of the values.
func Avg(of Input) Aggregate { return aggregate("avg", of) }

// Min is the least value.
func Min(of Input) Aggregate { return aggregate("min", of) }

// Max is the greatest value.
func Max(of Input) Aggregate { return aggregate("max", of) }

// AggregateFn is an aggregate of the function library: `median`, `stddev`, or
// `percentile` with 0.9 as its argument.
func AggregateFn(name string, of Input, args ...any) Aggregate {
	var o form.Object
	o.Fail(form.Name(name, "an aggregate"))
	o.Set("type", "aggregate_fn")
	o.Set("name", name)
	a := over(o, of, form.Quote("aggregate", name))
	items, err := form.Values(args, "argument")
	if a.err == nil {
		a.err = form.In(err, form.Quote("aggregate", name))
	}
	a.head = append(a.head, value.Member{Name: "args", Value: items})
	return a
}

func aggregate(function string, of Input) Aggregate {
	var o form.Object
	o.Set("type", "aggregate")
	o.Set("func", function)
	return over(o, of, function)
}

// over adds what an aggregate works on.
func over(o form.Object, of Input, step string) Aggregate {
	var expression any
	if of == nil {
		o.Fail(form.Refuse("the input is nil: give a field, an expression or Star"))
		o.Set("field", nil)
	} else {
		field, input, err := of.input()
		o.Fail(err)
		o.Set("field", field)
		expression = input
	}
	part := o.Part()
	head, _ := part.Tree.(value.Object)
	return Aggregate{head: head, input: expression, err: form.In(part.Err, step)}
}

// Distinct takes equal values once.
func (a Aggregate) Distinct() Aggregate {
	if a.rows && a.err == nil {
		a.err = form.Refuse("CountAll counts rows and cannot leave out equal ones: use Count of a field")
	}
	a.distinct = true
	return a
}

// As names the column. Without it the name is `count`, or `sum_total` for the sum of the
// field `total`.
func (a Aggregate) As(alias string) Column { return a.column().As(alias) }

func (a Aggregate) column() Column {
	switch {
	case a.err != nil || a.rows:
		return Column{item: a.head, err: a.err}
	case a.head == nil:
		return Column{err: form.Refuse("the aggregate is empty: a variable of the type Aggregate was never set")}
	}
	item := append(slices.Clip(a.head), value.Member{Name: "distinct", Value: a.distinct})
	if a.input != nil {
		item = append(item, value.Member{Name: "input", Value: a.input})
	}
	return Column{item: item}
}
