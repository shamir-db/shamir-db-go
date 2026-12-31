// Package query builds requests of the query language: reads, writes, calls of stored
// functions, batches of them, cursors and subscriptions.
//
//	adults := query.From("users").
//		Where(query.Field("age").Gte(18)).
//		OrderBy(query.Field("name").Asc()).
//		Limit(10)
//	request := query.ExecuteRequest("app", query.NewBatch().Add("adults", adults))
//
// The package only builds: a Request is given to the client, which sends it.
//
// # Values that do not change
//
// Every step gives a new value and leaves the old one as it was, so its result has to be
// kept, as that of append has:
//
//	adults = adults.Where(query.Field("active").Eq(true)) // not only adults.Where(…)
//
// A query, a filter or a batch may be extended in several ways and used by many
// goroutines. What the caller gives, a map or a slice, is copied at once.
//
// Two builders are not compared with == or reflect.DeepEqual, which tells even equal ones
// apart: a test compares the texts that Request.Named gives for them.
//
// # Mistakes
//
// A step never panics and returns no error. The first mistake is remembered with its
// place, and Request.Named returns it as an *Error:
//
//	query: operation "adults": Where: field "age": Gte: a value of the Go type time.Time has no form in a request
//
// A word with a capital letter is the call of that name, one without is a parameter.
//
// Neither an error nor a printed builder shows a value of the caller, because it may be a
// secret. Printing has one limit, which is that of package fmt: a struct of the program that
// has a builder in a field without a capital letter is printed with everything in it. A
// Request, a Batch, and SubBatchOp, ForEachOp and SubscribeOp, which may have a batch inside,
// keep their values to themselves there too.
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
//	*big.Int, big.Int                an integer; beyond 64 bits only for Eq, Ne, In and NotIn
//	json.Number                      an integer, or a float when it has a fraction or an exponent
//	value.Decimal                    its exact text, without an exponent
//	[]byte                           bytes
//	value.RecordID                   the text of the id
//	[]any, value.List, []string, []int, []int64, []float32, []float64, []bool,
//	[]map[string]any                 a list; List makes one of any other slice
//	map[string]any, value.Object     a map, only in a record; the second one has an order
//	FieldPath, Expr, ResultRef, RowRef
//	                                 what this package makes: a field, an expression, a result
//
// A Go integer stays an integer and a Go float a float: 5 and 5.0 are different values in
// a record, and equal in a comparison. What json.Unmarshal puts into an any is a float
// also where the text has an integer; json.Decoder.UseNumber keeps them apart. A type of
// the program that is based on one of these has to be converted, except in a field of a struct.
//
// The server has no decimals. A value.Decimal is stored and compared as its text, where
// "9.5" comes after "10", so it is refused where numbers are put in an order or
// calculated with.
//
// Data and expressions cannot be confused. A map is data whatever its keys are, `$fn`
// included, and an expression comes only from a function of this package. The server
// refuses an inserted record with one of its own words as a key.
//
// # Structs
//
// A struct whose fields have the tag `shamir` is a record, and so is a pointer to one. The tags
// are those that Decode of package shamir reads, so a record goes into a struct and back again:
//
//	type User struct {
//		ID    value.RecordID `shamir:"_id"`
//		Name  string         `shamir:"name"`
//		Phone string         `shamir:"phone,omitzero"`
//		Home  *Address       `shamir:"home"`
//		Since time.Time      `shamir:"since"`
//		Rest  map[string]any `shamir:",rest"`
//	}
//
// Every field is written, also an empty one: a pointer, a slice and a map that are nil as null,
// an empty text as an empty text. Only an option behind the name changes that:
//
//	omitzero    the zero value is left out: a new record does not have the field, and an update
//	            keeps the stored one. It is the omitzero of encoding/json
//	nullzero    the zero value is written as null, and null is read as the zero value
//
// Both ask the method IsZero of a type that has one. There is no omitempty: it would leave out an
// empty slice too, which would be nil when it is read again.
//
// An id or a time that was never set is written as it is, `1111111111111111` and the year 1, unless
// it has an option or is a pointer. A rule of the table takes null only when it is Nullable, and
// gives its Default only to a field that is not there. omitzero leaves the field out; where zero
// means something too, take a pointer with omitzero, or the Default replaces what was set.
//
// In a map[string]any and in a field of the type any a nil slice of the list above is an empty
// list, nil bytes are empty bytes, and a nil map is an empty object.
//
// The members of the rest are written beside the fields. The field `_id` of the record itself is
// never written, see Insert and Update; one of a struct inside of it is a field like others.
//
// A field may have every type that Decode reads: booleans, numbers, texts, bytes, big.Int,
// value.Decimal, value.RecordID, types that are based on one of the simple ones, pointers, slices,
// arrays and maps of all these, other structs with tags, and types with UnmarshalText, which are
// written by their MarshalText. So a time.Time is a text, `2026-03-01T09:30:00Z`, which is for
// reading and not for ranges; an offset with seconds is refused, because the text has none. A type
// that Decode can not read is refused, whatever its value is. An expression stands in a field of
// the type any, or in the rest.
//
// In a map[string]any such a struct stands for a map: map[string]any{"home": home}. Pointers to
// structs, and slices and maps of them, are values there too.
package query

