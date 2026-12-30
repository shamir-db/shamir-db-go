package writewire

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/value"
)

func validateWriteType(name string, input any, nested func(string, any) error, depth int) error {
	external := func(typ string) func(any) error { return checkExternal(typ, nested) }
	optional := func(check func(any) error) func(any) error { return checkOptional(check) }
	tableRef := external("TableRef")
	writeDVal := func(v any) error {
		if err := external("DVal")(v); err != nil {
			return err
		}
		return rejectContextualExtensions(v, 0)
	}
	var rules map[uint64]fieldRule
	var reserved map[uint64]bool
	switch name {
	case "InsertOp":
		rules = map[uint64]fieldRule{
			0: {name: "insert_into", required: true, check: tableRef},
			2: {name: "records_idmsgpack", check: func(v any) error {
				items, err := checkArray(v)
				if err != nil {
					return err
				}
				for i, item := range items {
					if err := checkBin(item); err != nil {
						return fmt.Errorf("record %d: %w", i, err)
					}
					decoded, err := msgpack.Decode(item.([]byte))
					if err != nil {
						return fmt.Errorf("record %d: invalid embedded MessagePack: %w", i, err)
					}
					if _, ok := decoded.(msgpack.Map); !ok {
						return fmt.Errorf("record %d: embedded MessagePack must be a map", i)
					}
					if _, err := value.DocumentFromWire(decoded); err != nil {
						return fmt.Errorf("record %d: invalid document map: %w", i, err)
					}
				}
				return nil
			}},
			3: {name: "select", check: optional(func(v any) error { return validateWriteType("InsertSelect", v, nested, depth+1) })},
			4: {name: "on_conflict", check: optional(func(v any) error { return validateWriteType("InsertConflict", v, nested, depth+1) })},
		}
		reserved = map[uint64]bool{1: true}
	case "UpdateOp":
		rules = map[uint64]fieldRule{
			0: {name: "update", required: true, check: tableRef},
			1: {name: "where", check: optional(external("Filter"))},
			2: {name: "set", required: true, check: writeDVal},
			3: {name: "select", check: optional(func(v any) error { return validateWriteType("UpdateSelect", v, nested, depth+1) })},
			4: {name: "expected_version", check: optional(checkUint)},
		}
	case "SetOp":
		rules = map[uint64]fieldRule{
			0: {name: "set", required: true, check: tableRef},
			1: {name: "key", required: true, check: writeDVal},
			2: {name: "value", required: true, check: writeDVal},
		}
	case "DeleteOp":
		rules = map[uint64]fieldRule{
			0: {name: "delete_from", required: true, check: tableRef},
			1: {name: "where", required: true, check: external("Filter")},
			2: {name: "select", check: optional(func(v any) error { return validateWriteType("DeleteSelect", v, nested, depth+1) })},
			3: {name: "expected_version", check: optional(checkUint)},
		}
	case "InsertSelect", "DeleteSelect":
		rules = map[uint64]fieldRule{
			0: {name: "fields", check: optional(func(v any) error {
				items, err := checkArray(v)
				if err != nil {
					return err
				}
				for i, item := range items {
					if err := external("FieldTarget")(item); err != nil {
						return fmt.Errorf("field %d: %w", i, err)
					}
				}
				return nil
			})},
		}
	case "UpdateSelect":
		rules = map[uint64]fieldRule{
			0: {name: "return_mode", check: func(v any) error { return validateWriteType("UpdateReturnMode", v, nested, depth+1) }},
			1: {name: "fields", check: optional(func(v any) error {
				items, err := checkArray(v)
				if err != nil {
					return err
				}
				for i, item := range items {
					if err := external("FieldTarget")(item); err != nil {
						return fmt.Errorf("field %d: %w", i, err)
					}
				}
				return nil
			})},
		}
	case "UpdateReturnMode":
		id, ok := input.(uint64)
		if !ok || id > 2 {
			return fmt.Errorf("writewire: UpdateReturnMode must be unsigned id 0..2")
		}
		return nil
	case "ConflictAction":
		if id, ok := input.(uint64); ok && id == 0 {
			return nil
		}
		return fmt.Errorf("writewire: ConflictAction must be unsigned id 0")
	case "InsertConflict":
		targets := func(v any) error {
			items, err := checkArray(v)
			if err != nil {
				return err
			}
			if len(items) == 0 {
				return fmt.Errorf("target must not be empty")
			}
			seen := make(map[string]struct{}, len(items))
			for i, item := range items {
				if err := checkNested("IdPath", item, nested); err != nil {
					return fmt.Errorf("target %d: %w", i, err)
				}
				path, pathErr := checkArray(item)
				if pathErr != nil || len(path) != 1 {
					return fmt.Errorf("target %d must be a one-segment IdPath", i)
				}
				fieldID, ok := path[0].(uint64)
				if !ok || fieldID == 0 {
					return fmt.Errorf("target %d field id must be nonzero unsigned", i)
				}
				key := fmt.Sprintf("%T:%v", item, item)
				if _, duplicate := seen[key]; duplicate {
					return fmt.Errorf("duplicate target path")
				}
				seen[key] = struct{}{}
			}
			return nil
		}
		rules = map[uint64]fieldRule{
			0: {name: "target", required: true, check: targets},
			1: {name: "action", required: true, check: func(v any) error { return validateWriteType("ConflictAction", v, nested, depth+1) }},
		}
	default:
		return fmt.Errorf("writewire: no write validator for %q", name)
	}
	_, err := fields(input, name, rules, reserved)
	return err
}

