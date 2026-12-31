// Package tree reads the input of a named request: strict JSON text, or a tree of Go
// values that was never text. Both give the same tree, so one walk serves them: nil, bool,
// int64, float64, string, []any, value.List and value.Object. SetValue marks an explicit
// set in named form. The text writes values that JSON cannot hold as tags, such as
// {"$u64": "18446744073709551615"}; a Go tree holds values such as uint64, big.Int,
// value.Decimal, []byte and map[string]any directly. Look makes one View of both.
package tree

import (
	"iter"
	"maps"
	"math/big"
	"slices"
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/value"
)

// SetValue is an internal marker for an explicit set in request JSON.
type SetValue []any

// Check bounds a tree of Go values the way Parse bounds a text, and refuses the Go types
// that have no form in a request.
func Check(root any) error {
	var c checker
	return c.value(root)
}

type checker struct {
	values int
	path   steps
}

func (c *checker) count() error {
	c.values++
	if c.values > MaxValues {
		return c.path.fail(KindLimit, tooMany)
	}
	return nil
}

func (c *checker) value(node any) error {
	if err := c.count(); err != nil {
		return err
	}
	switch node := node.(type) {
	case nil, bool, int64, uint64, float64, []byte, big.Int, value.Decimal, value.RecordID:
		return nil
	case *big.Int:
		if node != nil {
			return nil
		}
	case string:
		return c.text(node)
	case []any:
		return c.items(node)
	case value.List:
		return c.items(node)
	case SetValue:
		return c.items(node)
	case value.Object:
		if err := c.path.checkNames(node); err != nil {
			return err
		}
		return c.members(Members{entries: node})
	case map[string]any:
		return c.members(membersOfMap(node))
	}
	return c.path.fail(KindShape, KindOf(node)+" has no form in a request")
}

func (c *checker) text(text string) error {
	if !utf8.ValidString(text) {
		return c.path.fail(KindShape, "a text is not valid UTF-8")
	}
	return nil
}

func (c *checker) items(items []any) error {
	for i, item := range items {
		if err := c.inside(step{index: i}, item); err != nil {
			return err
		}
	}
	return c.depth(len(items))
}

func (c *checker) members(members Members) error {
	for name, inner := range members.All() {
		err := c.count()
		if err == nil {
			err = c.text(name)
		}
		if err == nil {
			err = c.inside(step{name: name, index: -1}, inner)
		}
		if err != nil {
			return err
		}
	}
	return c.depth(len(members.entries))
}

// depth is asked for an empty array or object too: it is one level like any other.
func (c *checker) depth(items int) error {
	if items == 0 && len(c.path) >= maxDepth {
		return c.path.fail(KindLimit, tooDeep)
	}
	return nil
}

func (c *checker) inside(s step, inner any) error {
	if len(c.path) >= maxDepth {
		return c.path.fail(KindLimit, tooDeep)
	}
	c.path = append(c.path, s)
	err := c.value(inner)
	c.path = c.path[:len(c.path)-1]
	return err
}

// Members are the members of an object that are still to be read: what another rule has
// read is hidden.
type Members struct {
	entries value.Object
	hidden  []string
}

// MembersOf gives the members of an object. A map[string]any is data and has none.
func MembersOf(node any) (members Members, ok bool) {
	object, ok := node.(value.Object)
	return Members{entries: object}, ok
}

// membersOfMap gives the entries of a user map, in the order of their names.
func membersOfMap(entries map[string]any) Members {
	object := make(value.Object, 0, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		object = append(object, value.Member{Name: name, Value: entries[name]})
	}
	return Members{entries: object}
}

// Without hides members.
func (m Members) Without(names ...string) Members {
	m.hidden = append(slices.Clip(m.hidden), names...)
	return m
}

// All gives names and values in their order.
func (m Members) All() iter.Seq2[string, any] {
	return func(yield func(string, any) bool) {
		for _, entry := range m.entries {
			if !slices.Contains(m.hidden, entry.Name) && !yield(entry.Name, entry.Value) {
				return
			}
		}
	}
}

// Get finds one member.
func (m Members) Get(name string) (node any, ok bool) {
	for key, node := range m.All() {
		if key == name {
			return node, true
		}
	}
	return nil, false
}

// Has reports whether there is a member of this name.
func (m Members) Has(name string) bool {
	_, ok := m.Get(name)
	return ok
}

// Single gives the only member, when there is exactly one.
func (m Members) Single() (name string, node any, ok bool) {
	for key, inner := range m.All() {
		if ok {
			return "", nil, false
		}
		name, node, ok = key, inner, true
	}
	return name, node, ok
}

// Len counts the members.
func (m Members) Len() int {
	count := 0
	for range m.All() {
		count++
	}
	return count
}

// Identity tells an object of a tree from every other one. Two Go objects may share
// their first members, so the length belongs to it.
type Identity struct {
	first *value.Member
	count int
}

// Identity gives that of the object the members are of, whatever is hidden.
func (m Members) Identity() Identity {
	if len(m.entries) == 0 {
		return Identity{}
	}
	return Identity{first: &m.entries[0], count: len(m.entries)}
}

// Get finds a member of an object; anything else has none.
func Get(node any, name string) (inner any, ok bool) {
	members, _ := MembersOf(node)
	return members.Get(name)
}

// ItemsOf gives the items of an array.
func ItemsOf(node any) (items []any, ok bool) {
	switch node := node.(type) {
	case []any:
		return node, true
	case value.List:
		return node, true
	case SetValue:
		return node, true
	}
	return nil, false
}

// TextOf gives a text. A record id is one.
func TextOf(node any) (text string, ok bool) {
	switch node := node.(type) {
	case string:
		return node, true
	case value.RecordID:
		return node.String(), true
	}
	return "", false
}
