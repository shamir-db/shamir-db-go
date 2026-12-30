// Package draft gathers the objects of a request step by step for the packages that build
// operations with many members of which most may be left out: ddl, admin and migration.
package draft

import (
	"fmt"
	"slices"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Confirmed stands where the tag of a confirmed operation belongs. The client replaces it
// by the tag of its session; over mcp-jack the server itself does.
const Confirmed = named.Confirmed

// Object is an operation, or a part of one. It is a value like the builder around it, so a
// step changes a copy.
type Object struct {
	// about is the public type of the builder. An operation has the call that makes it, and
	// the name that it was given there; a mistake begins with both.
	about, call, name string
	// isRepo: the name is that of a repository.
	isRepo bool
	// members are all that the object can have, in the order of the wire. One that was not
	// given is absent.
	members form.Hidden[value.Object]
	err     error
}

type absent struct{}

// Part begins a part of an operation, of this public type and with these members.
func Part(about string, members ...string) Object {
	all := make(value.Object, len(members))
	for i, name := range members {
		all[i] = value.Member{Name: name, Value: absent{}}
	}
	return Object{about: about, members: form.Hide(all)}
}

// Operation begins an operation that this call makes. The first member is the one that
// tells it from the others on the wire.
func Operation(about, call string, members ...string) Object {
	o := Part(about, members...)
	o.call = call
	return o
}

// Set gives a member a value that is right.
func (o Object) Set(name string, tree any) Object {
	if o.IsEmpty() {
		// Part says so.
		return o
	}
	all := slices.Clone(o.members.Get())
	at := slices.IndexFunc(all, func(member value.Member) bool { return member.Name == name })
	if at < 0 {
		return o.Note(form.Refuse("%s has no member %q", o.about, name))
	}
	all[at].Value = tree
	o.members = form.Hide(all)
	return o
}

// Put gives a member a value; steps say where a mistake in it was made.
func (o Object) Put(name string, part form.Part, steps ...string) Object {
	return o.Note(part.Err, steps...).Set(name, part.Tree)
}

// Named gives an operation the name of what it works on; what says what that is.
func (o Object) Named(member, name, what string) Object {
	o.name, o.isRepo = name, member == "repo"
	return o.Put(member, Name(name, what))
}

// Append adds the items of a list to a member; steps say where a mistake in them was made.
func (o Object) Append(name string, list form.Part, steps ...string) Object {
	o = o.Note(list.Err, steps...)
	items, _ := list.Tree.([]any)
	before, _ := o.Get(name).([]any)
	return o.Set(name, append(slices.Clip(before), items...))
}

// Get gives a member, or nil when it was not given.
func (o Object) Get(name string) any {
	node, _ := tree.Get(o.members.Get(), name)
	if node == any(absent{}) {
		return nil
	}
	return node
}

// Has reports whether a member was given.
func (o Object) Has(name string) bool { return o.Get(name) != nil }

// IsEmpty reports whether nobody has begun the object.
func (o Object) IsEmpty() bool { return o.members.IsEmpty() }

// Knows reports whether the object can have a member.
func (o Object) Knows(name string) bool {
	return slices.ContainsFunc(o.members.Get(), func(member value.Member) bool { return member.Name == name })
}

// Note remembers a mistake, if there was none before.
func (o Object) Note(err error, steps ...string) Object {
	if o.err == nil {
		o.err = form.In(err, steps...)
	}
	return o
}

// Part gives the members that were given.
func (o Object) Part() form.Part {
	switch {
	case o.err != nil && o.name != "":
		return form.Part{Err: form.In(o.err, form.Quote(o.call, o.name))}
	case o.err != nil && o.call != "":
		return form.Part{Err: form.In(o.err, o.call)}
	case o.err != nil:
		return form.Part{Err: o.err}
	case o.IsEmpty():
		return form.Part{Err: form.Refuse("it is empty: a variable of its type was never set")}
	}
	all := o.members.Get()
	given := make(value.Object, 0, len(all))
	for _, member := range all {
		if member.Value != any(absent{}) {
			given = append(given, member)
		}
	}
	return form.Part{Tree: given}
}

// Show writes the builder for a log: its type, the call that has made it and the name it is
// about. The other members may be secrets.
func (o Object) Show(state fmt.State) {
	if o.IsEmpty() {
		form.Show(state, "empty", "")
		return
	}
	about := o.call
	if o.name != "" {
		table := form.Table{Name: o.name}
		if !o.isRepo {
			table.Repo, _ = o.Get("repo").(string)
		}
		about += " " + table.String()
	}
	form.Show(state, o.about, about)
}
