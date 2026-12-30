package wire

import (
	"errors"
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

const maxLeafFaults = 32

// FaultError is the interpreted error payload of DbResponse::Error. Unknown
// fault codes are preserved rather than rejected so clients can report them
// without accidentally retrying a write whose outcome is not known.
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

// validateFault validates a DbResponse::Error payload, after its outer variant
// discriminant has been removed. The error reply is forward-compatible: unknown
// numeric members and fault codes are accepted at both the root and leaf level.
func validateFault(payload any) error {
	return validateFaultValue(payload, false, 0)
}

// validateStrictFault validates a WireFault embedded in any other reply. Unlike
// DbResponse::Error, nested replies require a code and member set known here.
func validateStrictFault(payload any) error {
	return validateFaultValue(payload, true, 0)
}

func validateFaultValue(payload any, strict bool, depth int) error {
	fault, ok := payload.(msgpack.Map)
	if !ok {
		return fmt.Errorf("wire: fault must be a numeric map, got %T", payload)
	}

	futureCode := false
	if !strict {
		for _, entry := range fault {
			member, ok := entry.Key.(uint64)
			if !ok || member != 0 {
				continue
			}
			code, ok := entry.Value.(uint64)
			futureCode = ok && !knownFaultCode(code)
			break
		}
	}

	seen := make(map[uint64]struct{}, len(fault))
	var code uint64
	codePresent := false
	var repoPresent, repoNonNil bool
	var pathNonNil bool
	for _, entry := range fault {
		member, ok := entry.Key.(uint64)
		if !ok {
			return fmt.Errorf("wire: fault member key must be uint64, got %T", entry.Key)
		}
		if _, duplicate := seen[member]; duplicate {
			return fmt.Errorf("wire: duplicate fault member %d", member)
		}
		seen[member] = struct{}{}
		if member > 10 {
			if strict {
				return fmt.Errorf("wire: unknown nested fault member %d", member)
			}
			continue
		}
		if member == 1 {
			return errors.New("wire: reserved fault member 1")
		}
		if depth > 0 && member == 10 {
			return errors.New("wire: nested fault member 10 is forbidden")
		}
		if futureCode && member != 0 {
			continue
		}

		switch member {
		case 0:
			value, ok := entry.Value.(uint64)
			if !ok {
				return fmt.Errorf("wire: fault code must be uint64, got %T", entry.Value)
			}
			code, codePresent = value, true
		case 2:
			repoPresent, repoNonNil = true, entry.Value != nil
			if err := validateOptionalUint(entry.Value, "repo"); err != nil {
				return err
			}
		case 3:
			pathNonNil = entry.Value != nil
			if entry.Value != nil {
				path, ok := entry.Value.([]any)
				if !ok {
					return fmt.Errorf("wire: fault path must be an array or nil, got %T", entry.Value)
				}
				if len(path) == 0 {
					return errors.New("wire: fault path must not be empty")
				}
				for i, item := range path {
					id, ok := item.(uint64)
					if !ok || id == 0 {
						return fmt.Errorf("wire: fault path item %d must be a nonzero uint64", i)
					}
				}
			}
		case 4:
			if entry.Value != nil {
				trace, ok := entry.Value.([]any)
				if !ok {
					return fmt.Errorf("wire: fault op_trace must be an array or nil, got %T", entry.Value)
				}
				for i, item := range trace {
					if _, ok := item.(uint64); !ok {
						return fmt.Errorf("wire: fault op_trace item %d must be uint64", i)
					}
				}
			}
		case 5, 6, 7, 8, 9:
			if err := validateOptionalUint(entry.Value, faultMemberName(member)); err != nil {
				return err
			}
		case 10:
			children, ok := entry.Value.([]any)
			if !ok {
				return fmt.Errorf("wire: fault faults must be a non-empty array, got %T", entry.Value)
			}
			if len(children) == 0 || len(children) > maxLeafFaults {
				return fmt.Errorf("wire: invalid leaf fault count %d", len(children))
			}
			for i, child := range children {
				if err := validateFaultValue(child, strict, depth+1); err != nil {
					return fmt.Errorf("wire: nested fault %d: %w", i, err)
				}
			}
		}
	}
	if !codePresent {
		return errors.New("wire: fault is missing code member 0")
	}
	if strict && !knownFaultCode(code) {
		return fmt.Errorf("wire: unknown nested fault code %d", code)
	}
	if futureCode {
		return nil
	}
	if pathNonNil && (!repoPresent || !repoNonNil) {
		return errors.New("wire: fault path requires repo")
	}
	if knownFaultCode(code) {
		_, tracePresent := faultMemberPresent(fault, 4)
		_, columnPresent := faultMemberPresent(fault, 6)
		_, pathPresent := faultMemberPresent(fault, 3)
		if code == 13 && (!tracePresent || !columnPresent) {
			return errors.New("wire: ambiguous output requires op trace and column")
		}
		if code != 13 && columnPresent {
			return errors.New("wire: column is only valid for ambiguous output")
		}
		if code != 13 && code != 106 && tracePresent {
			return errors.New("wire: op trace is only valid where the fault names an operation")
		}
		if code == 13 && pathPresent {
			return errors.New("wire: ambiguous output has no field path")
		}
	}
	return nil
}

func faultMemberPresent(fault msgpack.Map, member uint64) (any, bool) {
	for _, entry := range fault {
		if key, ok := entry.Key.(uint64); ok && key == member {
			return entry.Value, entry.Value != nil
		}
	}
	return nil, false
}

func validateOptionalUint(value any, name string) error {
	if value == nil {
		return nil
	}
	if _, ok := value.(uint64); !ok {
		return fmt.Errorf("wire: fault %s must be uint64 or nil, got %T", name, value)
	}
	return nil
}

func faultMemberName(member uint64) string {
	switch member {
	case 5:
		return "row_index"
	case 6:
		return "column"
	case 7:
		return "iteration_index"
	case 8:
		return "grammar_member"
	case 9:
		return "numeric_limit"
	default:
		return "member"
	}
}

// knownFaultCode reports membership in the current stable numeric namespace.
func knownFaultCode(code uint64) bool {
	return code <= 111
}

// InterpretFault validates and interprets a DbResponse::Error payload. An
// unknown code is a concrete, non-retryable error with an uncertain write
// outcome; callers can inspect it through errors.As.
func InterpretFault(payload any) error {
	if err := validateFault(payload); err != nil {
		return err
	}
	fault := payload.(msgpack.Map)
	var code uint64
	for _, entry := range fault {
		if member, ok := entry.Key.(uint64); ok && member == 0 {
			code = entry.Value.(uint64)
			break
		}
	}
	unknown := !knownFaultCode(code)
	return &FaultError{
		Code:                code,
		Unknown:             unknown,
		Retryable:           false,
		WriteOutcomeUnknown: unknown,
	}
}
