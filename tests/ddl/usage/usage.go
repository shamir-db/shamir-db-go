// Package usage compares the requests of a test with the tables of the wire, so that an
// operation, a variant or a member without a case is found by its name.
package usage

import (
	"fmt"
	"reflect"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// Labels are names of parts: `CreateDbOp.if_not_exists`, `ListOp::tables`,
// `ListOp::tables.repo`.
type Labels map[string]bool

// Of lists everything that a type reaches. skip leaves out a type by its name, or a
// variant by its label, with all that only it reaches.
func Of(root *schema.Ref, skip func(label string) bool) Labels {
	l := lister{labels: Labels{}, seen: map[string]bool{}, skip: skip}
	l.ref(root)
	return l.labels
}

type lister struct {
	labels Labels
	seen   map[string]bool
	skip   func(label string) bool
}

func (l lister) ref(ref *schema.Ref) {
	for _, arg := range ref.Args {
		l.ref(arg)
	}
	if ref.Op != schema.OpNamed || ref.Type.Flags.Rule || l.seen[ref.Type.Name] || l.skip(ref.Type.Name) {
		return
	}
	typ := ref.Type
	l.seen[typ.Name] = true
	switch typ.Kind {
	case schema.KindStruct:
		l.members(typ.Name, typ.Members)
	case schema.KindNewtype:
		l.ref(typ.Members.All()[0].Type)
	case schema.KindEnum:
		for _, variant := range typ.Variants() {
			owner := typ.Name + "::" + variant.Name
			if l.skip(owner) {
				continue
			}
			l.labels[owner] = true
			switch variant.Shape {
			case schema.ShapeStruct:
				l.members(owner, variant.Members)
			case schema.ShapeNewtype:
				l.ref(variant.Members.All()[0].Type)
			}
		}
	}
}

func (l lister) members(owner string, members schema.Members) {
	for _, member := range members.All() {
		label := owner + "." + member.Name
		if l.skip(label) {
			continue
		}
		l.labels[label] = true
		l.ref(member.Type)
	}
}

// Add adds the labels of what a decoded value of this type has. A member with a default
// counts only with another value than that.
func (labels Labels) Add(ref *schema.Ref, node any) error {
	switch ref.Op {
	case schema.OpOption:
		if node != nil {
			return labels.Add(ref.Item(), node)
		}
	case schema.OpList, schema.OpFixed:
		items, _ := node.([]any)
		for _, item := range items {
			if err := labels.Add(ref.Args[0], item); err != nil {
				return err
			}
		}
	case schema.OpMap:
		entries, _ := node.(msgpack.Map)
		for _, entry := range entries {
			if err := labels.Add(ref.Args[1], entry.Value); err != nil {
				return err
			}
		}
	case schema.OpNamed:
		return labels.named(ref.Type, node)
	}
	return nil
}

func (labels Labels) named(typ *schema.Type, node any) error {
	if typ.Flags.Rule {
		// Code reads it, not a table.
		return nil
	}
	switch typ.Kind {
	case schema.KindStruct:
		return labels.members(typ.Name, typ.Members, node)
	case schema.KindNewtype:
		return labels.Add(typ.Members.All()[0].Type, node)
	case schema.KindEnum:
		number, isUnit := node.(uint64)
		var payload any
		if entries, _ := node.(msgpack.Map); len(entries) == 1 {
			number, isUnit = entries[0].Key.(uint64)
			payload = entries[0].Value
		}
		variant := typ.VariantAt(number)
		if !isUnit || variant == nil {
			return fmt.Errorf("%v is no variant of %s", node, typ.Name)
		}
		owner := typ.Name + "::" + variant.Name
		labels[owner] = true
		switch variant.Shape {
		case schema.ShapeNewtype:
			return labels.Add(variant.Members.All()[0].Type, payload)
		case schema.ShapeStruct:
			return labels.members(owner, variant.Members, payload)
		}
	}
	return nil
}

func (labels Labels) members(owner string, members schema.Members, node any) error {
	entries, _ := node.(msgpack.Map)
	for _, entry := range entries {
		number, _ := entry.Key.(uint64)
		member := members.At(number)
		if member == nil {
			return fmt.Errorf("%s has no member %v", owner, entry.Key)
		}
		if !isDefault(member, entry.Value) {
			labels[owner+"."+member.Name] = true
		}
		if err := labels.Add(member.Type, entry.Value); err != nil {
			return err
		}
	}
	return nil
}

func isDefault(member *schema.Member, node any) bool {
	if member.Default == nil {
		return node == nil
	}
	return reflect.DeepEqual(member.Default.Value, node)
}
