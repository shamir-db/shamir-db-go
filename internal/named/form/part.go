// Package form makes the parts of a named request out of what a caller gives to the
// public builders. Those of every public package use it, so a Go value means the same in
// all of them, and a mistake is placed in the same words.
//
// A part is a tree of package tree that nobody changes any more: whatever the caller may
// still change, a map or a slice, is copied.
package form

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/value"
)

// Part is a part of a request, or the first mistake in it.
type Part struct {
	Tree any
	Err  error
}

// Mistake is what a caller has given wrong, and in which of the calls.
type Mistake struct {
	// Steps lead to it from the outermost call.
	Steps  []string
	Reason string
}

func (m *Mistake) Error() string {
	if len(m.Steps) == 0 {
		return m.Reason
	}
	return strings.Join(m.Steps, ": ") + ": " + m.Reason
}

// Refuse makes a mistake; In says where.
func Refuse(format string, args ...any) error {
	return &Mistake{Reason: fmt.Sprintf(format, args...)}
}

// In puts steps in front of a mistake. The mistake itself is not changed, because the
// part that has it may be used in several requests.
func In(err error, steps ...string) error {
	if err == nil {
		return nil
	}
	var inner *Mistake
	if !errors.As(err, &inner) {
		inner = &Mistake{Reason: err.Error()}
	}
	return &Mistake{Steps: append(slices.Clip(steps), inner.Steps...), Reason: inner.Reason}
}

// Object gathers the members of a part, in their order, and the first mistake in them.
type Object struct {
	members value.Object
	err     error
}

// Set adds a member whose value is right.
func (o *Object) Set(name string, tree any) {
	o.members = append(o.members, value.Member{Name: name, Value: tree})
}

// Put adds a member.
func (o *Object) Put(name string, part Part) {
	o.Fail(In(part.Err, name))
	o.Set(name, part.Tree)
}

// Fail remembers a mistake, if it is the first one.
func (o *Object) Fail(err error) {
	if o.err == nil {
		o.err = err
	}
}

// Part gives what was gathered.
func (o *Object) Part() Part {
	if o.err != nil {
		return Part{Err: o.err}
	}
	return Part{Tree: o.members}
}
