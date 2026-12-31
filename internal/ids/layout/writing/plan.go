package writing

import (
	"encoding"
	"encoding/json"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/layout"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// writer makes the tree of a value of one type.
type writer func(w *form.Walk, v reflect.Value, depth int) (any, error)

// asInMap writes a value as it would be written in a map[string]any.
func asInMap(w *form.Walk, v reflect.Value, depth int) (any, error) {
	return w.Value(v.Interface(), depth)
}

// others writes what a map of the program may hold beside the types that package form knows:
// structs, and pointers, slices and maps that lead to them.
func others(w *form.Walk, given any, depth int) (node any, isKnown bool, err error) {
	p := planOf(reflect.TypeOf(given))
	switch {
	case !p.isRecord:
		return nil, false, nil
	case p.err != nil:
		return nil, true, p.err
	}
	node, err = p.write(w, reflect.ValueOf(given), depth)
	return node, true, err
}

// plan is how the values of a type are written. It is found out once and kept.
type plan struct {
	write writer
	// isRecord: the type is a struct with fields, or pointers, slices and maps lead to one.
	// Such a value may stand in a map too.
	isRecord bool
	// err says why the type is refused, whatever the value is. Its steps lead into the type.
	err error
}

// plans has the plan of each type.
var plans sync.Map

func planOf(typ reflect.Type) *plan {
	if known, ok := plans.Load(typ); ok {
		return known.(*plan)
	}
	known, _ := plans.LoadOrStore(typ, planner{}.plan(typ))
	return known.(*plan)
}

// planner makes the plan of a type and of all types inside of it. It has the unfinished ones
// too, because a type may contain itself.
type planner map[reflect.Type]*plan

func (made planner) plan(typ reflect.Type) *plan {
	if known, ok := made[typ]; ok {
		return known
	}
	p := &plan{}
	made[typ] = p
	p.write, p.err = made.writer(typ, p)
	return p
}

func (made planner) writer(typ reflect.Type, p *plan) (writer, error) {
	switch typ {
	case reflect.TypeFor[value.RecordID](), reflect.TypeFor[value.Decimal]():
		return asInMap, nil
	case reflect.TypeFor[big.Int]():
		return func(w *form.Walk, v reflect.Value, depth int) (any, error) {
			return w.Value(addressable(v).Addr().Interface(), depth)
		}, nil
	case reflect.TypeFor[tree.SetValue]():
		return nil, form.ErrNoSet
	case reflect.TypeFor[json.Number]():
		return nil, form.Refuse("a json.Number is written as a number, and Decode reads none into it: give the field an integer, a float64 or a value.Decimal")
	}
	isExpression, embeds := expression(typ)
	switch {
	case embeds != nil:
		// It is refused in a map too, where it would pass for an expression.
		p.isRecord = true
		return nil, embeds
	case isExpression:
		return nil, form.Refuse("Decode reads no %s: an expression stands in a field of the type any", typ)
	case isObject(typ):
		return nil, form.Refuse("Decode reads no %s: give the field a map[string]any or a struct", typ)
	case layout.ReadsText(typ):
		return textOf(typ)
	}
	switch typ.Kind() {
	case reflect.Bool:
		return func(_ *form.Walk, v reflect.Value, _ int) (any, error) { return v.Bool(), nil }, nil
	case reflect.String:
		return func(_ *form.Walk, v reflect.Value, _ int) (any, error) { return v.String(), form.Text(v.String()) }, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(_ *form.Walk, v reflect.Value, _ int) (any, error) { return v.Int(), nil }, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return func(_ *form.Walk, v reflect.Value, _ int) (any, error) { return v.Uint(), nil }, nil
	case reflect.Float32, reflect.Float64:
		return func(w *form.Walk, v reflect.Value, depth int) (any, error) { return w.Value(v.Float(), depth) }, nil
	case reflect.Interface:
		if typ.NumMethod() == 0 {
			return asInMap, nil
		}
	case reflect.Pointer:
		inner := made.plan(typ.Elem())
		p.isRecord = inner.isRecord
		return func(w *form.Walk, v reflect.Value, depth int) (any, error) {
			if v.IsNil() {
				return nil, nil
			}
			if err := w.Enter(depth); err != nil {
				return nil, err
			}
			// A pointer is a level too, because it may lead to itself. The server takes 64.
			return inner.write(w, v.Elem(), depth+1)
		}, inner.err
	case reflect.Slice, reflect.Array:
		return made.list(typ, p)
	case reflect.Map:
		return made.mapping(typ, p)
	case reflect.Struct:
		p.isRecord = hasFields(typ)
		s, err := made.structure(typ, false)
		return s.write, err
	}
	return nil, form.Refuse("Decode reads nothing into a %s, so it is not written", typ)
}

// hasFields tells a struct that may be a record from one that shows nothing of itself.
func hasFields(typ reflect.Type) bool {
	for i := range typ.NumField() {
		if field := typ.Field(i); field.IsExported() || field.Anonymous {
			return true
		}
	}
	return false
}

// addressable gives the value itself, or a copy that has an address.
func addressable(v reflect.Value) reflect.Value {
	if v.CanAddr() {
		return v
	}
	copied := reflect.New(v.Type()).Elem()
	copied.Set(v)
	return copied
}

// zoned is a time.Time, or a type that embeds one.
type zoned interface {
	Zone() (name string, offset int)
	Format(layout string) string
}

// textOf writes a type that Decode reads from a text.
func textOf(typ reflect.Type) (writer, error) {
	if !reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
		return nil, form.Refuse("a %s is read by its UnmarshalText, and has no MarshalText to be written", typ)
	}
	if typ.Kind() == reflect.Struct {
		switch l := layout.Of(typ); {
		case l.Embedded == nil:
		case l.Embedded.Kind() == reflect.Pointer:
			return nil, form.Refuse("the struct %s embeds a %s, which may be nil: embed the type itself", typ, l.Embedded)
		case len(l.Fields) > 0:
			return nil, form.Refuse("the struct %s embeds a %s and is read from a text like that, without its other fields: give it a name in place of embedding it", typ, l.Embedded)
		}
	}
	return func(_ *form.Walk, v reflect.Value, _ int) (any, error) {
		own := addressable(v).Addr().Interface().(encoding.TextMarshaler)
		text, err := own.MarshalText()
		if err != nil {
			// The error may show the value.
			return nil, form.Refuse("the MarshalText of the %s has failed", typ)
		}
		if moment, isTime := own.(zoned); isTime {
			// A type may have another text, without an offset.
			_, offset := moment.Zone()
			if offset%60 != 0 && string(text) == moment.Format(time.RFC3339Nano) {
				return nil, form.Refuse("the offset of the time has seconds, which its text would drop: give its UTC()")
			}
		}
		return string(text), form.Text(string(text))
	}, nil
}

