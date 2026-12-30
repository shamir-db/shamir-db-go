package wire

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/schema"
)

const maxLeafFaults = 32

// FaultError is the fault of an error reply. A code that this module does not know is
// kept: whoever gets it can report it, and does not repeat a write whose outcome is not
// known.
type FaultError struct {
	Code                uint64
	Unknown             bool
	Retryable           bool
	WriteOutcomeUnknown bool
}

func (e *FaultError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Unknown {
		return fmt.Sprintf("unknown_fault(%d)", e.Code)
	}
	return fmt.Sprintf("fault(%d)", e.Code)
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
	code, _ := memberOf(fault, c.num.fault.code).(uint64)
	unknown := c.num.fault.codes.VariantAt(code) == nil
	return &FaultError{Code: code, Unknown: unknown, WriteOutcomeUnknown: unknown}
}

func readFaultNumbers(find *schema.Finder) faultNumbers {
	const fault, code = "WireFault", "WireFaultCode"
	return faultNumbers{
		members: find.Type(fault).Members,
		codes:   find.Type(code),

		code:   find.Member(fault, "code"),
		repo:   find.Member(fault, "repo"),
		path:   find.Member(fault, "path"),
		trace:  find.Member(fault, "op_trace"),
		column: find.Member(fault, "column"),
		faults: find.Member(fault, "faults"),

		ambiguousOutput: find.Variant(code, "AmbiguousOutput"),
		unknownScope:    find.Variant(code, "UnknownRepoScope"),
	}
}
