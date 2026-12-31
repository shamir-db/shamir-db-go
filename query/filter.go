package query

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// FieldPath leads to a field of a record: a name, or the names of nested maps from the
// outside in. It also stands for the record id, see Identity.
//
// Where a value is given, in a filter or as an argument of a function, a FieldPath is
// the field of the same record. In OrderBy, and on the left side of Having, a single name
// is first looked up among the output columns of the query; see Having for its values.
type FieldPath struct {
	names    []string
	identity bool
	err      error
}

// Field names a field of a record. The name is taken as it is: `address.city` is a field
// with a dot in its name, see Path for a field inside of another one.
func Field(name string) FieldPath { return Path(name) }

// Path names a field inside of others: Path("address", "city"). The record id, which
// replies carry as `_id`, is no field: it is Identity.
func Path(names ...string) FieldPath {
	f := FieldPath{names: slices.Clone(names)}
	if len(names) == 0 {
		f.err = form.Refuse("a path names at least one field")
	}
	for i, name := range names {
		err := form.Name(name, "a field")
		if i == 0 && name == form.IdentityName {
			err = form.Refuse("no field has this name: the record id is Identity()")
		}
		if f.err == nil {
			f.err = err
		}
	}
	return f
}

// Identity is the record id, which replies carry as `_id`. It can be selected, returned
// by an Insert, used for the order and taken from a Result. The server has no filter on it,
// no value of it for a function, and does not return it from an Update or a Delete.
func Identity() FieldPath { return FieldPath{identity: true} }

func (f FieldPath) check() error {
	if f.err == nil && !f.identity && len(f.names) == 0 {
		return form.Refuse("the field is empty: a FieldPath is made by Field, Path or Identity")
	}
	return f.err
}

// field is the check of a place that takes no record id; why says so.
func (f FieldPath) field(why string) error {
	if f.identity {
		return form.Refuse("%s", why)
	}
	return f.check()
}

// tree is the field as an array of its names.
func (f FieldPath) tree() any {
	if f.identity {
		return value.Object{{Name: "identity", Value: true}}
	}
	names := make([]any, len(f.names))
	for i, name := range f.names {
		names[i] = name
	}
	return names
}

// single is a field that is no path, by its name alone.
func (f FieldPath) single() (any, error) {
	switch {
	case f.check() != nil:
		return nil, f.check()
	case f.identity:
		return f.tree(), nil
	case len(f.names) > 1:
		return nil, form.Refuse("only a field of the record itself can stand here, not one inside of it")
	}
	return f.names[0], nil
}

// step names the field in a mistake.
func (f FieldPath) step() string { return form.FieldStep(f.tree()) }

// Expression is for the packages of this module: the field as a value.
func (f FieldPath) Expression() (form.Part, form.Kind) {
	err := f.field("the record id is no value: the server gives it only to Select, OrderBy and the Returning of an Insert, and a Result has it")
	return form.Part{Tree: value.Object{{Name: "$ref", Value: f.tree()}}, Err: err}, form.Field
}

// Target is for the packages of this module: the field as an address, an array of names
// or the record id.
func (f FieldPath) Target() form.Part { return form.Part{Tree: f.tree(), Err: f.check()} }

// Filter is a condition: on the fields of a record, on output columns, or on values
// alone. It does not change, so it may be used in many requests.
type Filter struct {
	// members begin with `op`.
	members value.Object
	err     error
}

func filterOf(part form.Part) Filter {
	part = form.Bounded(part)
	members, _ := part.Tree.(value.Object)
	return Filter{members: members, err: part.Err}
}

// Condition is for the packages of this module.
func (f Filter) Condition() form.Part {
	if f.err == nil && f.members == nil {
		return form.Part{Err: form.Refuse("the filter is empty: a variable of the type Filter was never set")}
	}
	return form.Part{Tree: f.members, Err: f.err}
}

// Format shows which condition it is, and none of its values.
func (f Filter) Format(state fmt.State, _ rune) {
	form.Show(state, "query.Filter", f.name())
}

// name is the operator of the filter.
func (f Filter) name() string {
	if len(f.members) == 0 {
		return ""
	}
	name, _ := f.members[0].Value.(string)
	return name
}

// filtered is the check of a filter. The name `_id` gets the last word at once, because
// Identity is no way out here.
func (f FieldPath) filtered() error {
	const why = "the server has no filter on the record id: GetRecordRequest reads a record by it, and to change or delete one ask for a field of its own"
	if len(f.names) > 0 && f.names[0] == form.IdentityName {
		return form.Refuse(why)
	}
	return f.field(why)
}

