package query

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Expr is a value that the server works out: a function, arithmetic, a choice, a part of
// another result. Only the functions of this package make one, so data that came from
// outside is never taken for an expression. It does not change.
type Expr struct {
	part form.Part
	kind form.Kind
}

// Expression is for the packages of this module.
func (e Expr) Expression() (form.Part, form.Kind) { return e.part, e.kind }

func computed(part form.Part) Expr { return Expr{part: part, kind: form.Computed} }

// Format shows which expression it is, and none of its values.
func (e Expr) Format(state fmt.State, _ rune) {
	about := ""
	if members, _ := e.part.Tree.(value.Object); len(members) > 0 && e.kind == form.Computed {
		about = members[0].Name
	}
	form.Show(state, "query.Expr", about)
}

// Literal is a constant as an expression: for a column that is the same in every row, or
// to compare a constant with something. Elsewhere the value itself is enough.
func Literal(constant any) Expr {
	part := form.Value(constant, form.Data)
	part.Err = form.In(part.Err, "Literal")
	return Expr{part: part, kind: form.Constant}
}

// Fn calls a scalar function of the server by its folder and its name: Fn("datetime/now"),
// or Fn("strings/concat", query.Field("name"), "!"). The server has a fixed set of them. A
// function that was stored is called by Call and not here, also when it is in a folder.
//
// A time of the folder datetime is a number of milliseconds since 1970.
func Fn(name string, args ...any) Expr {
	var o form.Object
	o.Fail(form.Function(name, "datetime/now", "is called by Call"))
	items, err := form.Values(args, "argument")
	o.Fail(err)
	if len(args) == 0 {
		o.Set("$fn", name)
	} else {
		o.Set("$fn", value.Object{{Name: "name", Value: name}, {Name: "args", Value: items}})
	}
	part := o.Part()
	part.Err = form.In(part.Err, form.Quote("Fn", name))
	return computed(part)
}

// ExprOp is an operator for Apply.
type ExprOp string

// The operators. Those for numbers, logic and comparisons take two arguments, OpConcat
// any number of texts; OpNeg, OpLower, OpUpper, OpTrim, OpLength and OpNot take one.
const (
	OpAdd    ExprOp = "add"
	OpSub    ExprOp = "sub"
	OpMul    ExprOp = "mul"
	OpDiv    ExprOp = "div"
	OpMod    ExprOp = "mod"
	OpNeg    ExprOp = "neg"
	OpConcat ExprOp = "concat"
	OpLower  ExprOp = "lower"
	OpUpper  ExprOp = "upper"
	OpTrim   ExprOp = "trim"
	OpLength ExprOp = "length"
	OpAnd    ExprOp = "and"
	OpOr     ExprOp = "or"
	OpNot    ExprOp = "not"
	OpEq     ExprOp = "eq"
	OpNe     ExprOp = "ne"
	OpGt     ExprOp = "gt"
	OpGte    ExprOp = "gte"
	OpLt     ExprOp = "lt"
	OpLte    ExprOp = "lte"
)

// check refuses an argument that would give no value.
func (op ExprOp) check(argument any) error {
	if _, isList := argument.([]any); isList {
		return form.Refuse("no operator takes a list")
	}
	switch op {
	case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpNeg:
		return form.Numeric(argument)
	}
	return form.Comparable(argument, slices.Contains(orders, string(op)))
}

// arguments is how many arguments an operator takes, or 0 for any number. One that is not
// known here is refused later.
func (op ExprOp) arguments() int {
	switch op {
	case OpNeg, OpLower, OpUpper, OpTrim, OpLength, OpNot:
		return 1
	case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpAnd, OpOr, OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		return 2
	}
	return 0
}

