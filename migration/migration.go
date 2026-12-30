// Package migration has the migrations of an application: numbered changes of its tables,
// indexes, rules, functions and validators that ship with the program.
//
//	first := migration.New("users", 1, "accounts of the shop",
//		ddl.CreateTable("users"),
//		ddl.CreateIndex("users", "by_email", ddl.Hash(query.Field("email"))),
//	)
//
// A program has all of them in one Set of package migrate, and its method Up applies what the
// database lacks at every start. This package only builds them, and needs no client for that.
//
// The database keeps a journal of what was applied. The operations Status, Plan and Apply are
// for a program that does it without that: Plan and Apply say from which state they start,
// and the server refuses them when the journal says otherwise. So such a program asks for the
// Status first, applies one migration, and asks again. What it does when a reply was lost is
// said at Apply.
//
// # A migration does not change
//
// The journal has the checksum of every migration, and a migration that was edited since
// no longer matches it. A mistake is repaired by a further migration. The checksum is
// computed here and never given.
//
// The same migration has the same checksum in every client of ShamirDB. But this module
// always writes what others may leave out: the tokenizer of a full-text index, the metric of
// a vector index and the language of a source. A migration of another client that was
// applied without one of these has another checksum here. It stays out of Plan, which does
// not need those that the database has, and out of a Set, see migrate.NewSet.
//
// # What a migration can do
//
// Its steps are operations of package ddl, in the order in which they take effect. The
// server applies none that would need Confirm. So DropTable, DropIndex, DropFunction and
// DropValidator are no steps, and New refuses CreateFunction and CreateValidator with
// Replace, Definer or SecretGrants. BindValidator is no step either, because nothing would
// look at the records that are there. All of these are sent on their own, and so are rules
// with OneOf, ForeignKey, Unique, Scalar or Compare.
//
// What a step makes must not be there yet, and what it renames must be. IfNotExists and
// IfExists do not help: the migration is refused all the same, with the code `exists` when
// it makes a table or an index that is there.
package migration

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/named/canonical"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// Step is an operation of package ddl that may stand in a migration. Those that the server
// applies in none are of another type, see the package comment.
type Step interface {
	query.Operation
	// MigrationStep is for the packages of this module.
	MigrationStep()
}

// Migration is one numbered change. It does not change itself, so several goroutines may
// use it.
type Migration struct {
	first form.First
	held  form.Hidden[body]
}

// body is a migration in its two forms. It is empty when nobody has made the migration.
type body struct {
	canonical.Migration
	// parts are the steps as they are sent.
	parts []any
}

// New makes a migration. The id is its own for ever, whatever is in it; the ordinal is its
// place among all migrations of the program, which begin with 1 and have no gaps; the name
// is for people.
func New(id string, ordinal uint64, name string, steps ...Step) Migration {
	var m Migration
	made := body{Migration: canonical.Migration{ID: id, Ordinal: ordinal, Name: name}}
	if strings.TrimSpace(id) == "" {
		m.first.Note(form.Refuse("a migration has no id"), "id")
	}
	m.first.Note(form.Text(id), "id")
	if ordinal == 0 {
		m.first.Note(form.Refuse("the first migration is 1"), "ordinal")
	}
	m.first.Note(form.Text(name), "name")
	for i, step := range steps {
		op, err := stepOf(step)
		m.first.Note(err, form.Item("step", i))
		if len(op) == 0 {
			continue
		}
		made.Steps = append(made.Steps, op)
		made.parts = append(made.parts, value.Object{{Name: "operation", Value: op[0].Name}, {Name: "payload", Value: op}})
	}
	m.held = form.Hide(made)
	return m
}

func stepOf(step Step) (value.Object, error) {
	if form.IsNil(step) {
		return nil, form.Refuse("the step is nil")
	}
	part := step.Operation()
	op, _ := part.Tree.(value.Object)
	for _, member := range op {
		gated := ""
		switch member.Name {
		case "hmac":
			// What needs it is refused before: these members stand in front of it.
			return nil, form.Refuse("a step takes no Confirm, and this one needs none: leave it out")
		case "replace":
			if on, _ := member.Value.(bool); on {
				gated = "Replace"
			}
		case "security":
			if member.Value == string(ddl.Definer) {
				gated = "Security(Definer)"
			}
		case "secret_grants":
			if names, _ := member.Value.([]any); len(names) > 0 {
				gated = "SecretGrants"
			}
		case "request_id":
			return nil, form.Refuse("a step takes no RequestID: Status tells what has become of a migration")
		}
		if gated != "" {
			return nil, form.Refuse("a step takes no %s: the server applies no migration with an operation that needs a confirmation, so send that one alone", gated)
		}
	}
	return op, part.Err
}