import (
	"fmt"
	"slices"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Query reads records of one table. It begins with From.
type Query struct {
	first    form.First
	table    form.Table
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
	q.table = q.first.Table(name, "From")
	return q
}

// Repo reads the table of this name in another repository.
func (q Query) Repo(name string) Query {
	q.table = q.first.InRepo(q.table, name)
	return q
}

// Format shows the table, and none of the values.
func (q Query) Format(state fmt.State, _ rune) { form.Show(state, "query.Query", q.table.String()) }

// Select adds output columns: fields, aggregates, functions and arithmetic of fields. Two
// columns of the same name are refused, so one of them needs As.
func (q Query) Select(columns ...Selection) Query {
	q.columns, q.selects = slices.Clip(q.columns), selectsColumns
	if len(columns) == 0 {
		q.first.Note(form.Refuse("no column is selected"), "Select")
	}
	for _, selected := range columns {
		step := form.Item("column", len(q.columns))
		var part form.Part
		if form.IsNil(selected) {
			part.Err = form.Refuse("the column is nil")
		} else {
			part = selected.column().part()
		}
		q.first.Note(part.Err, "Select", step)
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

// Where adds conditions: a row has to meet all that were given. Without any it changes
// nothing. OrWhere widens the conditions.
func (q Query) Where(filters ...Filter) Query {
	q.where = joinedAll(&q.first, q.where, filters, "Where")
	return q
}

// OrWhere takes also the rows that meet this filter, instead of the conditions before.
func (q Query) OrWhere(filter Filter) Query {
	q.where = joined("or", q.where, filter)
	q.first.Note(q.where.Condition().Err, "OrWhere")
	return q
}

// GroupBy adds fields whose equal values make one group.
func (q Query) GroupBy(fields ...FieldPath) Query {
	q.groups = slices.Clip(q.groups)
	for _, field := range fields {
		q.first.Note(field.field("the record id makes no groups: every record has its own"), "GroupBy")
		q.groups = append(q.groups, field.tree())
	}
	return q
}

// Having adds conditions on the groups. A single name is a column of Select: its alias,
// or `sum_total` for Sum(Field("total")) and `count` for CountAll.
//
// In a value, on the right side or in a function, a field is one of the group: a single name
// that GroupBy has, or that Select has as a plain field. The server does not find a computed
// column there, so one is refused.
func (q Query) Having(filters ...Filter) Query {
	q.having = joinedAll(&q.first, q.having, filters, "Having")
	return q
}

// checkHaving refuses a field in the values of Having that no group has.
func (q Query) checkHaving() error {
	// A group has its keys and the plainly selected fields under their last names. A column
	// that has such a name and is something else would be taken for the wrong one.
	inGroup, taken := map[any]bool{}, map[any]bool{}
	last := func(path any) any {
		names, _ := path.([]any)
		if len(names) == 0 {
			return nil
		}
		return names[len(names)-1]
	}
	for _, key := range q.groups {
		inGroup[last(key)] = true
	}
	for _, column := range q.columns {
		path, _ := tree.Get(column, "path")
		name := last(path)
		inGroup[name] = true
		if alias, renamed := tree.Get(column, "alias"); renamed && alias != name {
			taken[alias] = true
		}
	}
	var err error
	fieldsAside(q.having.members, 0, func(target any) {
		names, _ := target.([]any)
		if err == nil && (len(names) != 1 || !inGroup[names[0]] || taken[names[0]]) {
			err = form.Refuse("a group has no %s for a value: only a single name of GroupBy, or of a field that Select has as it is, is found there, no computed column", form.FieldStep(target))
		}
	})
	return err
}

// maxDepth ends a walk into a tree that is refused for its depth anyway.
const maxDepth = 256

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
		q.first.Note(key.field.check(), "OrderBy")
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
//
// Outside of a transaction the server does this only by a sorted index: OrderBy has one field, the
// table has a ready ddl.Sorted index of it, and the query has a Limit and neither Where nor
// CountTotal. The client refuses the rest before it sends it; that the index is missing only the
// server can say, as `validation`. In a query.Snapshot or query.Serializable transaction, a batch
// with Transactional too, After needs none of this, and reads the whole table for each page. So it
// does with AsOf, but without a Where. Distinct, GroupBy, aggregates and History go with it
// nowhere.
func (q Query) After(key ...any) Query {
	part := form.Value(key, form.Data)
	if len(key) == 0 {
		part.Err = form.Refuse("the key is empty: it has the values that the last row has for OrderBy")
	}
	q.first.Note(part.Err, "After")
	q.page.key, _ = part.Tree.([]any)
	for i, item := range q.page.key {
		switch item.(type) {
		case []any, value.Object:
			q.first.Note(form.Refuse("a key has plain values, no lists and no maps; a slice is spread, After(values...)"), "After", form.Item("item", i))
		}
	}
	q.page.keyed = true
	return q
}

// AfterID names the row that After goes on behind, so that others with the same key are
// neither lost nor given twice.
func (q Query) AfterID(id value.RecordID) Query {
	q.page.afterID = &id
	return q
}

// checkAfter refuses what the server never takes beside After. The rules are those of the crate
// shamir-engine-table, src/read/planning: check_keyset and check_temporal in read_shape.rs, and
// for AsOf read_as_of in read_temporal.rs.
func (q Query) checkAfter() error {
	isAggregate := func(column any) bool {
		kind, _ := tree.Get(column, "type")
		return kind == any("aggregate") || kind == any("aggregate_fn") || kind == any("count_all")
	}
	var moment any
	if q.temporal != nil {
		moment = q.temporal[0].Value
	}
	const behind = "it goes on behind a record, and "
	switch {
	case moment == any("history"):
		// First, because the others would ask for more that does not go with it.
		return form.Refuse("it goes on in the order of OrderBy, and History has an order of its own")
	case len(q.order) == 0:
		return form.Refuse("it goes on in an order, so the query needs OrderBy")
	case len(q.order) != len(q.page.key):
		return form.Refuse("the key has one value for each field of OrderBy, not %d for %d", len(q.page.key), len(q.order))
	case len(q.groups) > 0:
		return form.Refuse(behind + "GroupBy makes groups of them")
	case q.distinct:
		return form.Refuse(behind + "Distinct makes one row of several")
	case slices.ContainsFunc(q.columns, isAggregate):
		return form.Refuse(behind + "an aggregate makes one row of all")
	case moment != nil && q.where != nil:
		return form.Refuse("beside AsOf it takes no Where")
	}
	return nil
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
		return form.Part{Err: form.In(form.Refuse("it stands alone, without Limit, Offset and After"), "Page")}
	case p.keyed && p.offset != nil:
		return form.Part{Err: form.In(form.Refuse("it excludes Offset"), "After")}
	case p.afterID != nil && !p.keyed:
		return form.Part{Err: form.In(form.Refuse("it needs the key of the same row, see After"), "AfterID")}
	case p.numbered:
		if p.number == 0 || p.size == 0 {
			return form.Part{Err: form.In(form.Refuse("the first page is 1 and a page has at least one row, not page %d of %d rows", p.number, p.size), "Page")}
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
	return q.at("AsOf", o)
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

// MaxVersions gives only so many versions.
func MaxVersions(versions uint64) HistoryOption { return func(h *history) { h.limit = &versions } }

// NewestFirst turns the order of a history round; without it the oldest version is first.
func NewestFirst() HistoryOption { return func(h *history) { h.order = "desc" } }

// History gives the versions of the records instead of their present state, as far as the
// table keeps them. The server refuses such a read with an order, groups, aggregates,
// Distinct, After, Explain or a search of vectors.
func (q Query) History(options ...HistoryOption) Query {
	h := history{order: "asc"}
	form.Apply(&h, options)
	var o form.Object
	o.Set("kind", "history")
	o.Set("order", h.order)
	if h.from != nil {
		o.Put("from", h.from.part(), "Since")
	}
	if h.to != nil {
		o.Put("to", h.to.part(), "Until")
	}
	if h.limit != nil {
		o.Set("limit", *h.limit)
	}
	return q.at("History", o)
}

func (q Query) at(step string, o form.Object) Query {
	part := o.Part()
	q.first.Note(part.Err, step)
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

// forCursor refuses what a cursor has no use for.
func (q Query) forCursor() error {
	const whole = "a cursor gives all rows, page by page, and the server would ignore this"
	const moment = "a cursor reads the moment in which it was opened, and the server refuses this"
	refuse := func(call, why string) error { return form.In(form.Refuse("%s", why), call) }
	switch {
	case q.page.numbered:
		return refuse("Page", whole)
	case q.page.keyed:
		return refuse("After", whole)
	case q.page.afterID != nil:
		return refuse("AfterID", whole)
	case q.page.offset != nil:
		return refuse("Offset", whole)
	case q.page.limit != nil:
		return refuse("Limit", whole)
	case q.temporal != nil && q.temporal[0].Value == any("history"):
		return refuse("History", moment)
	case q.temporal != nil:
		return refuse("AsOf", moment)
	case q.withVersion:
		return refuse("WithVersion", moment)
	case q.explain:
		return refuse("Explain", moment)
	}
	return nil
}

// Operation is for the packages of this module.
func (q Query) Operation() form.Part {
	var o form.Object
	o.Fail(q.first.Err)
	o.Put("from", q.table.Part(), "From")
	if q.selects != 0 || q.distinct {
		columns := q.columns
		if q.selects != selectsColumns {
			columns = []any{value.Object{{Name: "type", Value: "all"}}}
		}
		o.Set("select", value.Object{{Name: "items", Value: columns}, {Name: "distinct", Value: q.distinct}})
	}
	if q.where != nil {
		o.Put("where", q.where.Condition())
	}
	switch {
	case len(q.groups) > 0:
		var group form.Object
		group.Set("fields", q.groups)
		if q.having != nil {
			group.Put("having", q.having.Condition())
			o.Fail(form.In(q.checkHaving(), "Having"))
		}
		o.Put("group_by", group.Part())
	case q.having != nil:
		o.Fail(form.In(form.Refuse("it is a condition on groups and needs GroupBy"), "Having"))
	}
	if len(q.order) > 0 {
		o.Set("order_by", value.Object{{Name: "items", Value: q.order}})
	}
	if pages := q.page.part(); pages.Tree != nil || pages.Err != nil {
		o.Put("pagination", pages)
	}
	if q.page.keyed {
		o.Fail(form.In(q.checkAfter(), "After"))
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

// Format shows the name, and none of the values.
func (c Column) Format(state fmt.State, _ rune) {
	form.Show(state, "query.Column", tree.Quote(c.alias))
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
	if call, isCall := form.Single(part.Tree, "$fn"); isCall {
		name, args := call, any([]any{})
		if members, hasArgs := call.(value.Object); hasArgs {
			name, args = members[0].Value, members[1].Value
		}
		return Column{item: value.Object{{Name: "type", Value: "function"}, {Name: "name", Value: name}, {Name: "args", Value: args}}}
	}
	expression, err := arithmetic(part.Tree, 0)
	return Column{item: value.Object{{Name: "type", Value: "expr"}, {Name: "expr", Value: expression}}, err: err}
}

// maxArithmetic is how deep arithmetic of a column is nested; the server takes no more.
const maxArithmetic = 64

// arithmetic gives an expression in the form that a column has for it.
func arithmetic(node any, depth int) (any, error) {
	if depth > maxArithmetic {
		return nil, form.Refuse("arithmetic is nested deeper than %d levels", maxArithmetic)
	}
	if path, isField := form.Single(node, "$ref"); isField {
		return value.Object{{Name: "op", Value: "field"}, {Name: "path", Value: path}}, nil
	}
	expression, isExpression := form.Single(node, "$expr")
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

func (f FieldPath) input() (field, expression any, err error) {
	return f.tree(), nil, f.field("the record id has no aggregate: CountAll counts the records")
}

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

// CountAll counts the rows, the COUNT(*) of SQL.
func CountAll() Aggregate {
	return Aggregate{head: value.Object{{Name: "type", Value: "count_all"}}, rows: true}
}

// Count counts the rows whose value is not null.
func Count(of Input) Aggregate { return aggregate("count", "Count", of) }

// Sum adds up the values. Without any it is 0.
func Sum(of Input) Aggregate { return aggregate("sum", "Sum", of) }

// Avg is the mean of the values, and null without any.
func Avg(of Input) Aggregate { return aggregate("avg", "Avg", of) }

// Min is the least value, and null without any.
func Min(of Input) Aggregate { return aggregate("min", "Min", of) }

// Max is the greatest value, and null without any.
func Max(of Input) Aggregate { return aggregate("max", "Max", of) }

// AggregateFn is an aggregate of the function library: `median`, `stddev`, or
// `percentile` with 0.9 as its argument.
func AggregateFn(name string, of Input, args ...any) Aggregate {
	var o form.Object
	o.Fail(form.Name(name, "an aggregate"))
	o.Set("type", "aggregate_fn")
	o.Set("name", name)
	step := form.Quote("AggregateFn", name)
	a := over(o, of, step)
	items, err := form.Values(args, "argument")
	if a.err == nil {
		a.err = form.In(err, step)
	}
	a.head = append(a.head, value.Member{Name: "args", Value: items})
	return a
}

func aggregate(function, call string, of Input) Aggregate {
	var o form.Object
	o.Set("type", "aggregate")
	o.Set("func", function)
	return over(o, of, call)
}

// over adds what an aggregate works on.
func over(o form.Object, of Input, step string) Aggregate {
	var expression any
	if form.IsNil(of) {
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

// Distinct takes equal values only once, for example to count how many different ones there are.
func (a Aggregate) Distinct() Aggregate {
	if a.rows && a.err == nil {
		a.err = form.In(form.Refuse("it counts rows and cannot leave out equal ones: use Count of a field"), "CountAll")
	}
	a.distinct = true
	return a
}

// As names the column. Without it the name is `count`, or `sum_total` for the sum of the
// field `total`.
func (a Aggregate) As(alias string) Column { return a.column().As(alias) }

// Format shows the function, and none of the values.
func (a Aggregate) Format(state fmt.State, _ rune) {
	about := ""
	for _, member := range a.head {
		// `sum` stands after `aggregate`.
		if text, isText := member.Value.(string); isText {
			about = text
		}
	}
	form.Show(state, "query.Aggregate", about)
}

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
