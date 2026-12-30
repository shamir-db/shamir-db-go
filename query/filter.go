package query

import (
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
// the field of the same record. In Having and OrderBy a single name is first looked up
// among the output columns of the query.
type FieldPath struct {
	names    []string
	identity bool
	err      error
}

// Field names a field of a record. The name is taken as it is: `address.city` is a field
// with a dot in its name, see Path for a field inside of another one.
func Field(name string) FieldPath { return Path(name) }

// Path names a field inside of others: Path("address", "city").
func Path(names ...string) FieldPath {
	f := FieldPath{names: slices.Clone(names)}
	if len(names) == 0 {
		f.err = form.Refuse("a path names at least one field")
	}
	for _, name := range names {
		if err := form.Name(name, "a field"); err != nil && f.err == nil {
			f.err = err
		}
	}
	return f
}

// Identity is the record id. It can be selected, returned by a write and used for the
// order; the server has no filter on it.
func Identity() FieldPath { return FieldPath{identity: true} }

func (f FieldPath) check() error {
	if f.err == nil && !f.identity && len(f.names) == 0 {
		return form.Refuse("the field is empty: a FieldPath is made by Field, Path or Identity")
	}
	return f.err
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
func (f FieldPath) step() string {
	if f.identity {
		return "record id"
	}
	if len(f.names) == 0 {
		return "field"
	}
	names := make([]string, len(f.names))
	for i, name := range f.names {
		names[i] = tree.Quote(name)
	}
	return "field " + strings.Join(names, ".")
}

// Expression is for the packages of this module.
func (f FieldPath) Expression() (form.Part, form.Kind) {
	return form.Part{Tree: value.Object{{Name: "$ref", Value: f.tree()}}, Err: f.check()}, form.Field
}

// Filter is a condition: on the fields of a record, on output columns, or on values
// alone. It does not change, so it may be used in many requests.
type Filter struct {
	// members begin with `op`.
	members value.Object
	err     error
}

func filterOf(part form.Part) Filter {
	members, _ := part.Tree.(value.Object)
	return Filter{members: members, err: part.Err}
}

// part gives the filter to what holds it.
func (f Filter) part() form.Part {
	if f.err == nil && f.members == nil {
		return form.Part{Err: form.Refuse("the filter is empty: a variable of the type Filter was never set")}
	}
	return form.Part{Tree: f.members, Err: f.err}
}

// given is a value of the caller for a member of a filter.
type given struct {
	member string
	value  any
}

// filter makes a filter on this field.
func (f FieldPath) filter(op string, values ...given) Filter {
	var o form.Object
	o.Fail(f.check())
	o.Set("op", op)
	o.Set("field", f.tree())
	for _, given := range values {
		part := form.Value(given.value, form.Operand)
		if given.member == "value" {
			// The only one: the operator says enough.
			o.Fail(part.Err)
			o.Set(given.member, part.Tree)
			continue
		}
		o.Put(given.member, part)
	}
	return f.placed(o, op)
}

// placed ends a filter: a mistake in it is that of the operator on this field.
func (f FieldPath) placed(o form.Object, op string) Filter {
	part := o.Part()
	part.Err = form.In(part.Err, f.step(), op)
	return filterOf(part)
}

func (f FieldPath) among(op string, values []any) Filter {
	var o form.Object
	o.Fail(f.check())
	o.Set("op", op)
	o.Set("field", f.tree())
	items, err := form.Values(values, "value")
	o.Fail(err)
	o.Set("values", items)
	return f.placed(o, op)
}

// Eq asks for a field that is equal to a value. Numbers are compared by value.
func (f FieldPath) Eq(other any) Filter { return f.filter("eq", given{"value", other}) }

// Ne asks for a field that is not equal to a value.
func (f FieldPath) Ne(other any) Filter { return f.filter("ne", given{"value", other}) }

// Gt asks for a field greater than a value.
func (f FieldPath) Gt(other any) Filter { return f.filter("gt", given{"value", other}) }

// Gte asks for a field that is a value or greater.
func (f FieldPath) Gte(other any) Filter { return f.filter("gte", given{"value", other}) }

// Lt asks for a field less than a value.
func (f FieldPath) Lt(other any) Filter { return f.filter("lt", given{"value", other}) }

// Lte asks for a field that is a value or less.
func (f FieldPath) Lte(other any) Filter { return f.filter("lte", given{"value", other}) }

// FieldEq is Eq under the name that the wire has for its short form, `field`.
func (f FieldPath) FieldEq(other any) Filter { return f.filter("field", given{"value", other}) }

// Between asks for a field from one value to another, both included.
func (f FieldPath) Between(from, to any) Filter {
	return f.filter("between", given{"from", from}, given{"to", to})
}

// In asks for a field that is one of the values. Values that are a Go slice already are
// given as `In(query.List(ids)...)`.
func (f FieldPath) In(values ...any) Filter { return f.among("in", values) }

// NotIn asks for a field that is none of the values.
func (f FieldPath) NotIn(values ...any) Filter { return f.among("not_in", values) }

// Contains asks for a list that holds the value.
func (f FieldPath) Contains(item any) Filter { return f.filter("contains", given{"value", item}) }

// ContainsAny asks for a list that holds one of the values.
func (f FieldPath) ContainsAny(items ...any) Filter { return f.among("contains_any", items) }

// ContainsAll asks for a list that holds all of the values.
func (f FieldPath) ContainsAll(items ...any) Filter { return f.among("contains_all", items) }

// Like asks for a text of this pattern: `%` is any text, `_` one character.
func (f FieldPath) Like(pattern string) Filter { return f.filter("like", given{"pattern", pattern}) }

// ILike is Like without a difference between capital and small letters.
func (f FieldPath) ILike(pattern string) Filter {
	return f.filter("i_like", given{"pattern", pattern})
}

// Regex asks for a text that a regular expression matches.
func (f FieldPath) Regex(pattern string) Filter {
	return f.filter("regex", given{"pattern", pattern})
}

// IsNull asks for a field that is null or missing.
func (f FieldPath) IsNull() Filter { return f.filter("is_null") }

// IsNotNull asks for a field that is there and not null.
func (f FieldPath) IsNotNull() Filter { return f.filter("is_not_null") }

// Exists asks for a field that is there, null included.
func (f FieldPath) Exists() Filter { return f.filter("exists") }

// NotExists asks for a field that is not there.
func (f FieldPath) NotExists() Filter { return f.filter("not_exists") }

// apply changes settings by the options of a call; nil is none.
func apply[Settings any, Option ~func(*Settings)](settings *Settings, options []Option) {
	for _, option := range options {
		if option != nil {
			option(settings)
		}
	}
}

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
	search := textSearch{mode: "and"}
	apply(&search, options)
	values := []given{{"query", words}, {"mode", search.mode}}
	if search.limit != nil {
		values = append(values, given{"limit", *search.limit})
	}
	return f.filter("fts", values...)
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
	apply(&search, options)
	var o form.Object
	o.Fail(f.check())
	o.Set("op", op)
	o.Set("field", f.tree())
	if len(vector) == 0 {
		o.Fail(form.Refuse("the vector is empty"))
	}
	numbers := make([]any, len(vector))
	for i, number := range vector {
		node, err := form.Number(number)
		o.Fail(form.In(err, "query"))
		numbers[i] = node
	}
	o.Set("query", numbers)
	if k == 0 {
		o.Fail(form.Refuse("k is 0, which finds nothing"))
	}
	o.Set("k", uint64(k))
	if width := search.efSearch; width != nil {
		if *width > maxEfSearch {
			o.Fail(form.Refuse("EfSearch is %d, and the server takes at most %d", *width, maxEfSearch))
		}
		o.Set("ef_search", uint64(*width))
	}
	if times := search.oversample; times != nil {
		node, err := form.Number(*times)
		o.Fail(form.In(err, "oversample"))
		o.Set("oversample", node)
	}
	return f.placed(o, op)
}

// ComputedField is a function of a field, to be compared.
type ComputedField struct {
	field    FieldPath
	function string
	args     []any
	err      error
}

// Computed compares a function of the field instead of the field itself: `lower`,
// `upper`, `trim`, `length`, or the name of a registered scalar function. An index on the
// same function answers it, without one the table is scanned. The server takes no
// further arguments yet, although the request has a place for them.
func (f FieldPath) Computed(function string, args ...any) ComputedField {
	c := ComputedField{field: f, function: function, err: form.Name(function, "a function")}
	items, err := form.Values(args, "argument")
	if c.err == nil {
		c.err = err
	}
	c.args = items
	return c
}

func (c ComputedField) compare(cmp string, other any) Filter {
	const op = "computed"
	var o form.Object
	o.Fail(c.field.check())
	o.Fail(c.err)
	o.Set("op", op)
	o.Set("expr_op", c.function)
	o.Set("field", c.field.tree())
	o.Set("cmp", cmp)
	part := form.Value(other, form.Operand)
	o.Fail(part.Err)
	o.Set("value", part.Tree)
	if len(c.args) > 0 {
		o.Set("expr_args", c.args)
	}
	return c.field.placed(o, op)
}

// Eq asks for a result that is equal to a value.
func (c ComputedField) Eq(other any) Filter { return c.compare("eq", other) }

// Ne asks for a result that is not equal to a value.
func (c ComputedField) Ne(other any) Filter { return c.compare("ne", other) }

// Gt asks for a result greater than a value.
func (c ComputedField) Gt(other any) Filter { return c.compare("gt", other) }

// Gte asks for a result that is a value or greater.
func (c ComputedField) Gte(other any) Filter { return c.compare("gte", other) }

// Lt asks for a result less than a value.
func (c ComputedField) Lt(other any) Filter { return c.compare("lt", other) }

// Lte asks for a result that is a value or less.
func (c ComputedField) Lte(other any) Filter { return c.compare("lte", other) }

// And holds when all of the filters hold.
func And(filters ...Filter) Filter { return combined("and", filters) }

// Or holds when one of the filters holds.
func Or(filters ...Filter) Filter { return combined("or", filters) }

// Not holds when the filter does not.
func Not(filter Filter) Filter {
	var o form.Object
	o.Set("op", "not")
	part := filter.part()
	o.Fail(form.In(part.Err, "not"))
	o.Set("filter", part.Tree)
	return filterOf(o.Part())
}

func combined(op string, filters []Filter) Filter {
	var o form.Object
	o.Set("op", op)
	if len(filters) == 0 {
		o.Fail(form.In(form.Refuse("there are no filters to combine"), op))
	}
	items := make([]any, len(filters))
	for i, filter := range filters {
		part := filter.part()
		o.Fail(form.In(part.Err, op))
		items[i] = part.Tree
	}
	o.Set("filters", items)
	return filterOf(o.Part())
}

// joined adds a filter to those that a query has. One that combines the same way already
// takes it in, so a chain of calls makes one flat list.
func joined(op string, before *Filter, filter Filter) *Filter {
	switch {
	case before != nil && before.part().Err != nil:
		return before
	case before == nil, filter.part().Err != nil:
		// Whoever holds a filter asks for its part, and gets the mistake there.
		return &filter
	}
	list, isList := before.listOf(op)
	if !isList {
		both := combined(op, []Filter{*before, filter})
		return &both
	}
	return &Filter{members: value.Object{
		{Name: "op", Value: op},
		{Name: "filters", Value: append(slices.Clip(list), any(filter.members))},
	}}
}

// listOf gives the filters that op combines, if this is such a filter.
func (f Filter) listOf(op string) (list []any, ok bool) {
	if f.err != nil || len(f.members) != 2 || f.members[0].Value != any(op) {
		return nil, false
	}
	list, ok = f.members[1].Value.([]any)
	return list, ok
}
