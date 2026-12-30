package wire

import (
	"errors"
	"fmt"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/receipt"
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

// knownFaultCode reports whether code is declared by the generated wire schema.
func knownFaultCode(code uint64) bool {
	faultCodes, ok := tables["WireFaultCode"]
	if !ok {
		return false
	}
	_, ok = faultCodes.Variants[code]
	return ok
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

// canonicalReply removes unknown members from reply-only numeric structures.
// Validation runs after this normalization, so malformed known fields, reserved
// members, duplicate keys, and invalid variants remain visible to the validator.
func canonicalReply(typeName string, input any) (any, error) {
	return canonicalReplyValue(typeName, input, 0)
}

func canonicalReplyValue(typeName string, input any, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	if typeName == "QueryRecord" {
		return canonicalQueryRecord(input, depth+1)
	}
	if typeName == "TypedReplyDto" {
		return receipt.Canonical(input, func(nested string, value any) (any, error) {
			return canonicalReplyValue(nested, value, depth+1)
		})
	}
	if typeName == "WireFault" {
		return canonicalFaultReply(input, depth+1)
	}
	if typeName == "QueryValue" || typeName == "DVal" || typeName == "rmpv::Value" || typeName == "serde_bytes::ByteBuf" {
		return input, nil
	}
	s, exists := tables[typeName]
	if !exists {
		return input, nil
	}
	if _, ownerExists := tables[typeName]; ownerExists && s.Impl == "hand_written" && len(s.Fields) == 0 && len(s.Variants) == 0 {
		return input, nil
	}
	switch s.Kind {
	case "struct":
		return canonicalReplyFields(s.Fields, s.Reserved, input, typeName, depth+1)
	case "enum":
		return canonicalReplyEnum(typeName, s, input, depth+1)
	case "newtype":
		m, ok := s.Fields[0]
		if !ok {
			return input, nil
		}
		return canonicalReplyMember(m, input, depth+1)
	default:
		return input, nil
	}
}

func canonicalQueryRecord(input any, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	entries, ok := input.(msgpack.Map)
	if !ok || len(entries) != 1 {
		return input, nil
	}
	tag, ok := entries[0].Key.(uint64)
	if !ok {
		return input, nil
	}
	switch tag {
	case 22, 23, 24:
		row, ok := entries[0].Value.(msgpack.Map)
		if !ok {
			return input, nil
		}
		counts := make(map[uint64]int, len(row))
		for _, entry := range row {
			if id, numeric := entry.Key.(uint64); numeric {
				counts[id]++
			}
		}
		out := make(msgpack.Map, 0, len(row))
		for _, entry := range row {
			id, numeric := entry.Key.(uint64)
			if numeric && id > 1 && counts[id] == 1 {
				continue
			}
			out = append(out, entry)
		}
		return msgpack.Map{{Key: tag, Value: out}}, nil
	default:
		return input, nil
	}
}

func canonicalFaultReply(input any, depth int) (any, error) {
	fault, ok := input.(msgpack.Map)
	if !ok {
		return input, nil
	}
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	s, ok := tables["WireFault"]
	if !ok {
		return input, nil
	}
	return canonicalReplyFields(s.Fields, s.Reserved, fault, "WireFault", depth)
}

func canonicalReplyFields(fields map[uint64]member, reserved map[uint64]bool, input any, path string, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	entries, ok := input.(msgpack.Map)
	if !ok {
		return input, nil
	}
	counts := make(map[uint64]int, len(entries))
	for _, entry := range entries {
		if id, numeric := entry.Key.(uint64); numeric {
			counts[id]++
		}
	}
	out := make(msgpack.Map, 0, len(entries))
	for _, entry := range entries {
		id, numeric := entry.Key.(uint64)
		if !numeric {
			out = append(out, entry)
			continue
		}
		field, known := fields[id]
		if !known {
			if reserved[id] || counts[id] > 1 {
				out = append(out, entry)
			}
			continue
		}
		value, err := canonicalReplyMember(field, entry.Value, depth+1)
		if err != nil {
			return nil, fmt.Errorf("wire: %s member %d: %w", path, id, err)
		}
		out = append(out, msgpack.Entry{Key: entry.Key, Value: value})
	}
	return out, nil
}

func canonicalReplyEnum(typeName string, s schema, input any, depth int) (any, error) {
	if _, bare := input.(uint64); bare {
		return input, nil
	}
	entries, ok := input.(msgpack.Map)
	if !ok || len(entries) != 1 {
		return input, nil
	}
	id, numeric := entries[0].Key.(uint64)
	if !numeric {
		return input, nil
	}
	variant, exists := s.Variants[id]
	if !exists || variant.Kind == "unit" {
		return input, nil
	}
	if typeName == "DbResponse" && id == 14 {
		fault, err := canonicalFaultReply(entries[0].Value, depth+1)
		if err != nil {
			return nil, err
		}
		return msgpack.Map{{Key: entries[0].Key, Value: fault}}, nil
	}
	payload, err := canonicalReplyMember(variant, entries[0].Value, depth+1)
	if err != nil {
		return nil, fmt.Errorf("wire: %s variant %d: %w", typeName, id, err)
	}
	return msgpack.Map{{Key: entries[0].Key, Value: payload}}, nil
}

func canonicalReplyMember(m member, input any, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	if input == nil {
		return input, nil
	}
	if m.Kind == "struct" {
		return canonicalReplyFields(m.Fields, nil, input, m.Name, depth+1)
	}
	if m.Kind == "newtype" {
		inner, ok := m.Fields[0]
		if !ok {
			return input, nil
		}
		return canonicalReplyMember(inner, input, depth+1)
	}
	if m.Kind == "tuple" {
		items, ok := input.([]any)
		if !ok {
			return input, nil
		}
		out := append([]any(nil), items...)
		for i := range out {
			field, exists := m.Fields[uint64(i)]
			if !exists {
				continue
			}
			value, err := canonicalReplyMember(field, out[i], depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	}

	typ := strings.TrimSpace(m.Type)
	if strings.HasPrefix(typ, "Option<") && strings.HasSuffix(typ, ">") {
		typ = strings.TrimSpace(typ[len("Option<") : len(typ)-1])
	}
	if inner, ok := unwrapGeneric(typ, "Box"); ok {
		return canonicalReplyType(inner, input, depth+1)
	}
	if inner, ok := unwrapGeneric(typ, "Vec"); ok {
		if strings.TrimSpace(inner) == "u8" {
			return input, nil
		}
		items, ok := input.([]any)
		if !ok {
			return input, nil
		}
		out := make([]any, len(items))
		for i, item := range items {
			value, err := canonicalReplyType(inner, item, depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: array item %d: %w", i, err)
			}
			out[i] = value
		}
		return out, nil
	}
	if inner, ok := unwrapGeneric(typ, "TSet"); ok {
		return canonicalReplyArray(inner, input, depth+1)
	}
	for _, mapName := range []string{"TMap", "BTreeMap", "HashMap"} {
		args, ok := genericArgs(typ, mapName)
		if !ok || len(args) != 2 {
			continue
		}
		entries, ok := input.(msgpack.Map)
		if !ok {
			return input, nil
		}
		out := make(msgpack.Map, len(entries))
		for i, entry := range entries {
			key, err := canonicalReplyType(args[0], entry.Key, depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: map key %d: %w", i, err)
			}
			value, err := canonicalReplyType(args[1], entry.Value, depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: map value %d: %w", i, err)
			}
			out[i] = msgpack.Entry{Key: key, Value: value}
		}
		return out, nil
	}
	if tuple, ok := tupleTypes(typ); ok {
		items, ok := input.([]any)
		if !ok || len(items) != len(tuple) {
			return input, nil
		}
		out := make([]any, len(items))
		for i, item := range items {
			value, err := canonicalReplyType(tuple[i], item, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	}
	return canonicalReplyType(typ, input, depth+1)
}

func canonicalReplyArray(typeName string, input any, depth int) (any, error) {
	items, ok := input.([]any)
	if !ok {
		return input, nil
	}
	out := make([]any, len(items))
	for i, item := range items {
		value, err := canonicalReplyType(typeName, item, depth+1)
		if err != nil {
			return nil, fmt.Errorf("wire: array item %d: %w", i, err)
		}
		out[i] = value
	}
	return out, nil
}

func canonicalReplyType(typeName string, input any, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	if tuple, ok := tupleTypes(strings.TrimSpace(typeName)); ok {
		items, isArray := input.([]any)
		if !isArray || len(items) != len(tuple) {
			return input, nil
		}
		out := make([]any, len(items))
		for i, item := range items {
			value, err := canonicalReplyType(tuple[i], item, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	}
	if strings.HasPrefix(typeName, "[") && strings.Contains(typeName, ";") {
		if bytes, ok := input.([]byte); ok {
			return bytes, nil
		}
		items, ok := input.([]any)
		if !ok {
			return input, nil
		}
		end := strings.LastIndex(typeName, "]")
		semi := strings.LastIndex(typeName[:end], ";")
		if end < 0 || semi < 0 {
			return input, nil
		}
		inner := strings.TrimSpace(typeName[1:semi])
		return canonicalReplyArray(inner, items, depth+1)
	}
	if typeName == "WireFault" {
		return canonicalFaultReply(input, depth+1)
	}
	name := resolveSchemaName(typeName)
	if name == "" {
		return input, nil
	}
	return canonicalReplyValue(name, input, depth+1)
}