// Apply works out an operator: Apply(OpMul, Field("price"), Field("count")). Arguments of
// a wrong type give no value at all, and such a value is equal to nothing.
func Apply(op ExprOp, args ...any) Expr {
	var o form.Object
	step := form.Quote("Apply", string(op))
	items, err := form.Values(args, "argument")
	o.Fail(form.In(err, step))
	switch takes := op.arguments(); {
	case takes == 1 && len(args) != 1:
		o.Fail(form.In(form.Refuse("the operator takes one argument, not %d", len(args)), step))
	case takes == 2 && len(args) != 2:
		o.Fail(form.In(form.Refuse("the operator takes two arguments, not %d", len(args)), step))
	}
	for i, item := range items {
		o.Fail(form.In(op.check(item), step, form.Item("argument", i)))
	}
	o.Set("$expr", value.Object{{Name: "op", Value: string(op)}, {Name: "args", Value: items}})
	return computed(o.Part())
}

// Cond is one value when the filter holds and another one when it does not. In a record
// that is written the filter compares values, as Expr.Gte does, not fields.
func Cond(condition Filter, then, otherwise any) Expr {
	var branches form.Object
	branches.Put("if", condition.Condition(), "condition")
	branches.Put("then", form.Value(then, form.Operand), "then")
	branches.Put("else", form.Value(otherwise, form.Operand), "otherwise")
	part := branches.Part()
	if part.Err != nil {
		return computed(form.Part{Err: form.In(part.Err, "Cond")})
	}
	return computed(form.Part{Tree: value.Object{{Name: "$cond", Value: part.Tree}}})
}

// Choice is one case of Choose.
type Choice struct {
	If   Filter
	Then any
}

// Format shows which condition it is, and not the value.
func (c Choice) Format(state fmt.State, _ rune) { form.Show(state, "query.Choice", c.If.name()) }

// Choose is the value of the first choice whose filter holds, or the last value when
// none does.
func Choose(choices []Choice, otherwise any) Expr {
	const step = "Choose"
	for i, choice := range choices {
		// Each one alone, so that a mistake is placed without the nesting.
		err := choice.If.Condition().Err
		if err == nil {
			err = form.Value(choice.Then, form.Operand).Err
		}
		if err != nil {
			return computed(form.Part{Err: form.In(err, step, form.Item("choice", i))})
		}
	}
	chosen := computed(form.Value(otherwise, form.Operand))
	if err := chosen.part.Err; err != nil {
		return computed(form.Part{Err: form.In(err, step, "otherwise")})
	}
	for _, choice := range slices.Backward(choices) {
		chosen = Cond(choice.If, choice.Then, chosen)
	}
	return chosen
}

// Param is a value that the batch around has bound: by SubBatchOp.Bind, or the element
// of a ForEach.
func Param(name string) Expr {
	var o form.Object
	o.Fail(form.In(form.Name(name, "a parameter"), "Param"))
	o.Set("$param", name)
	return computed(o.Part())
}

// EventField is a part of the event that a subscription delivers.
type EventField string

// The parts of an event.
const (
	// EventTable is the table that has changed.
	EventTable EventField = "table"
	// EventOp is `put` or `delete`.
	EventOp EventField = "op"
	// EventKey is the key of the record in hexadecimal digits, not the text of its id.
	EventKey EventField = "key"
	// EventCommitVersion is the version of the change.
	EventCommitVersion EventField = "commit_version"
)

// Event is a part of the event behind a delivery. It stands only in the batch or the call
// that a subscription delivers with.
func Event(field EventField) Expr {
	return computed(form.Part{Tree: value.Object{{Name: "$event", Value: string(field)}}})
}

// List makes a list of a Go slice of any type: for In(query.List(ids)...), or as a value.
func List[T any](items []T) value.List {
	list := make(value.List, len(items))
	for i, item := range items {
		list[i] = item
	}
	return list
}

// As gives the expression a name among the columns of a query.
func (e Expr) As(alias string) Column { return e.column().As(alias) }

func (e Expr) compare(cmp string, other any) Filter {
	var o form.Object
	o.Set("op", "value_compare")
	o.Put("left", compared(cmp, e), "left")
	o.Set("cmp", cmp)
	o.Put("right", compared(cmp, other), "right")
	part := o.Part()
	part.Err = form.In(part.Err, form.CallOf(cmp))
	return filterOf(part)
}

