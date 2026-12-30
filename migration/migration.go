// Package migration builds the migrations of an application: numbered changes of its
// tables, indexes, rules, functions and validators that ship with the program.
//
//	first := migration.New("users", 1, "accounts of the shop",
//		ddl.CreateTable("users"),
//		ddl.CreateIndex("users", "by_email", ddl.Hash(query.Field("email"))),
//	)
//
// The database keeps a journal of what was applied. Plan and Apply say from which state
// they start, and the server refuses them when the journal says otherwise. So a program
// asks for the Status first, applies one migration, and asks again; it does the same when
// a reply was lost, instead of sending Apply twice.
//
// # A migration does not change
//
// The journal has the checksum of every migration, and a migration that was edited since
// no longer matches it. A mistake is repaired by a further migration. The checksum is the
// same in every client of ShamirDB, so a program may take its migrations along from one
// language to another. It is computed here and never given.
//
// # What a migration can do
//
// Its steps are operations of package ddl, in the order in which they take effect. The
// server applies none that would need Confirm: DropTable, DropIndex, DropFunction,
// DropValidator, and CreateFunction or CreateValidator with Replace, Definer or
// SecretGrants. Those are sent on their own, and so are rules with OneOf, ForeignKey,
// Unique, Scalar or Compare.
package migration

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/canonical"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// Step is an operation of package ddl that may stand in a migration.
type Step interface {
	query.Operation
	// MigrationStep is for the packages of this module.
	MigrationStep()
}

// Migration is one numbered change. It does not change itself, so several goroutines may
// use it.
type Migration struct {
	first form.First
	body  canonical.Migration
	// parts are the steps as they are sent.
	parts []any
}

// New makes a migration. The id is its own for ever, whatever is in it; the ordinal is its
// place among all migrations of the program, which begin with 1 and have no gaps; the name
// is for people.
func New(id string, ordinal uint64, name string, steps ...Step) Migration {
	m := Migration{body: canonical.Migration{ID: id, Ordinal: ordinal, Name: name}}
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
		m.body.Steps = append(m.body.Steps, op)
		m.parts = append(m.parts, value.Object{{Name: "operation", Value: op[0].Name}, {Name: "payload", Value: op}})
	}
	return m
}

// builtIn are the functions of an index that the server knows without looking.
var builtIn = []any{"lower", "upper", "trim", "length"}

func stepOf(step Step) (value.Object, error) {
	if form.IsNil(step) {
		return nil, form.Refuse("the step is nil")
	}
	part := step.Operation()
	op, _ := part.Tree.(value.Object)
	for _, member := range op {
		switch {
		case member.Name == "hmac":
			return nil, form.Refuse("a step takes no Confirm: the server applies no migration with an operation that needs it, so send that one alone")
		case member.Name == "request_id":
			return nil, form.Refuse("a step takes no RequestID: Status tells what has become of a migration")
		case member.Name == "functional_op" && !slices.Contains(builtIn, member.Value):
			return nil, form.Refuse("the function of an index is one of lower, upper, trim and length in a migration")
		}
	}
	return op, part.Err
}

// DependsOn says that a function calls others. The plan of a migration that replaces one
// of them names the functions to look at.
func (m Migration) DependsOn(function string, others ...string) Migration {
	step := form.Quote("DependsOn", function)
	m.first.Note(form.Name(strings.TrimSpace(function), "a function"), step)
	if slices.ContainsFunc(m.body.Dependencies, func(d canonical.Dependency) bool { return d.Function == function }) {
		m.first.Note(form.Refuse("the function is given twice: name all others in one call"), step)
	}
	for i, other := range others {
		m.first.Note(form.Name(strings.TrimSpace(other), "a function"), step)
		if slices.Contains(others[:i], other) {
			m.first.Note(form.Refuse("it names a function twice"), step)
		}
	}
	m.body.Dependencies = append(slices.Clip(m.body.Dependencies), canonical.Dependency{Function: function, On: slices.Clone(others)})
	return m
}

// Format shows the id and how many steps there are, and none of their values.
func (m Migration) Format(state fmt.State, _ rune) {
	form.Show(state, "migration.Migration", fmt.Sprintf("%s, %d steps", form.Quote("id", m.body.ID), len(m.body.Steps)))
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
	if m.body.IsOlder() {
		encoding = canonical.BeforeFieldIDs
	}
	return m.sumIn(encoding)
}

func (m Migration) sumIn(encoding canonical.Form) (Checksum, error) {
	switch {
	case m.first.Err != nil:
		return Checksum{}, m.first.Err
	case m.body.ID == "":
		return Checksum{}, form.Refuse("the migration is empty: it is made by New")
	}
	sum, err := m.body.Checksum(encoding)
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
	var o form.Object
	o.Fail(err)
	o.Set("metadata", value.Object{
		{Name: "id", Value: m.body.ID},
		{Name: "ordinal", Value: m.body.Ordinal},
		{Name: "display_name", Value: m.body.Name},
		{Name: "canonical_version", Value: uint64(canonical.Version)},
	})
	if len(m.body.Dependencies) > 0 {
		dependencies := make([]any, len(m.body.Dependencies))
		for i, dependency := range m.body.Dependencies {
			others := make([]any, len(dependency.On))
			for j, other := range dependency.On {
				others[j] = other
			}
			dependencies[i] = value.Object{{Name: "function", Value: dependency.Function}, {Name: "depends_on", Value: others}}
		}
		o.Set("function_dependencies", dependencies)
	}
	steps := m.parts
	if steps == nil {
		steps = []any{}
	}
	o.Set("operations", steps)
	o.Set("checksum", sum[:])
	return o.Part()
}
