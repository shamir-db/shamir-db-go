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
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Part is a part of a request, or the first mistake in it.
type Part struct {
	Tree any
	Err  error
}

// Hidden holds what no log may show. A struct of the program that has a builder in a field
// without a capital letter is printed by package fmt without the Format of the builder. Then
// fmt goes into all that it finds, with some verbs through a pointer too, and only of a
// function it shows no more than the address.
type Hidden[T any] struct{ get func() T }

// Hide makes a Hidden. Nobody changes the value any more.
func Hide[T any](held T) Hidden[T] { return Hidden[T]{func() T { return held }} }

// Get gives the value, or the zero value when nobody has set one.
func (h Hidden[T]) Get() (held T) {
	if h.get != nil {
		held = h.get()
	}
	return held
}

// IsEmpty reports whether nobody has set a value.
func (h Hidden[T]) IsEmpty() bool { return h.get == nil }

// Mistake is what a caller has given wrong, and in which of the calls.
type Mistake struct {
	// Steps lead to it from the outermost call. A word with a capital letter is the call
	// of that name, one without is a parameter; names of the caller are quoted.
	Steps []string
	// Reason may show a name of the caller and never a value.
	Reason string
	// isEndless: the steps repeat themselves, so only the first ones are kept.
	isEndless bool
}

// shownSteps are those that are kept of endless steps.
const shownSteps = 8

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
	all := append(slices.Clip(steps), inner.Steps...)
	if inner.isEndless && len(all) > shownSteps {
		all = append(all[:shownSteps:shownSteps], "...")
	}
	return &Mistake{Steps: all, Reason: inner.Reason, isEndless: inner.isEndless}
}

// Quote gives a name of the caller for a step of a mistake: `operation "adults"`. Only
// names are quoted, never values.
func Quote(what, name string) string { return what + " " + tree.Quote(name) }

// Text checks a text of the caller. It is not shown: it may be a secret.
func Text(text string) error {
	if !utf8.ValidString(text) {
		return Refuse("the text is not valid UTF-8")
	}
	return nil
}

// Name checks the name that a caller gives to something.
func Name(name, what string) error {
	switch {
	case name == "":
		return Refuse("%s has no name", what)
	case !utf8.ValidString(name):
		return Refuse("the name %s is not valid UTF-8", tree.Quote(name))
	}
	return nil
}

// Function checks the name of a function that the server works out. All of them have their
// folder in front, as example has, and a client cannot add one. The server takes any other
// name, and then a filter holds for no record or for every one. stored says what is done with
// a function that somebody has stored: it is none of these, whatever its name is.
func Function(name, example, stored string) error {
	if err := Name(name, "a function"); err != nil {
		return err
	}
	if folder, own, _ := strings.Cut(name, "/"); folder == "" || own == "" {
		return Refuse("the functions of the server itself have a folder, such as %s; a stored function %s", example, stored)
	}
	return nil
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

// Put adds a member; steps say where a mistake in it was made.
func (o *Object) Put(name string, part Part, steps ...string) {
	o.Fail(In(part.Err, steps...))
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