// Eq compares two values, neither of which has to be a field: the kind of condition that
// When needs. The same holds for Ne, Gt, Gte, Lt and Lte. What is equal and what has an
// order is said at FieldPath.Eq and FieldPath.Gt.
func (e Expr) Eq(other any) Filter { return e.compare("eq", other) }

// Ne holds when the values are not equal.
func (e Expr) Ne(other any) Filter { return e.compare("ne", other) }

// Gt holds when the expression is greater than the value.
func (e Expr) Gt(other any) Filter { return e.compare("gt", other) }

// Gte holds when the expression is the value or greater.
func (e Expr) Gte(other any) Filter { return e.compare("gte", other) }

// Lt holds when the expression is less than the value.
func (e Expr) Lt(other any) Filter { return e.compare("lt", other) }

// Lte holds when the expression is the value or less.
func (e Expr) Lte(other any) Filter { return e.compare("lte", other) }

// ResultRef is the result of another operation of the same batch. Where a value is given
// it stands for the whole result, as ForEach, Bind, Call and Fn take it. A comparison takes
// a part of it, a Column, the Count or a Field of a row, because rows are equal to no value.
type ResultRef struct {
	alias string
}

// Result refers to the operation with this alias. That there is one is checked when the
// request is made, so it may be added later. The operation that refers runs after it.
func Result(alias string) ResultRef { return ResultRef{alias: alias} }

// Expression is for the packages of this module.
func (r ResultRef) Expression() (form.Part, form.Kind) { return r.at("").Expression() }

func (r ResultRef) refuse(err error) Expr {
	return computed(form.Part{Err: form.In(err, form.Quote("Result", r.alias))})
}

// Path follows a path in its text form: `[]` is every row, `[3]` one, `.name` a column or
// a field, `_id` the record id, `count` the number of rows. In the result of a nested
// batch it begins with an alias of it, in that of a loop with the turn: `[0].alias[2].name`.
func (r ResultRef) Path(path string) Expr {
	if path == "" {
		return r.refuse(form.Refuse("the path is empty"))
	}
	if err := form.Text(path); err != nil {
		return r.refuse(err)
	}
	return r.at(path)
}

// at makes the reference; without a path it is the whole result.
func (r ResultRef) at(path string) Expr {
	if err := form.Name(form.AliasOf(r.alias), "the operation"); err != nil {
		return r.refuse(err)
	}
	var o form.Object
	o.Set("$query", r.alias)
	if path != "" {
		o.Set("path", path)
	}
	return computed(o.Part())
}

// Column is one column of every row: a name that Select has given, or a field of the
// records. Identity is the record id.
func (r ResultRef) Column(field FieldPath) Expr { return r.inside("[]", field) }

// Count is the number of rows.
func (r ResultRef) Count() Expr { return r.at("count") }

// Row is one row, the first one is 0.
func (r ResultRef) Row(index uint64) RowRef { return RowRef{result: r, index: index} }

// First is the first row, Row(0).
func (r ResultRef) First() RowRef { return r.Row(0) }

// inside goes on to a field. A name that the path would read as something else is
// refused: there is no way to write it.
func (r ResultRef) inside(path string, field FieldPath) Expr {
	if err := field.check(); err != nil {
		return r.refuse(err)
	}
	if field.identity {
		return r.at(path + "." + form.IdentityName)
	}
	for _, name := range field.names {
		if strings.ContainsAny(name, ".[]") {
			return r.refuse(form.Refuse("the path of a result cannot name the field %s: it has one of `.`, `[`, `]`", tree.Quote(name)))
		}
		path += "." + name
	}
	return r.at(path)
}

// RowRef is one row of the result of another operation. Where a value is given it stands
// for the whole row, see ResultRef.
type RowRef struct {
	result ResultRef
	index  uint64
}

func (r RowRef) path() string { return "[" + strconv.FormatUint(r.index, 10) + "]" }

// Expression is for the packages of this module.
func (r RowRef) Expression() (form.Part, form.Kind) { return r.result.at(r.path()).Expression() }

// Field is a column or a field of the row, see ResultRef.Column.
func (r RowRef) Field(field FieldPath) Expr { return r.result.inside(r.path(), field) }
