// Package writing makes the trees of the records that a program writes: of maps as package form
// does, and of structs by the tags that package layout reads for Decode too. A type that Decode
// could not read again is refused.
package writing

import (
	"reflect"
	"slices"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/ids/layout"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Use says what becomes of a record.
type Use uint8

// The uses of a record.
const (
	// Inserted: it is a new record.
	Inserted Use = iota
	// Changed: its fields are set in a record, or in the one that an upsert adds.
	Changed
	// Key: its fields find a record.
	Key
)

const ownID = "the record id is given by the server and cannot be written or used as a key"

// Record makes the tree of a whole record, or of an expression that gives one. The record id is
// no field: the server would store one of this name beside the id, and find no record by it. A
// struct may have a field for the id, as Decode fills it: changes leave it out, and in a new
// record it has to be empty. A struct is no key.
func Record(given any, use Use) form.Part {
	node, err := record(form.WalkRecords(others), reflect.ValueOf(given), use)
	if err != nil {
		return form.Part{Err: err}
	}
	return form.Part{Tree: node}
}

func record(w *form.Walk, v reflect.Value, use Use) (any, error) {
	v = follow(v)
	if !v.IsValid() {
		return nil, form.Refuse("nil is no record")
	}
	of := wholeOf(v.Type())
	switch {
	case of.isOther && use == Key:
		return nil, form.Refuse("a %s is no key: give a map[string]any or a value.Object of the fields that find the record", v.Type())
	case of.isOther:
		return nil, form.Refuse("a %s is no record: give a map[string]any, a value.Object, or a struct whose fields have the tag shamir", v.Type())
	case of.isStruct && use == Key:
		return nil, form.Refuse("a struct is no key, because a record is found only when all of its fields are equal: " +
			"give a map of the fields that find it, such as map[string]any{\"email\": user.Email}")
	case of.err != nil:
		return nil, of.err
	case of.isExpression && use == Inserted:
		return nil, form.Refuse("an expression is no new record: give a map or a struct, which may have expressions in it")
	case of.id != nil && use == Inserted && !v.FieldByIndex(of.id).IsZero():
		return nil, form.In(form.Refuse(ownID+": clear the field. Only the changes of an Update and the record of an Upsert may have one that was read, and leave it out"),
			tree.Quote(form.IdentityName))
	}
	node, err := of.write(w, v, 0)
	if err != nil {
		return nil, err
	}
	fields, _ := node.(value.Object)
	if data, isMarked := form.Single(fields, "$map"); isMarked {
		fields, _ = data.(value.Object)
	}
	if slices.ContainsFunc(fields, func(field value.Member) bool { return field.Name == form.IdentityName }) {
		return nil, form.In(form.Refuse(ownID), tree.Quote(form.IdentityName))
	}
	if use == Inserted {
		err = form.CheckWords(node)
	}
	return node, err
}

// follow goes through pointers and interfaces. Behind nil there is no valid value, and behind a
// pointer to itself neither.
func follow(v reflect.Value) reflect.Value {
	const most = 256
	for range most {
		if v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface {
			return v
		}
		v = v.Elem()
	}
	return reflect.Value{}
}

// NewRecords makes the trees of records that are inserted. given is a slice; each item is a
// record or a slice of records, and a mistake counts the records of all of them.
func NewRecords(given any) ([]any, error) {
	all := reflect.ValueOf(given)
	w := form.WalkRecords(others)
	trees := make([]any, 0, all.Len())
	add := func(v reflect.Value) error {
		node, err := record(w, v, Inserted)
		if err != nil {
			return form.In(err, form.Item("record", len(trees)))
		}
		trees = append(trees, node)
		return nil
	}
	for i := range all.Len() {
		item := follow(all.Index(i))
		if item.Kind() != reflect.Slice || isObject(item.Type()) {
			if err := add(item); err != nil {
				return nil, err
			}
			continue
		}
		trees = slices.Grow(trees, item.Len())
		for j := range item.Len() {
			if err := add(item.Index(j)); err != nil {
				return nil, err
			}
		}
	}
	return trees, nil
}

var (
	mapType        = reflect.TypeFor[map[string]any]()
	objectType     = reflect.TypeFor[value.Object]()
	expressionType = reflect.TypeFor[form.Expression]()
)

// isObject tells a value.Object, and a type that is based on it, from a list.
func isObject(typ reflect.Type) bool { return typ.ConvertibleTo(objectType) }

// whole is how a type is written as a whole record: a struct always by its tags.
type whole struct {
	write writer
	// id is the place of the field for the record id, nil when there is none.
	id []int
	// isOther: the type is no record.
	isExpression, isStruct, isOther bool
	err                             error
}

// wholes has the whole of each type.
var wholes sync.Map

func wholeOf(typ reflect.Type) *whole {
	if known, ok := wholes.Load(typ); ok {
		return known.(*whole)
	}
	w := &whole{write: asInMap}
	switch isExpression, err := expression(typ); {
	case typ == mapType, typ == objectType:
	case isExpression:
		w.isExpression, w.err = true, err
	case typ.Kind() == reflect.Struct:
		w.isStruct = true
		var s structure
		s, w.err = planner{}.structure(typ, true)
		w.id, w.write = s.id, s.write
	default:
		w.isOther = true
	}
	known, _ := wholes.LoadOrStore(typ, w)
	return known.(*whole)
}

// expression reports whether a type is an expression. The method of one that a struct with tags
// embeds is no reason to write that alone.
func expression(typ reflect.Type) (isExpression bool, err error) {
	if !typ.Implements(expressionType) {
		return false, nil
	}
	of := typ
	if typ.Kind() == reflect.Pointer {
		of = typ.Elem()
	}
	if of.Kind() == reflect.Struct && !layout.Of(of).Untagged {
		err = form.Refuse("the struct %s embeds an expression and would be nothing but that, without its other fields: give it a name in place of embedding it", of)
	}
	return true, err
}
