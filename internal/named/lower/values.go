package lower

import (
	"errors"
	"slices"
	"strconv"

	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// field gives the id of a field name.
func (w *walk) field(name string, at *tree.Place, in scope) (uint64, error) {
	id, err := w.names.Field(in.repo, name, in.use, at)
	var refusal *tree.Error
	if in.subscribed && errors.As(err, &refusal) {
		return 0, at.Fail(tree.KindName, "field %s cannot be used in a subscription: no record has it yet (write one record with it first, or subscribe as an account that may write): %s", tree.Quote(name), refusal.Message)
	}
	return id, err
}

// fieldPath lowers an array of field names. A single name may stand alone where a field
// is addressed.
func (w *walk) fieldPath(node any, alone bool, at *tree.Place, in scope) (any, error) {
	if name, ok := node.(string); ok && alone {
		id, err := w.field(name, at, in)
		if err != nil {
			return nil, err
		}
		return []any{id}, nil
	}
	names, ok := tree.ItemsOf(node)
	switch {
	case !ok && alone:
		return nil, at.Refuse("expected a field name or an array of field names, found %s", tree.KindOf(node))
	case !ok:
		return nil, at.Refuse("expected an array of field names, found %s", tree.KindOf(node))
	case len(names) == 0:
		return nil, at.Refuse("a field path names at least one field")
	}
	path := make([]any, len(names))
	for i, node := range names {
		at := at.Index(i)
		name, ok := node.(string)
		if !ok {
			return nil, at.Refuse("expected a field name, found %s", tree.KindOf(node))
		}
		id, err := w.field(name, at, in)
		if err != nil {
			return nil, err
		}
		path[i] = id
	}
	return path, nil
}

func (w *walk) idPath(node any, at *tree.Place, in scope) (any, error) {
	return w.fieldPath(node, false, at, in)
}

// fieldName lowers one field of a record, never a path into one.
func (w *walk) fieldName(node any, at *tree.Place, in scope) (any, error) {
	if path, _ := tree.ItemsOf(node); len(path) > 1 {
		return nil, at.Refuse("expected one field name, not a path into a field")
	}
	return w.fieldPath(node, true, at, in)
}

// fieldTarget lowers what a filter or an order looks at: an output column, a field or
// the record id.
func (w *walk) fieldTarget(node any, at *tree.Place, in scope) (any, error) {
	if in.outputs && in.read != nil {
		if slot, ok := in.read.outputOf(node); ok {
			return one(w.num.targetOutput, slot), nil
		}
	}
	if isObject(node) {
		return w.identity(node, at)
	}
	return w.fieldPath(node, true, at, in)
}

func (w *walk) returningField(node any, at *tree.Place, in scope) (any, error) {
	if isObject(node) {
		return w.identity(node, at)
	}
	return w.fieldName(node, at, in)
}

func (w *walk) identity(node any, at *tree.Place) (any, error) {
	m, _ := tree.MembersOf(node)
	name, inner, _ := m.Single()
	if name == "identity" && inner == true {
		return one(w.num.targetIdentity, nil), nil
	}
	if name == "output" {
		return nil, at.Refuse("an output column is named by its label, not by a slot")
	}
	return nil, at.Refuse(`expected a field name, an array of field names or {"identity": true}`)
}

// aggregateField lowers the field of an aggregate; null is all rows.
func (w *walk) aggregateField(node any, at *tree.Place, in scope) (any, error) {
	if node == nil {
		return w.num.aggregateAll, nil
	}
	path, err := w.fieldPath(node, true, at, in)
	if err != nil {
		return nil, err
	}
	return one(w.num.aggregateField, path), nil
}

func (w *walk) recordID(node any, at *tree.Place, _ scope) (any, error) { return textOf(node, at) }

func (w *walk) filter(node any, at *tree.Place, in scope) (any, error) {
	m, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	in.compared, in.operand = true, noOperand
	return w.tagged(w.filters, m, at, in)
}

// expressions are the names that make an object an expression.
var expressions = []string{"$ref", "$query", "$fn", "$expr", "$cond", "$param", "$event"}

func isExpression(name string) bool { return slices.Contains(expressions, name) }

// filterValue lowers a literal or an expression.
func (w *walk) filterValue(node any, at *tree.Place, in scope) (any, error) {
	in.outputs = false
	view, err := tree.Look(node, at)
	if err != nil {
		return nil, err
	}
	switch view.Kind {
	case tree.Null:
		return w.num.null, nil
	case tree.Bool:
		return one(w.num.boolean, view.Bool), nil
	case tree.Int:
		return one(w.num.integer, integer(view.Int)), nil
	case tree.Whole:
		return nil, ambiguous(at)
	case tree.Float:
		if !view.IsFinite() {
			return nil, at.Refuse("expected a finite number")
		}
		return one(w.num.float, view.Float), nil
	case tree.Text, tree.Decimal:
		return one(w.num.text, view.Text), nil
	case tree.Bytes:
		return one(w.num.binary, view.Bytes), nil
	case tree.Uint, tree.Big:
		if !in.compared {
			return nil, at.Refuse("an integer beyond i64 has no literal here: write it as a value of a record, or its decimal text to compare it")
		}
		if view.Kind == tree.Uint {
			view.Text = strconv.FormatUint(view.Uint, 10)
		}
		return one(w.num.text, view.Text), nil
	case tree.List:
		in = in.part(insideOperand)
		items := make([]any, len(view.Items))
		for i, item := range view.Items {
			if items[i], err = w.filterValue(item, at.Index(i), in); err != nil {
				return nil, err
			}
		}
		return one(w.num.array, items), nil
	case tree.Object:
		return w.expression(node, view.Members, at, in)
	}
	return nil, noLiteral(node, at)
}

// expression lowers an object that one of its names makes an expression.
func (w *walk) expression(node any, m tree.Members, at *tree.Place, in scope) (any, error) {
	kind := ""
	for _, name := range expressions {
		if !m.Has(name) {
			continue
		}
		if kind != "" {
			return nil, noLiteral(node, at)
		}
		kind = name
	}
	if kind == "" {
		return nil, noLiteral(node, at)
	}
	for name := range m.All() {
		if name != kind && (kind != "$query" || name != "path") {
			return nil, at.Key(name).Refuse("%q takes no such member", kind)
		}
	}
	inner, _ := m.Get(kind)
	here := at.Key(kind)
	var number, member uint64
	var payload any
	var err error
	switch kind {
	case "$query":
		payload, err = w.reference(inner, m, at, in)
		if err != nil {
			return nil, err
		}
		return one(w.num.queryRef, payload), nil
	case "$ref":
		if in.operand == insideOperand {
			return nil, here.Refuse("a field of the record is readable only as an argument of $fn here")
		}
		number, member = w.num.fieldRef, w.num.fieldRefPath
		payload, err = w.fieldTarget(inner, here, in)
	case "$fn":
		number, member = w.num.call, w.num.callFn
		payload, err = w.function(inner, here, in)
	case "$expr":
		number, member = w.num.expression, w.num.expressionBody
		payload, err = w.plain(w.filterExpr, inner, here, in.part(insideOperand))
	case "$cond":
		number, member = w.num.condition, w.num.conditionBody
		payload, err = w.plain(w.cond, inner, here, in.part(insideOperand))
	case "$param":
		number, member = w.num.parameter, w.num.parameterSlot
		payload, err = in.parameter(inner, here)
	case "$event":
		number, member = w.num.reactive, w.num.reactiveField
		payload, err = w.event(inner, here)
	}
	if err != nil {
		return nil, err
	}
	return one(number, one(member, payload)), nil
}

// plain lowers a struct that stands in an expression.
func (w *walk) plain(typ *schema.Type, node any, at *tree.Place, in scope) (any, error) {
	m, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	return w.members(typ.Members.All(), m, at, in)
}

// function lowers `"NAME"`, or an object with the name and the arguments.
func (w *walk) function(node any, at *tree.Place, in scope) (any, error) {
	if name, ok := node.(string); ok {
		return one(w.num.callSimple, name), nil
	}
	m, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	payload, err := w.members(w.complexCall.Members.All(), m, at, in.part(callArgument))
	if err != nil {
		return nil, err
	}
	return one(w.complexCall.Number, payload), nil
}

func (in scope) parameter(node any, at *tree.Place) (any, error) {
	name, err := textOf(node, at)
	if err != nil {
		return nil, err
	}
	slot, ok := in.params[base(name)]
	if !ok {
		return nil, at.Refuse("there is no binding %s here", tree.Quote(name))
	}
	return slot, nil
}

func (w *walk) event(node any, at *tree.Place) (any, error) {
	name, err := textOf(node, at)
	if err != nil {
		return nil, err
	}
	found, err := variant(w.events, name, at)
	if err != nil {
		return nil, err
	}
	return found.Number, nil
}

// extOperand is the extension of a document value that holds an operand.
const extOperand = 1

// literalData lowers data that takes no expressions.
func (w *walk) literalData(node any, at *tree.Place, in scope) (any, error) {
	return w.data(node, false, at, in)
}

// writtenData lowers a value that is stored: an expression in it is computed for each
// record.
func (w *walk) writtenData(node any, at *tree.Place, in scope) (any, error) {
	return w.data(node, true, at, in)
}

// insertedRow lowers a record, which the wire carries packed.
func (w *walk) insertedRow(node any, at *tree.Place, in scope) (any, error) {
	lowered, err := w.data(node, true, at, in)
	if err != nil {
		return nil, err
	}
	if _, ok := lowered.(msgpack.Map); !ok {
		return nil, at.Refuse("a record is a map of field names, not %s", tree.KindOf(node))
	}
	return w.pack(lowered)
}

func (w *walk) data(node any, written bool, at *tree.Place, in scope) (any, error) {
	view, err := tree.Look(node, at)
	if err != nil {
		return nil, err
	}
	switch view.Kind {
	case tree.Null:
		return nil, nil
	case tree.Bool:
		return view.Bool, nil
	case tree.Int:
		return integer(view.Int), nil
	case tree.Uint:
		return view.Uint, nil
	case tree.Big:
		return nil, at.Refuse("an integer beyond 64 bits has no form on the wire")
	case tree.Whole:
		return nil, ambiguous(at)
	case tree.Float:
		if !view.IsFinite() {
			return nil, at.Refuse("a stored number has to be finite")
		}
		return view.Float, nil
	case tree.Text, tree.Decimal:
		return view.Text, nil
	case tree.Bytes:
		return view.Bytes, nil
	case tree.Set:
		return nil, at.Refuse("a request carries no sets: write an array")
	case tree.List:
		items := make([]any, len(view.Items))
		for i, item := range view.Items {
			if items[i], err = w.data(item, written, at.Index(i), in); err != nil {
				return nil, err
			}
		}
		return items, nil
	case tree.Object:
		if written && hasExpression(view.Members) {
			return w.operand(node, view.Members, at, in)
		}
		if err := refuseTag(view.Members, written, at); err != nil {
			return nil, err
		}
	}
	return w.fields(view.Members, written, view.At, in)
}

// hasExpression: `$ref` alone is none, because a stored value is no copy of a field.
func hasExpression(m tree.Members) bool {
	for name := range m.All() {
		if name != "$ref" && isExpression(name) {
			return true
		}
	}
	return false
}

func (w *walk) operand(node any, m tree.Members, at *tree.Place, in scope) (any, error) {
	in.operand = insideOperand
	in.outputs = false
	lowered, err := w.expression(node, m, at, in)
	if err != nil {
		return nil, err
	}
	packed, err := w.pack(lowered)
	if err != nil {
		return nil, err
	}
	return msgpack.Ext{Type: extOperand, Data: packed}, nil
}

// refuseTag refuses a map with one name that looks like a tag.
func refuseTag(m tree.Members, written bool, at *tree.Place) error {
	name, _, _ := m.Single()
	if name == "" || name[0] != '$' {
		return nil
	}
	reason := "is no tag"
	switch {
	case isExpression(name) && written:
		reason = "is readable only as an argument of $fn here"
	case isExpression(name):
		reason = "is an expression, and only a value may stand here"
	}
	return at.Refuse(`%s %s; a map with this one key is written {"$map": ...}`, tree.Quote(name), reason)
}

// fields lowers a map: its names are field names.
func (w *walk) fields(m tree.Members, written bool, at *tree.Place, in scope) (any, error) {
	entries := make(msgpack.Map, 0, m.Len())
	for name, node := range m.All() {
		at := at.Key(name)
		id, err := w.field(name, at, in)
		if err != nil {
			return nil, err
		}
		lowered, err := w.data(node, written, at, in)
		if err != nil {
			return nil, err
		}
		entries = append(entries, msgpack.Entry{Key: ids.FieldKey(id), Value: lowered})
	}
	return entries, nil
}
