// Package writewire validates strict numeric batch and write-family MessagePack trees.
//
// It depends only on internal/msgpack. Other wire families are delegated by name
// through the nested callback; duplicate numeric keys are never collapsed.
package writewire

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

const maxDepth = 256

// Handles reports whether Validate has a handwritten validator for name.
func Handles(name string) bool {
	switch name {
	case "BatchOp", "BatchRequest", "BatchResponse", "BatchLimits", "QueryEntry", "SubBatchOp", "ForEachOp",
		"TableRef", "InsertOp", "UpdateOp", "SetOp", "DeleteOp", "InsertSelect", "UpdateSelect",
		"DeleteSelect", "InsertConflict", "ConflictAction", "UpdateReturnMode", "SubscribeGrant",
		"UnsubscribeGrant", "SubscriptionResultValue", "InsertedRecord":
		return true
	default:
		return false
	}
}

// Validate strictly checks a decoded numeric tree. It requires nested to
// validate types owned by other wire families; malformed and unknown names fail.
func Validate(name string, input any, nested func(string, any) error) error {
	return validate(name, input, nested, 0)
}

func validate(name string, input any, nested func(string, any) error, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("writewire: nesting limit exceeded at %s", name)
	}
	switch name {
	case "BatchOp":
		return validateBatchOp(input, nested, depth+1)
	case "BatchRequest":
		return validateBatchRequest(input, nested, depth+1, false)
	case "BatchResponse":
		return validateBatchResponse(input, nested, depth+1)
	case "BatchLimits":
		return validateBatchLimits(input)
	case "QueryEntry":
		return validateQueryEntry(input, nested, depth+1)
	case "SubBatchOp":
		return validateSubBatch(input, nested, depth+1)
	case "ForEachOp":
		return validateForEach(input, nested, depth+1)
	case "SubscriptionResultValue":
		return validateGrantUnion(input, nested)
	case "TableRef":
		return validateTableRef(input)
	case "InsertOp", "UpdateOp", "SetOp", "DeleteOp", "InsertSelect", "UpdateSelect", "DeleteSelect", "InsertConflict", "ConflictAction", "UpdateReturnMode":
		return validateWriteType(name, input, nested, depth+1)
	case "SubscribeGrant":
		return validateSubscribeGrant(input, nested, depth+1)
	case "UnsubscribeGrant":
		return validateUnsubscribeGrant(input)
	case "InsertedRecord":
		return fmt.Errorf("writewire: InsertedRecord has no numeric wire representation")
	default:
		return fmt.Errorf("writewire: no validator for %q", name)
	}
}

type fieldRule struct {
	name     string
	required bool
	check    func(any) error
}

// fields checks numeric identifiers, duplicate fields, reserved IDs and values.
func fields(input any, label string, rules map[uint64]fieldRule, reserved map[uint64]bool) (map[uint64]any, error) {
	entries, ok := input.(msgpack.Map)
	if !ok {
		return nil, fmt.Errorf("writewire: %s must be a numeric map, got %T", label, input)
	}
	values := make(map[uint64]any, len(entries))
	for _, entry := range entries {
		id, ok := entry.Key.(uint64)
		if !ok {
			return nil, fmt.Errorf("writewire: %s field key must be unsigned", label)
		}
		if _, duplicate := values[id]; duplicate {
			return nil, fmt.Errorf("writewire: duplicate %s field %d", label, id)
		}
		rule, known := rules[id]
		if !known {
			if reserved[id] {
				return nil, fmt.Errorf("writewire: %s field %d is reserved", label, id)
			}
			return nil, fmt.Errorf("writewire: unknown %s field %d", label, id)
		}
		if rule.check != nil {
			if err := rule.check(entry.Value); err != nil {
				return nil, fmt.Errorf("writewire: %s.%s: %w", label, rule.name, err)
			}
		}
		values[id] = entry.Value
	}
	for id, rule := range rules {
		if rule.required {
			if _, present := values[id]; !present {
				return nil, fmt.Errorf("writewire: %s missing required field %d (%s)", label, id, rule.name)
			}
		}
	}
	return values, nil
}

func checkUint(v any) error {
	if _, ok := v.(uint64); !ok {
		return fmt.Errorf("expected unsigned integer, got %T", v)
	}
	return nil
}
func checkBool(v any) error {
	if _, ok := v.(bool); !ok {
		return fmt.Errorf("expected bool, got %T", v)
	}
	return nil
}
func checkString(v any) error {
	if _, ok := v.(string); !ok {
		return fmt.Errorf("expected string, got %T", v)
	}
	return nil
}
func checkBin(v any) error {
	if _, ok := v.([]byte); !ok {
		return fmt.Errorf("expected MessagePack bin, got %T", v)
	}
	return nil
}
func checkArray(v any) ([]any, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("expected array, got %T", v)
	}
	return items, nil
}
func checkNested(name string, v any, nested func(string, any) error) error {
	if nested == nil {
		return fmt.Errorf("nested validator required for %s", name)
	}
	if err := nested(name, v); err != nil {
		return fmt.Errorf("nested %s: %w", name, err)
	}
	return nil
}
func checkOptional(check func(any) error) func(any) error {
	return func(v any) error {
		if v == nil {
			return nil
		}
		return check(v)
	}
}
func checkStringArray(v any) error {
	items, err := checkArray(v)
	if err != nil {
		return err
	}
	for i, item := range items {
		if err := checkString(item); err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
	}
	return nil
}
func checkUintArray(v any) error {
	items, err := checkArray(v)
	if err != nil {
		return err
	}
	for i, item := range items {
		if err := checkUint(item); err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
	}
	return nil
}
func checkMap(input any, label string, keyCheck, valueCheck func(any) error) error {
	entries, ok := input.(msgpack.Map)
	if !ok {
		return fmt.Errorf("writewire: %s must be a map, got %T", label, input)
	}
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		if err := keyCheck(entry.Key); err != nil {
			return fmt.Errorf("writewire: %s key %d: %w", label, i, err)
		}
		key := fmt.Sprintf("%T:%v", entry.Key, entry.Key)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("writewire: duplicate %s key", label)
		}
		seen[key] = struct{}{}
		if err := valueCheck(entry.Value); err != nil {
			return fmt.Errorf("writewire: %s value %d: %w", label, i, err)
		}
	}
	return nil
}
func checkExternal(name string, nested func(string, any) error) func(any) error {
	return func(v any) error { return checkNested(name, v, nested) }
}
func checkedUsize(v any) error {
	n, ok := v.(uint64)
	if !ok {
		return fmt.Errorf("expected unsigned size, got %T", v)
	}
	if n > uint64(^uint(0)>>1) {
		return fmt.Errorf("size overflows int")
	}
	return nil
}