// begin starts a filter on this field.
func (f FieldPath) begin(op string) form.Object {
	var o form.Object
	o.Fail(f.filtered())
	o.Set("op", op)
	o.Set("field", f.tree())
	return o
}

// end finishes a filter: a mistake in it is that of the call on this field.
func (f FieldPath) end(op string, o form.Object) Filter {
	part := o.Part()
	part.Err = form.In(part.Err, f.step(), form.CallOf(op))
	return filterOf(part)
}

// bare is a filter that needs no value.
func (f FieldPath) bare(op string) Filter { return f.end(op, f.begin(op)) }

func (f FieldPath) matches(op, pattern string) Filter {
	o := f.begin(op)
	o.Put("pattern", form.Part{Tree: pattern, Err: form.Text(pattern)})
	return f.end(op, o)
}

func (f FieldPath) compare(op string, other any) Filter {
	o := f.begin(op)
	o.Put("value", compared(op, other))
	return f.end(op, o)
}

// compared is a value to compare with. The operators for an order refuse those that the
// server would order as texts.
func compared(op string, other any) form.Part {
	part := form.Value(other, form.Operand)
	if part.Err == nil {
		part.Err = form.Comparable(part.Tree, slices.Contains(orders, op))
	}
	return part
}

// orders are the operators that ask for more than equal or not.
var orders = []string{"gt", "gte", "lt", "lte", "between"}

// among asks for one of several values.
func (f FieldPath) among(op string, values []any) Filter {
	o := f.begin(op)
	items, err := form.Values(values, "value")
	o.Fail(err)
	for i, item := range items {
		if _, isList := item.([]any); isList {
			call := form.CallOf(op)
			o.Fail(form.In(form.Refuse("a list is equal to nothing: give its items, %s(values...), or %s(query.List(values)...) for a slice of another type", call, call), form.Item("value", i)))
		}
	}
	o.Set("values", items)
	return f.end(op, o)
}

// Eq asks for a field that is equal to a value. An integer and a float are equal when
// their numbers are. A value.Decimal is equal only to the same text, "10" neither to
// "10.0" nor to the number 10; an integer outside of int64 is equal to the same integer.
// A list is refused, because the server finds it equal to nothing. Eq(nil) finds a null
// that was written, but no missing field: IsNull finds both.
func (f FieldPath) Eq(other any) Filter { return f.compare("eq", other) }

// Ne asks for a field that is not equal to a value, in the sense of Eq. It holds for a
// record without the field too, also as Ne(nil): see IsNotNull.
func (f FieldPath) Ne(other any) Filter { return f.compare("ne", other) }

// Gt asks for a field greater than a value. Numbers are ordered by value and texts as
// texts; a value.Decimal or an integer outside of int64, which the server would order as
// a text, is refused here and in Gte, Lt, Lte and Between.
func (f FieldPath) Gt(other any) Filter { return f.compare("gt", other) }

// Gte asks for a field that is a value or greater, see Gt.
func (f FieldPath) Gte(other any) Filter { return f.compare("gte", other) }

// Lt asks for a field less than a value, see Gt.
func (f FieldPath) Lt(other any) Filter { return f.compare("lt", other) }

// Lte asks for a field that is a value or less, see Gt.
func (f FieldPath) Lte(other any) Filter { return f.compare("lte", other) }

// Between asks for a field from one value to another, both included, see Gt.
func (f FieldPath) Between(from, to any) Filter {
	const op = "between"
	o := f.begin(op)
	o.Put("from", compared(op, from), "from")
	o.Put("to", compared(op, to), "to")
	return f.end(op, o)
}

// In asks for a field that is one of the values, in the sense of Eq; without values it
// finds nothing. A slice is spread: In(ids...) for a []any, In(query.List(ids)...) for any
// other one. Of a Result it takes a Column, not the whole.
//
// A list inside of the values is equal to nothing. One that is given here is refused, but
// what a Param or a function stands for is not known before the server runs it: In(Param("ids"))
// with a list in `ids` finds nothing.
func (f FieldPath) In(values ...any) Filter { return f.among("in", values) }

// NotIn asks for a field that is none of the values, or missing; without values it finds
// every record. A slice is spread as in In. Beware of a Param with a list: it is equal to
// nothing, so NotIn(Param("ids")) finds every record, in a Delete too.
func (f FieldPath) NotIn(values ...any) Filter { return f.among("not_in", values) }

// Contains asks for a list that holds the value, or for a text that has it as a part.
func (f FieldPath) Contains(item any) Filter { return f.compare("contains", item) }

// ContainsAny asks for a list that holds one of the values. A slice is spread as in In.
func (f FieldPath) ContainsAny(items ...any) Filter { return f.among("contains_any", items) }

