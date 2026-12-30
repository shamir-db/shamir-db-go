package form

import (
	"fmt"
	"reflect"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
)

// First is the first mistake that was made in the steps of a builder. A builder has it as
// a field and not embedded, which would show its methods to the caller.
type First struct{ Err error }

// Note remembers a mistake, if there was none before.
func (f *First) Note(err error, steps ...string) {
	if f.Err == nil {
		f.Err = In(err, steps...)
	}
}

// mainRepo is the repository of a table that names none.
const mainRepo = "main"

// Table is a table in its repository.
type Table struct{ Repo, Name string }

// Table begins a builder with its table; call is the call that names it.
func (f *First) Table(name, call string) Table {
	f.Note(Name(name, "a table"), call)
	return Table{Name: name}
}

// InRepo is the table of this name in another repository.
func (f *First) InRepo(table Table, repo string) Table {
	f.Note(Name(repo, "a repository"), "Repo")
	table.Repo = repo
	return table
}

// Part is the name of a table in `main`, else [repository, table]. The zero Table is a
// mistake: that of a builder that nobody began.
func (table Table) Part() Part {
	switch {
	case table.Name == "":
		return Part{Err: Refuse("no table is named")}
	case table.Repo == "" || table.Repo == mainRepo:
		return Part{Tree: table.Name}
	}
	return Part{Tree: []any{table.Repo, table.Name}}
}

func (table Table) String() string {
	if table.Repo == "" || table.Repo == mainRepo {
		return tree.Quote(table.Name)
	}
	return tree.Quote(table.Repo) + ", " + tree.Quote(table.Name)
}

// Apply changes settings by the options of a call; nil is none.
func Apply[Settings any, Option ~func(*Settings)](settings *Settings, options []Option) {
	for _, option := range options {
		if option != nil {
			option(settings)
		}
	}
}

// IsNil reports whether an interface holds nothing that a method could be called on: nil,
// or a nil pointer to a builder.
func IsNil(given any) bool {
	held := reflect.ValueOf(given)
	return !held.IsValid() || held.Kind() == reflect.Pointer && held.IsNil()
}

// Show writes a builder for a log: its type and what it is about. Its values may be
// secrets, so they are not shown, whatever the verb is.
func Show(state fmt.State, name, about string) {
	_, _ = fmt.Fprintf(state, "%s{%s}", name, about)
}