// DependsOn says that a function calls others. The plan of a migration that replaces one
// of them names the functions to look at.
func (m Migration) DependsOn(function string, others ...string) Migration {
	step, made := form.Quote("DependsOn", function), m.held.Get()
	m.first.Note(form.Name(strings.TrimSpace(function), "a function"), step)
	if slices.ContainsFunc(made.Dependencies, func(d canonical.Dependency) bool { return d.Function == function }) {
		m.first.Note(form.Refuse("the function is given twice: name all others in one call"), step)
	}
	for i, other := range others {
		m.first.Note(form.Name(strings.TrimSpace(other), "a function"), step)
		if slices.Contains(others[:i], other) {
			m.first.Note(form.Refuse("it names a function twice"), step)
		}
	}
	made.Dependencies = append(slices.Clip(made.Dependencies), canonical.Dependency{Function: function, On: slices.Clone(others)})
	m.held = form.Hide(made)
	return m
}

// ID is what New was given, empty when nobody has made the migration.
func (m Migration) ID() string { return m.held.Get().ID }

// Ordinal is the number of the migration, 0 when nobody has made it.
func (m Migration) Ordinal() uint64 { return m.held.Get().Ordinal }

// Format shows the id and how many steps there are, and none of their values.
func (m Migration) Format(state fmt.State, _ rune) {
	made := m.held.Get()
	form.Show(state, "migration.Migration", fmt.Sprintf("%s, %d steps", form.Quote("id", made.ID), len(made.Steps)))
}

// Checksum tells a migration from every other one, and from an edited one.
type Checksum [32]byte

// String gives the checksum in hexadecimal digits.
func (c Checksum) String() string { return hex.EncodeToString(c[:]) }

// Checksum gives what the journal of a database has for this migration. An error is a
// *query.Error: the first mistake in the migration.
//
// A migration with a rule that has OneOf, ForeignKey or Unique has the checksum that the
// servers of that time gave it. It is found in an old journal and cannot be applied any
// more.
func (m Migration) Checksum() (Checksum, error) {
	sum, err := m.sum()
	var mistake *form.Mistake
	switch {
	case errors.As(err, &mistake):
		return sum, &query.Error{Place: strings.Join(mistake.Steps, ": "), Reason: mistake.Reason}
	case err != nil:
		return sum, &query.Error{Reason: err.Error()}
	}
	return sum, nil
}

func (m Migration) sum() (Checksum, error) {
	encoding := canonical.Current
	if m.held.Get().IsOlder() {
		encoding = canonical.BeforeFieldIDs
	}
	return m.sumIn(encoding)
}

func (m Migration) sumIn(encoding canonical.Form) (Checksum, error) {
	switch {
	case m.first.Err != nil:
		return Checksum{}, m.first.Err
	case m.held.Get().ID == "":
		return Checksum{}, form.Refuse("the migration is empty: it is made by New")
	}
	sum, err := m.held.Get().Checksum(encoding)
	var wrong *canonical.StepError
	if errors.As(err, &wrong) {
		err = form.In(form.Refuse("%v", wrong.Err), form.Item("step", wrong.Step))
	}
	return sum, err
}

// submission is the migration as it is sent; applied says that the database has it.
func (m Migration) submission(applied bool) form.Part {
	sum, err := m.sum()
	if err == nil && !applied {
		_, err = m.sumIn(canonical.Current)
	}
	made := m.held.Get()
	var o form.Object
	o.Fail(err)
	o.Set("metadata", value.Object{
		{Name: "id", Value: made.ID},
		{Name: "ordinal", Value: made.Ordinal},
		{Name: "display_name", Value: made.Name},
		{Name: "canonical_version", Value: uint64(canonical.Version)},
	})
	if len(made.Dependencies) > 0 {
		dependencies := make([]any, len(made.Dependencies))
		for i, dependency := range made.Dependencies {
			others := make([]any, len(dependency.On))
			for j, other := range dependency.On {
				others[j] = other
			}
			dependencies[i] = value.Object{{Name: "function", Value: dependency.Function}, {Name: "depends_on", Value: others}}
		}
		o.Set("function_dependencies", dependencies)
	}
	steps := made.parts
	if steps == nil {
		steps = []any{}
	}
	o.Set("operations", steps)
	o.Set("checksum", sum[:])
	return o.Part()
}