// ContainsAll asks for a list that holds all of the values. A slice is spread as in In.
func (f FieldPath) ContainsAll(items ...any) Filter { return f.among("contains_all", items) }

// Like asks for a text of this pattern: `%` is any text, `_` one character.
func (f FieldPath) Like(pattern string) Filter { return f.matches("like", pattern) }

// ILike is Like without a difference between capital and small letters.
func (f FieldPath) ILike(pattern string) Filter { return f.matches("i_like", pattern) }

// Regex asks for a text that a regular expression matches.
func (f FieldPath) Regex(pattern string) Filter { return f.matches("regex", pattern) }

// IsNull asks for a field that is null or missing.
func (f FieldPath) IsNull() Filter { return f.bare("is_null") }

// IsNotNull asks for a field that is there and not null.
func (f FieldPath) IsNotNull() Filter { return f.bare("is_not_null") }

// Exists asks for a field that is there, null included.
func (f FieldPath) Exists() Filter { return f.bare("exists") }

// NotExists asks for a field that is not there.
func (f FieldPath) NotExists() Filter { return f.bare("not_exists") }

// TextOption changes a full-text search.
type TextOption func(*textSearch)

type textSearch struct {
	mode  string
	limit *uint32
}

// MatchAny takes a record that has any of the words; without it a record has all of them.
func MatchAny() TextOption { return func(search *textSearch) { search.mode = "or" } }

// TextLimit keeps only so many of the best matches.
func TextLimit(records uint32) TextOption {
	return func(search *textSearch) { search.limit = &records }
}

// FTS searches the words of a text. An index of the kind `fts` ranks what it finds.
func (f FieldPath) FTS(words string, options ...TextOption) Filter {
	const op = "fts"
	search := textSearch{mode: "and"}
	form.Apply(&search, options)
	o := f.begin(op)
	o.Put("query", form.Part{Tree: words, Err: form.Text(words)})
	o.Set("mode", search.mode)
	if search.limit != nil {
		o.Set("limit", uint64(*search.limit))
	}
	return f.end(op, o)
}

// VectorOption tunes a search of similar vectors.
type VectorOption func(*vectorSearch)

type vectorSearch struct {
	efSearch   *uint32
	oversample *float32
}

// maxEfSearch is what the server cuts a greater width to (MAX_EF_SEARCH).
const maxEfSearch = 10_000

// EfSearch is how widely the index is explored: more finds better, and takes longer.
func EfSearch(width uint32) VectorOption {
	return func(search *vectorSearch) { search.efSearch = &width }
}

// Oversample is how many times more candidates are taken than asked for, because the
// other conditions will drop some; the server takes 2 when it is not given.
func Oversample(times float32) VectorOption {
	return func(search *vectorSearch) { search.oversample = &times }
}

// VectorSimilarity asks for the k records whose vectors are nearest to the given one. It
// needs a vector index and stands alone or directly in the outermost And of a read.
func (f FieldPath) VectorSimilarity(vector []float32, k uint32, options ...VectorOption) Filter {
	const op = "vector_similarity"
	var search vectorSearch
	form.Apply(&search, options)
	o := f.begin(op)
	if len(vector) == 0 {
		o.Fail(form.Refuse("the vector is empty"))
	}
	numbers := make([]any, len(vector))
	for i, number := range vector {
		node, err := form.Number(number)
		o.Fail(form.In(err, form.Item("number", i)))
		numbers[i] = node
	}
	o.Set("query", numbers)
	if k == 0 {
		o.Fail(form.Refuse("k is 0, which finds nothing"))
	}
	o.Set("k", uint64(k))
	if width := search.efSearch; width != nil {
		if *width > maxEfSearch {
			o.Fail(form.In(form.Refuse("the server takes at most %d, not %d", maxEfSearch, *width), "EfSearch"))
		}
		o.Set("ef_search", uint64(*width))
	}
	if times := search.oversample; times != nil {
		node, err := form.Number(*times)
		o.Fail(form.In(err, "Oversample"))
		o.Set("oversample", node)
	}
	return f.end(op, o)
}

// ComputedField is a function of a field, to be compared.
type ComputedField struct {
	field    FieldPath
	function string
	args     []any
	err      error
}

// fieldFunctions are the functions that Computed takes. With any other the filter would hold
// for no record.
var fieldFunctions = []string{"lower", "upper", "trim", "length"}