func (made planner) list(typ reflect.Type, p *plan) (writer, error) {
	isNil := func(v reflect.Value) bool { return v.Kind() == reflect.Slice && v.IsNil() }
	if inner := typ.Elem(); inner.Kind() == reflect.Uint8 && !layout.ReadsText(inner) {
		return func(w *form.Walk, v reflect.Value, _ int) (any, error) {
			if isNil(v) {
				return nil, nil
			}
			if err := w.Weigh(v.Len()); err != nil {
				return nil, err
			}
			return append([]byte{}, addressable(v).Bytes()...), nil
		}, nil
	}
	inner := made.plan(typ.Elem())
	p.isRecord = inner.isRecord
	return func(w *form.Walk, v reflect.Value, depth int) (any, error) {
		if isNil(v) {
			return nil, nil
		}
		if err := enter(w, depth, v.Len()); err != nil {
			return nil, err
		}
		items := make([]any, v.Len())
		for i := range items {
			node, err := inner.write(w, v.Index(i), depth+1)
			if err != nil {
				return nil, form.In(err, form.Item("item", i))
			}
			items[i] = node
		}
		return items, nil
	}, inner.err
}

// enter begins with a list or an object of so many values.
func enter(w *form.Walk, depth, values int) error {
	if err := w.Enter(depth); err != nil {
		return err
	}
	return w.Count(values)
}

