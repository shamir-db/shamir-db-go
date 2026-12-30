package canonical

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Version is the version of the form of a migration.
const Version = 1

// Form says how the rules of a table are written.
type Form uint8

const (
	// Current is the form of every new migration.
	Current Form = iota
	// BeforeFieldIDs is the form of the servers before the numeric wire. Only the journal
	// of an old migration has checksums of it.
	BeforeFieldIDs
)

// Migration is a migration as its author has written it.
type Migration struct {
	ID      string
	Ordinal uint64
	Name    string
	// Dependencies are the functions that others call.
	Dependencies []Dependency
	// Steps are its operations in their named form.
	Steps []value.Object
}

// Dependency are the functions that a function calls.
type Dependency struct {
	Function string
	On       []string
}

// StepError is a mistake in one step of a migration.
type StepError struct {
	Step int
	Err  error
}

func (e *StepError) Error() string { return fmt.Sprintf("step %d: %v", e.Step, e.Err) }

func (e *StepError) Unwrap() error { return e.Err }

// Bytes gives the bytes of a migration.
func (m Migration) Bytes(form Form) ([]byte, error) {
	var e encoder
	e.text(m.ID)
	e.uint64(m.Ordinal)
	e.text(m.Name)
	dependencies := slices.Clone(m.Dependencies)
	slices.SortFunc(dependencies, func(a, b Dependency) int { return strings.Compare(a.Function, b.Function) })
	e.count(len(dependencies))
	for _, dependency := range dependencies {
		e.text(dependency.Function)
		e.texts(slices.Sorted(slices.Values(dependency.On)))
	}
	e.count(len(m.Steps))
	for i, operation := range m.Steps {
		bytes, err := step(operation, form)
		if err != nil {
			return nil, &StepError{Step: i, Err: err}
		}
		e.data(bytes)
	}
	return e.bytes, nil
}

const migrationDomain = "shamir-db schema migration\x00"

// Checksum gives the checksum of a migration.
func (m Migration) Checksum(form Form) ([32]byte, error) {
	bytes, err := m.Bytes(form)
	if err != nil {
		return [32]byte{}, err
	}
	hashed := binary.BigEndian.AppendUint16([]byte(migrationDomain), Version)
	return sha256.Sum256(append(hashed, bytes...)), nil
}

// IsOlder reports whether a migration can only have been applied before field ids: it has
// a rule that has no form since.
func (m Migration) IsOlder() bool { return slices.ContainsFunc(m.Steps, hasOlderRule) }

func hasOlderRule(step value.Object) bool {
	var rules []any
	switch node, _ := tree.Get(step, "schema"); {
	case node != nil:
		rules, _ = node.([]any)
	default:
		rule, _ := tree.Get(step, "rule")
		rules = []any{rule}
	}
	return slices.ContainsFunc(rules, func(rule any) bool {
		return slices.ContainsFunc([]string{"one_of", "foreign_key", "unique"}, func(name string) bool {
			_, given := tree.Get(rule, name)
			return given
		})
	})
}