// Computed compares a function of the field instead of the field itself: `lower`,
// `upper`, `trim` or `length`. An index on the same function answers it, without one the
// table is scanned. Any other function is compared by Fn:
// Fn("strings/reverse", Field("name")).Eq("ada"). The server takes no further arguments
// yet, although the request has a place for them.
func (f FieldPath) Computed(function string, args ...any) ComputedField {
	c := ComputedField{field: f, function: function}
	if !slices.Contains(fieldFunctions, function) {
		c.err = form.Refuse("%s is not one of %s: another function is compared by Fn", tree.Quote(function), strings.Join(fieldFunctions, ", "))
	}
	items, err := form.Values(args, "argument")
	if c.err == nil {
		c.err = err
	}
	c.args = items
	return c
}

// Format shows the function, and none of its values.
func (c ComputedField) Format(state fmt.State, _ rune) {
	form.Show(state, "query.ComputedField", tree.Quote(c.function))
}

func (c ComputedField) compare(cmp string, other any) Filter {
	const op = "computed"
	var o form.Object
	o.Fail(c.field.filtered())
	o.Fail(c.err)
	o.Set("op", op)
	o.Set("expr_op", c.function)
	o.Set("field", c.field.tree())
	o.Set("cmp", cmp)
	o.Put("value", compared(cmp, other))
	if len(c.args) > 0 {
		o.Set("expr_args", c.args)
	}
	return c.field.end(op, o)
}

// Eq asks for a result that is equal to a value, see FieldPath.Eq.
func (c ComputedField) Eq(other any) Filter { return c.compare("eq", other) }

// Ne asks for a result that is not equal to a value, see FieldPath.Ne.
func (c ComputedField) Ne(other any) Filter { return c.compare("ne", other) }

// Gt asks for a result greater than a value, see FieldPath.Gt.
func (c ComputedField) Gt(other any) Filter { return c.compare("gt", other) }

// Gte asks for a result that is a value or greater.
func (c ComputedField) Gte(other any) Filter { return c.compare("gte", other) }

// Lt asks for a result less than a value.
func (c ComputedField) Lt(other any) Filter { return c.compare("lt", other) }

// Lte asks for a result that is a value or less.
func (c ComputedField) Lte(other any) Filter { return c.compare("lte", other) }

// And holds when all of the filters hold.
func And(filters ...Filter) Filter { return combined("and", "And", filters) }

// Or holds when one of the filters holds.
func Or(filters ...Filter) Filter { return combined("or", "Or", filters) }

// Not holds when the filter does not.
func Not(filter Filter) Filter {
	var o form.Object
	o.Set("op", "not")
	o.Put("filter", filter.Condition())
	return filterOf(o.Part())
}

func combined(op, call string, filters []Filter) Filter {
	var o form.Object
	o.Set("op", op)
	if len(filters) == 0 {
		o.Fail(form.In(form.Refuse("there are no filters to combine"), call))
	}
	items := make([]any, len(filters))
	for i, filter := range filters {
		part := filter.Condition()
		o.Fail(part.Err)
		items[i] = part.Tree
	}
	o.Set("filters", items)
	return filterOf(o.Part())
}

// joined adds a filter to those that a query has. One that combines the same way already
// takes it in, so a chain of calls makes one flat list.
func joined(op string, before *Filter, filter Filter) *Filter {
	switch {
	case before != nil && before.Condition().Err != nil:
		return before
	case before == nil, filter.Condition().Err != nil:
		// Whoever holds a filter asks for its condition, and gets the mistake there.
		return &filter
	}
	list, isList := before.listOf(op)
	if !isList {
		both := combined(op, "", []Filter{*before, filter})
		return &both
	}
	return &Filter{members: value.Object{
		{Name: "op", Value: op},
		{Name: "filters", Value: append(slices.Clip(list), any(filter.members))},
	}}
}

// joinedAll adds conditions to those of a builder and notes a mistake in them.
func joinedAll(first *form.First, before *Filter, filters []Filter, call string) *Filter {
	for _, filter := range filters {
		before = joined("and", before, filter)
		first.Note(before.Condition().Err, call)
	}
	return before
}

// listOf gives the filters that op combines, if this is such a filter.
func (f Filter) listOf(op string) (list []any, ok bool) {
	if f.err != nil || len(f.members) != 2 || f.members[0].Value != any(op) {
		return nil, false
	}
	list, ok = f.members[1].Value.([]any)
	return list, ok
}

// fieldsAside finds the fields that the values of a filter read; what its operators ask
// about is not among them.
func fieldsAside(filter any, depth int, found func(target any)) {
	if depth > maxDepth {
		return
	}
	members, _ := filter.(value.Object)
	for _, member := range members {
		switch member.Name {
		case "op", "field":
		case "filter":
			fieldsAside(member.Value, depth+1, found)
		case "filters":
			list, _ := member.Value.([]any)
			for _, inner := range list {
				fieldsAside(inner, depth+1, found)
			}
		default:
			form.Fields(member.Value, found)
		}
	}
}
