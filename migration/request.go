package migration

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// protocolVersion is the version of the requests about migrations.
const protocolVersion = 1

// Op is an operation about the migrations of a database. None of them needs Confirm.
type Op struct{ made draft.Object }

// Format shows which operation it is, and none of the values.
func (op Op) Format(state fmt.State, _ rune) { op.made.Show(state) }

// Operation is for the packages of this module.
func (op Op) Operation() form.Part { return op.made.Part() }

// about begins an operation. The database is named by its identity, which stays when it is
// renamed, so that a request never meets another database of the same name.
func about(call, operation string, database value.RecordID, fill func(payload *form.Object)) Op {
	var payload form.Object
	payload.Set("protocol_version", uint64(protocolVersion))
	payload.Set("target", value.Object{{Name: "database_identity", Value: database}})
	if fill != nil {
		fill(&payload)
	}
	made := draft.Operation("migration.Op", call, "application_schema", "operation", "payload")
	return Op{made.Set("application_schema", true).Set("operation", operation).Put("payload", payload.Part())}
}

// Status tells which migrations a database has, and what has become of one that was
// interrupted. The reply also has the identity of the database, for a program that does
// not know it yet: with another one it says so and nothing else.
func Status(database value.RecordID) Op {
	return about("Status", "application_schema_status", database, nil)
}

// Head is the last migration that a database has.
type Head struct {
	given    bool
	id       string
	ordinal  uint64
	checksum Checksum
}

// NoneApplied is the head of a database without migrations.
func NoneApplied() Head { return Head{given: true} }

// LastApplied is the head that the reply to Status names.
func LastApplied(id string, ordinal uint64, checksum Checksum) Head {
	return Head{given: true, id: id, ordinal: ordinal, checksum: checksum}
}

// Format shows the id of the migration.
func (h Head) Format(state fmt.State, _ rune) {
	form.Show(state, "migration.Head", form.Quote("id", h.id))
}

func (h Head) part() form.Part {
	var o form.Object
	switch {
	case !h.given:
		o.Fail(form.Refuse("it is empty: it is made by NoneApplied or LastApplied"))
	case h.ordinal > 0:
		o.Put("migration_id", draft.Name(h.id, "the last migration"))
	case h.id != "":
		o.Fail(form.Refuse("the first migration is 1, not 0: NoneApplied is the head without one"))
	}
	o.Set("ordinal", h.ordinal)
	o.Set("checksum", h.checksum[:])
	return o.Part()
}

// Plan tells what the next migration would do, and does nothing. It gets the migrations of
// the program in their order, at least one that the database has not. Those that it has are
// compared with its journal, and any of them may be left out. The first other one comes right
// after the head and is planned, and behind it no number is left out.
func Plan(database value.RecordID, head Head, migrations ...Migration) Op {
	return about("Plan", "application_schema_plan", database, func(payload *form.Object) {
		payload.Put("expected_predecessor", head.part(), "head")
		if len(migrations) == 0 {
			payload.Fail(form.Refuse("there is no migration to plan"))
		}
		submissions := make([]any, len(migrations))
		ids := map[string]bool{}
		last := uint64(0)
		for i, m := range migrations {
			step := form.Item("migration", i)
			id, ordinal := m.held.Get().ID, m.held.Get().Ordinal
			part := m.submission(ordinal <= head.ordinal)
			payload.Fail(form.In(part.Err, step))
			submissions[i] = part.Tree
			// The database has everything up to the head, given or not.
			before := max(last, head.ordinal)
			switch {
			case i > 0 && ordinal <= last:
				payload.Fail(form.In(form.Refuse("it is number %d and stands behind number %d: they are given in their order", ordinal, last), step))
			case ordinal > head.ordinal && ordinal != before+1:
				payload.Fail(form.In(form.Refuse("it is number %d and follows number %d: the numbers have no gaps", ordinal, before), step))
			}
			if ids[id] {
				payload.Fail(form.In(form.Refuse("another one has the same id"), step))
			}
			ids[id], last = true, ordinal
		}
		if len(migrations) > 0 && last <= head.ordinal {
			payload.Fail(form.Refuse("the database has all of these migrations already, so there is nothing to plan"))
		}
		payload.Set("migrations", submissions)
	})
}

// Apply applies the migration that follows the head. The fence is the number that the
// reply to Status has: it changes with every attempt, so that of two programs only one
// applies the migration.
//
// Without a reply nobody knows how far the migration came, and Status tells. When it says
// that the migration is in doubt (`schema_migration_in_doubt`), the database refuses writes
// and other migrations, and the only way on is the same Apply again, which does what is
// left. When the database has the migration, the same Apply changes nothing and gives the
// result of the first one.
func Apply(database value.RecordID, head Head, fence uint64, next Migration) Op {
	return about("Apply", "apply_application_schema_migration", database, func(payload *form.Object) {
		payload.Put("expected_predecessor", head.part(), "head")
		payload.Set("expected_fence_generation", fence)
		payload.Put("migration", next.submission(false), "next")
		if ordinal := next.held.Get().Ordinal; ordinal != head.ordinal+1 {
			payload.Fail(form.In(form.Refuse("it is number %d and cannot follow number %d", ordinal, head.ordinal), "next"))
		}
	})
}

// A refusal of what only the server knows is placed in the words of the step.
func init() {
	migration := map[string]form.Word{
		"operations": {Item: "step", Members: map[string]form.Word{"payload": {Inside: form.InsideOperation}}},
	}
	form.Speak("application_schema", form.Vocabulary{Members: map[string]form.Word{
		"payload": {Members: map[string]form.Word{
			"migrations": {Item: "migration", Members: migration},
			"migration":  {Step: "next", Members: migration},
		}},
	}})
}