func (made planner) mapping(typ reflect.Type, p *plan) (writer, error) {
	if typ.Key().Kind() != reflect.String {
		return nil, form.Refuse("the keys of a %s are no texts, and names of fields are", typ)
	}
	inner := made.plan(typ.Elem())
	p.isRecord = inner.isRecord
	return func(w *form.Walk, v reflect.Value, depth int) (any, error) {
		if v.IsNil() {
			return nil, nil
		}
		if err := enter(w, depth, v.Len()); err != nil {
			return nil, err
		}
		names := v.MapKeys()
		slices.SortFunc(names, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		members := make(value.Object, len(names))
		for i, name := range names {
			node, err := inner.write(w, v.MapIndex(name), depth+1)
			if err != nil {
				return nil, form.In(err, tree.Quote(name.String()))
			}
			members[i] = value.Member{Name: name.String(), Value: node}
		}
		return tree.UserMap(members), nil
	}, inner.err
}

// structure is how a struct is written by its tags. Its members have the order of their names,
// as those of a map have.
type structure struct {
	layout  *layout.Layout
	members []member
	// id is the place of the record id in a whole record. It is no member, so its type is free.
	id []int
}

type member struct {
	layout.Field
	plan *plan
	// isZero is nil when no option asks for it.
	isZero func(v reflect.Value) bool
}

func (made planner) structure(typ reflect.Type, isWhole bool) (structure, error) {
	s := structure{layout: layout.Of(typ)}
	switch {
	case s.layout.Unnamed && isWhole:
		return s, form.Refuse("%v, or give a map, such as the Fields of a Row", s.layout.Err)
	case s.layout.Err != nil:
		return s, s.layout.Err
	case s.layout.Lost:
		return s, form.Refuse("the struct %s embeds a %s whose value belongs to no field: give it a tag, or `shamir:\"-\"`", typ, s.layout.Embedded)
	}
	for _, field := range s.layout.Fields {
		if isWhole && field.Name == form.IdentityName {
			s.id = field.Index
			continue
		}
		m := member{Field: field, plan: made.plan(field.Type)}
		if m.plan.err != nil {
			return s, form.In(m.plan.err, tree.Quote(field.Name))
		}
		if field.NullZero || field.OmitZero {
			m.isZero = zeroOf(field.Type)
		}
		s.members = append(s.members, m)
	}
	slices.SortFunc(s.members, func(a, b member) int { return strings.Compare(a.Name, b.Name) })
	return s, nil
}

func (s structure) write(w *form.Walk, v reflect.Value, depth int) (any, error) {
	if err := w.Enter(depth); err != nil {
		return nil, err
	}
	members := make(value.Object, 0, len(s.members))
	for i := range s.members {
		m := &s.members[i]
		field := v.FieldByIndex(m.Index)
		isZero := m.isZero != nil && m.isZero(field)
		if isZero && m.OmitZero {
			continue
		}
		// One by one: those that are left out do not count.
		if err := w.Count(1); err != nil {
			return nil, err
		}
		var node any
		if !isZero {
			var err error
			if node, err = m.plan.write(w, field, depth+1); err != nil {
				return nil, form.In(err, tree.Quote(m.Name))
			}
		}
		members = append(members, value.Member{Name: m.Name, Value: node})
	}
	if s.layout.Rest == nil {
		return tree.UserMap(members), nil
	}
	rest := form.SortedMembers(v.FieldByIndex(s.layout.Rest).Interface().(map[string]any))
	for _, other := range rest {
		if s.layout.Has(other.Name) {
			return nil, form.In(form.Refuse("the struct has a field of this name, and its rest has one too"), tree.Quote(other.Name))
		}
	}
	if err := w.Fill(rest, depth); err != nil {
		return nil, err
	}
	members = append(members, rest...)
	slices.SortFunc(members, form.ByName)
	return tree.UserMap(members), nil
}

// zeroOf tells the zero value of a type as package encoding/json does for omitzero: by the
// method IsZero, if there is one.
func zeroOf(typ reflect.Type) func(v reflect.Value) bool {
	type zeroer interface{ IsZero() bool }
	zeroerType := reflect.TypeFor[zeroer]()
	switch {
	case typ.Kind() == reflect.Pointer && typ.Implements(zeroerType):
		return func(v reflect.Value) bool { return v.IsNil() || v.Interface().(zeroer).IsZero() }
	case typ.Kind() != reflect.Pointer && reflect.PointerTo(typ).Implements(zeroerType):
		return func(v reflect.Value) bool { return addressable(v).Addr().Interface().(zeroer).IsZero() }
	}
	return reflect.Value.IsZero
}
