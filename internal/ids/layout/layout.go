// Package layout finds the fields of a record in a Go struct, by the tag `shamir`. Decode reads
// structs by it, and package writing writes them by it.
package layout

import (
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Layout is where the fields of a record stand in a struct.
type Layout struct {
	Fields []Field
	// Rest is the place of the map for all other fields, nil when there is none.
	Rest []int
	// Err says why no record belongs to the type. Fields and Rest do not count then.
	Err error
	// Unnamed is the reason that a field has no tag. It may be a type that nobody can change.
	Unnamed bool
	// Untagged is the reason that no field has a tag, nor needs one: the type is no record.
	Untagged bool
	// Embedded is an embedded type that is read from a text, or a pointer to one, nil when there is
	// none. It lends its methods to the struct, which then is read from a text too where it is a
	// value of a field.
	Embedded reflect.Type
	// Lost: the value of Embedded belongs to no field.
	Lost bool

	names map[string]struct{}
}

// Field is a field of a record in a struct.
type Field struct {
	Name string
	// Index is its place, as reflect.Value.FieldByIndex takes it.
	Index []int
	Type  reflect.Type
	// NullZero: null and the zero value are the same.
	NullZero bool
	// OmitZero: the zero value is not written.
	OmitZero bool
}

// Has reports whether a field of the struct has this name.
func (l *Layout) Has(name string) bool {
	_, known := l.names[name]
	return known
}

// layouts keeps the layout of each type.
var layouts sync.Map

// Of gives the layout of a struct. Its tags are read once.
func Of(typ reflect.Type) *Layout {
	if known, ok := layouts.Load(typ); ok {
		return known.(*Layout)
	}
	l := &Layout{names: map[string]struct{}{}}
	if l.Err = l.read(typ, nil); l.Err == nil && len(l.Fields) == 0 && l.Rest == nil {
		l.Untagged = true
		l.Err = fmt.Errorf("the struct %s has no field with a tag, so no field of a record belongs to it", typ)
	}
	known, _ := layouts.LoadOrStore(typ, l)
	return known.(*Layout)
}

// ReadsText reports whether a value of the type is read from a text by its own method.
func ReadsText(typ reflect.Type) bool {
	return reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

// tagName is the key of the tags of a struct.
const tagName = "shamir"

func (l *Layout) read(typ reflect.Type, above []int) error {
	for i := range typ.NumField() {
		field := typ.Field(i)
		index := append(slices.Clip(above), i)
		tag, tagged := field.Tag.Lookup(tagName)
		name, options, _ := strings.Cut(tag, ",")
		if field.Anonymous {
			l.embed(field.Type, tagged)
		}
		switch {
		case tag == "-":
			continue
		case field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct:
			if err := l.read(field.Type, index); err != nil {
				return err
			}
			continue
		case field.Anonymous && !tagged && field.Type.Kind() == reflect.Pointer:
			return fmt.Errorf("the struct %s embeds a pointer: embed the struct itself, or give the field a tag", typ)
		case !field.IsExported() && !tagged:
			continue
		case !field.IsExported():
			return fmt.Errorf("the field %s.%s has a tag and is not exported", typ, field.Name)
		case options == "rest" && name == "":
			if field.Type != reflect.TypeFor[map[string]any]() || l.Rest != nil {
				return fmt.Errorf("the field %s.%s for the rest has to be the only one, and a map[string]any", typ, field.Name)
			}
			l.Rest = index
			continue
		}
		found := Field{Name: name, Index: index, Type: field.Type}
		if err := found.options(options); err != nil {
			return fmt.Errorf("the tag of %s.%s has %w", typ, field.Name, err)
		}
		if name == "" {
			l.Unnamed = true
			return fmt.Errorf("the field %s.%s has no name: give it a tag such as `shamir:\"name\"`, or `shamir:\"-\"`", typ, field.Name)
		}
		if l.Has(name) {
			return fmt.Errorf("two fields of %s have the name %q", typ, name)
		}
		l.names[name] = struct{}{}
		l.Fields = append(l.Fields, found)
	}
	return nil
}

// embed notes an embedded type that is read from a text.
func (l *Layout) embed(typ reflect.Type, tagged bool) {
	inner := typ
	if typ.Kind() == reflect.Pointer {
		inner = typ.Elem()
	}
	if !ReadsText(inner) {
		return
	}
	l.Embedded = typ
	// A type can not embed itself but by a pointer, so this comes to an end.
	if !tagged && typ.Kind() == reflect.Struct && Of(typ).Untagged {
		l.Lost = true
	}
}

// options reads what stands behind the name.
func (f *Field) options(list string) error {
	if list == "" {
		return nil
	}
	for option := range strings.SplitSeq(list, ",") {
		switch option {
		case "nullzero":
			f.NullZero = true
		case "omitzero":
			f.OmitZero = true
		case "omitempty":
			return fmt.Errorf("the option %q: write omitzero, which leaves out the zero value", option)
		default:
			return fmt.Errorf("the unknown option %q", option)
		}
	}
	return nil
}
