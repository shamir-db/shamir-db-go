package wire

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

const maxLeafFaults = 32

// FaultError is the fault of an error reply. A code that this module does not know is
// kept: whoever gets it can report it, and does not repeat a write whose outcome is not
// known.
type FaultError struct {
	Code uint64
	// Label names the code: `tx_conflict`, `unknown_fault(114)`.
	Label   string
	Unknown bool
	// WriteOutcomeUnknown: a write that was sent may be applied or not, so it must not
	// be repeated before somebody has looked.
	WriteOutcomeUnknown bool

	// Repo is the slot of the repository in the scope table of the request, Path a
	// field there. These and the others are nil when the fault does not say them.
	Repo *uint64
	Path []uint64
	// OpTrace are the slots of the operation, from the outermost body inwards.
	OpTrace        []uint64
	RowIndex       *uint64
	Column         *uint64
	IterationIndex *uint64
	GrammarMember  *uint64
	NumericLimit   *uint64
	// Faults are the reasons behind this one.
	Faults []*FaultError
}

func (e *FaultError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return e.Label
}

// InterpretFault reads the payload of an error reply. It gives a *FaultError, or the
// Refusal of a payload that is no fault.
func InterpretFault(payload any) error {
	c, err := load()
	if err != nil {
		return err
	}
	fault, err := walker{codec: c}.replyFault(payload, 1, false)
	if err != nil {
		return within(err, "WireFault")
	}
	return c.num.fault.errorOf(fault)
}

func (num *faultNumbers) errorOf(fault any) *FaultError {
	code, _ := memberOf(fault, num.code).(uint64)
	e := &FaultError{Code: code, Unknown: true, WriteOutcomeUnknown: true, Label: fmt.Sprintf("unknown_fault(%d)", code)}
	if variant := num.codes.VariantAt(code); variant != nil {
		e.Unknown, e.Label = false, labelOf(variant.Name)
		_, e.WriteOutcomeUnknown = unknownOutcomes[e.Label]
	}
	entries, _ := fault.(msgpack.Map)
	for _, entry := range entries {
		switch entry.Key {
		case num.repo:
			e.Repo = numberOf(entry.Value)
		case num.path:
			e.Path = numbersOf(entry.Value)
		case num.trace:
			e.OpTrace = numbersOf(entry.Value)
		case num.row:
			e.RowIndex = numberOf(entry.Value)
		case num.column:
			e.Column = numberOf(entry.Value)
		case num.iteration:
			e.IterationIndex = numberOf(entry.Value)
		case num.grammar:
			e.GrammarMember = numberOf(entry.Value)
		case num.limit:
			e.NumericLimit = numberOf(entry.Value)
		case num.faults:
			for _, leaf := range itemsOf(entry.Value) {
				e.Faults = append(e.Faults, num.errorOf(leaf))
			}
		}
	}
	return e
}

func numberOf(value any) *uint64 {
	number, ok := value.(uint64)
	if !ok {
		return nil
	}
	return &number
}

func numbersOf(value any) []uint64 {
	numbers := []uint64{}
	for _, item := range itemsOf(value) {
		number, _ := item.(uint64)
		numbers = append(numbers, number)
	}
	return numbers
}

// unknownOutcomes are the codes after which a write may be applied or not: the set
// UNKNOWN_OUTCOME_CODES of the TypeScript client, without the two that no server sends.
var unknownOutcomes = map[string]struct{}{
	"wal_outcome_unknown":                   {},
	"wal_durability":                        {},
	"schema_migration_in_doubt":             {},
	"internal":                              {},
	"timeout":                               {},
	"schema_migration_postcondition_failed": {},
}

// labelOf writes the name of a code as the server does: WalOutcomeUnknown is
// `wal_outcome_unknown`. One name is another word there.
func labelOf(name string) string {
	if name == "AlreadyExists" {
		return "exists"
	}
	var label strings.Builder
	for i, char := range name {
		if unicode.IsUpper(char) && i > 0 {
			label.WriteByte('_')
		}
		label.WriteRune(unicode.ToLower(char))
	}
	return label.String()
}

// faultNumbers are those of WireFault.
type faultNumbers struct {
	members schema.Members
	codes   *schema.Type

	code, repo, path, trace, row, column, iteration, grammar, limit, faults uint64

	ambiguousOutput, unknownScope uint64
}

func readFaultNumbers(find *schema.Finder) faultNumbers {
	const fault, code = "WireFault", "WireFaultCode"
	return faultNumbers{
		members: find.Type(fault).Members,
		codes:   find.Type(code),

		code:      find.Member(fault, "code"),
		repo:      find.Member(fault, "repo"),
		path:      find.Member(fault, "path"),
		trace:     find.Member(fault, "op_trace"),
		row:       find.Member(fault, "row_index"),
		column:    find.Member(fault, "column"),
		iteration: find.Member(fault, "iteration_index"),
		grammar:   find.Member(fault, "grammar_member"),
		limit:     find.Member(fault, "numeric_limit"),
		faults:    find.Member(fault, "faults"),

		ambiguousOutput: find.Variant(code, "AmbiguousOutput"),
		unknownScope:    find.Variant(code, "UnknownRepoScope"),
	}
}