func rejectContextualExtensions(input any, depth int) error {
	if depth > 256 {
		return fmt.Errorf("writewire: DVal nesting limit exceeded")
	}
	switch value := input.(type) {
	case msgpack.Ext:
		if value.Type == 1 || value.Type == 2 {
			return fmt.Errorf("writewire: contextual DVal extension type %d is not allowed in write operations", value.Type)
		}
	case []any:
		for i, item := range value {
			if err := rejectContextualExtensions(item, depth+1); err != nil {
				return fmt.Errorf("array item %d: %w", i, err)
			}
		}
	case msgpack.Map:
		for i, entry := range value {
			if err := rejectContextualExtensions(entry.Key, depth+1); err != nil {
				return fmt.Errorf("map key %d: %w", i, err)
			}
			if err := rejectContextualExtensions(entry.Value, depth+1); err != nil {
				return fmt.Errorf("map value %d: %w", i, err)
			}
		}
	}
	return nil
}

func validateForEach(input any, nested func(string, any) error, depth int) error {
	rules := map[uint64]fieldRule{
		0: {name: "over", required: true, check: checkExternal("FilterValue", nested)},
		1: {name: "bind_row", required: true, check: checkUint},
		2: {name: "for_each", required: true, check: func(v any) error { return validateBatchRequest(v, nested, depth+1, true) }},
	}
	_, err := fields(input, "ForEachOp", rules, nil)
	return err
}

func validateSubscribeGrant(input any, nested func(string, any) error, depth int) error {
	rules := map[uint64]fieldRule{
		0: {name: "subscription_grant", required: true, check: checkBool},
		1: {name: "sources_count", required: true, check: checkUint},
		2: {name: "sub", check: checkUint},
		3: {name: "error", check: checkExternal("WireFault", nested)},
	}
	values, err := fields(input, "SubscribeGrant", rules, nil)
	if err != nil {
		return err
	}
	marker := values[0].(bool)
	if !marker {
		return fmt.Errorf("writewire: SubscribeGrant marker must be true")
	}
	if value, ok := values[2]; ok && value == nil {
		return fmt.Errorf("writewire: SubscribeGrant.sub must not be nil when present")
	}
	if value, ok := values[3]; ok && value == nil {
		return fmt.Errorf("writewire: SubscribeGrant.error must not be nil when present")
	}
	_, hasSub := values[2]
	_, hasError := values[3]
	if hasSub == hasError {
		return fmt.Errorf("writewire: SubscribeGrant must contain exactly one of sub or error")
	}
	return nil
}

func validateUnsubscribeGrant(input any) error {
	rules := map[uint64]fieldRule{
		0: {name: "unsubscribe_grant", required: true, check: checkBool},
		1: {name: "sub_id", required: true, check: checkUint},
	}
	values, err := fields(input, "UnsubscribeGrant", rules, nil)
	if err != nil {
		return err
	}
	if !values[0].(bool) {
		return fmt.Errorf("writewire: UnsubscribeGrant marker must be true")
	}
	return nil
}

// validateGrantUnion validates the slot-qualified result-value enum's exact tags.
func validateGrantUnion(input any, nested func(string, any) error) error {
	entries, ok := input.(msgpack.Map)
	if !ok || len(entries) != 1 {
		return fmt.Errorf("writewire: SubscriptionResultValue must be a one-entry map")
	}
	id, ok := entries[0].Key.(uint64)
	if !ok {
		return fmt.Errorf("writewire: grant tag must be unsigned")
	}
	switch id {
	case 9:
		return validateSubscribeGrant(entries[0].Value, nested, 0)
	case 10:
		return validateUnsubscribeGrant(entries[0].Value)
	default:
		return fmt.Errorf("writewire: unknown grant tag %d", id)
	}
}
