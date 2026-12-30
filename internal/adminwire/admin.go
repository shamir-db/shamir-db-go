// Package adminwire validates strict MessagePack trees for admin and schema DTOs.
//
// The package intentionally has no generated schema dependency. External wire
// types are delegated through Validate's nested callback.
package adminwire

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// Validate checks a named DTO against its strict numeric MessagePack shape.
// The nested callback validates wire types owned by other packages.
func Validate(name string, input any, nested func(string, any) error) error {
	var err error
	switch name {
	case "NumDto":
		err = numDto(input)
	case "FieldRuleDto":
		err = fieldRule(input, nested)
	case "ConstraintsDto":
		err = constraints(input, nested)
	case "CompareDto":
		err = compare(input, nested)
	case "ForeignKeyDto":
		err = foreignKey(input, nested)
	case "CreateIndexOp":
		err = createIndex(input, nested)
	case "DurabilityOverride":
		err = durability(input)
	case "SeedRepositoryLiveStatus":
		err = seedRepositoryStatus(input, nested)
	case "SeedCatalogueLiveStatus":
		err = seedStatus(input, nested)
	case "ListActivityReq":
		err = listActivity(input, nested)
	case "ListShapeStatsReq":
		err = listShapeStats(input)
	case "ResetShapeStatsReq":
		err = resetShapeStats(input)
	case "TransactionInfo":
		err = transactionInfo(input, nested)
	case "TransactionAbortReason":
		err = external(nested, "WireFaultCode", input)
	case "PushKind":
		err = enumNumber(name, input, 4)
	case "TransactionStatus":
		err = enumNumber(name, input, 2)
	case "InternerDelta":
		err = internerDelta(input)
	case "ActivityScope":
		err = enumNumber(name, input, 1)
	case "ActivityKind":
		err = enumNumber(name, input, 4)
	case "FkAction":
		err = enumNumber(name, input, 3)
	case "WalCommitTier", "RetentionOverflow", "ReplicationServe":
		err = enumNumber(name, input, 1)
	case "RequestEnvelope":
		err = requestEnvelope(input)
	case "ResponseEnvelope":
		err = responseEnvelope(input)
	case "ErrorEnvelope":
		err = errorEnvelope(input)
	case "PushEnvelope":
		err = pushEnvelope(input, nested)
	default:
		return fmt.Errorf("adminwire: unsupported type %q", name)
	}
	if err != nil {
		return fmt.Errorf("adminwire: %s: %w", name, err)
	}
	return nil
}

// Handles reports whether Validate implements the named DTO or associated enum.
func Handles(name string) bool {
	switch name {
	case "NumDto", "FieldRuleDto", "ConstraintsDto", "CompareDto", "ForeignKeyDto", "CreateIndexOp",
		"DurabilityOverride", "SeedRepositoryLiveStatus", "SeedCatalogueLiveStatus", "ListActivityReq", "ListShapeStatsReq",
		"ResetShapeStatsReq", "TransactionInfo", "TransactionAbortReason", "TransactionStatus", "InternerDelta", "ActivityScope",
		"ActivityKind", "FkAction", "PushKind", "WalCommitTier", "RetentionOverflow", "ReplicationServe",
		"RequestEnvelope", "ResponseEnvelope", "ErrorEnvelope", "PushEnvelope":
		return true
	default:
		return false
	}
}

type fieldValidator func(uint64, any) error

func object(input any, name string, max uint64, required []uint64, field fieldValidator) error {
	m, ok := input.(msgpack.Map)
	if !ok {
		return fmt.Errorf("%s must be a numeric map", name)
	}
	seen := make(map[uint64]bool, len(m))
	for _, entry := range m {
		id, ok := entry.Key.(uint64)
		if !ok {
			return fmt.Errorf("%s member id must be unsigned", name)
		}
		if seen[id] {
			return fmt.Errorf("%s duplicate member %d", name, id)
		}
		seen[id] = true
		if id > max {
			return fmt.Errorf("%s unknown member %d", name, id)
		}
		if err := field(id, entry.Value); err != nil {
			return fmt.Errorf("%s member %d: %w", name, id, err)
		}
	}
	for _, id := range required {
		if !seen[id] {
			return fmt.Errorf("%s missing required member %d", name, id)
		}
	}
	return nil
}

func asUint(input any, what string) (uint64, error) {
	v, ok := input.(uint64)
	if !ok {
		return 0, fmt.Errorf("%s must be an unsigned integer", what)
	}
	return v, nil
}
func uint32Value(input any, what string) error {
	v, err := asUint(input, what)
	if err != nil {
		return err
	}
	if v > 0xffffffff {
		return fmt.Errorf("%s exceeds u32", what)
	}
	return nil
}
func stringValue(input any, what string) error {
	if _, ok := input.(string); !ok {
		return fmt.Errorf("%s must be a string", what)
	}
	return nil
}
func boolValue(input any, what string) error {
	if _, ok := input.(bool); !ok {
		return fmt.Errorf("%s must be a bool", what)
	}
	return nil
}
func bytesValue(input any, what string) error {
	if _, ok := input.([]byte); !ok {
		return fmt.Errorf("%s must be a MessagePack bin", what)
	}
	return nil
}
func arrayValue(input any, what string) ([]any, error) {
	v, ok := input.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array", what)
	}
	return v, nil
}
func external(nested func(string, any) error, name string, input any) error {
	if nested == nil {
		return fmt.Errorf("nested validator required for %s", name)
	}
	if err := nested(name, input); err != nil {
		return fmt.Errorf("nested %s: %w", name, err)
	}
	return nil
}
func idPath(input any, nested func(string, any) error, one bool) error {
	path, err := arrayValue(input, "field path")
	if err != nil {
		return err
	}
	if len(path) == 0 {
		return fmt.Errorf("field path must not be empty")
	}
	if one && len(path) != 1 {
		return fmt.Errorf("field path must contain exactly one segment")
	}
	for i, id := range path {
		if err := external(nested, "FieldId", id); err != nil {
			return fmt.Errorf("path segment %d: %w", i, err)
		}
	}
	return nil
}
func enumNumber(name string, input any, max uint64) error {
	id, err := asUint(input, name)
	if err != nil {
		return err
	}
	if id > max {
		return fmt.Errorf("unknown variant %d", id)
	}
	return nil
}
func seedRepositoryStatus(input any, nested func(string, any) error) error {
	return object(input, "SeedRepositoryLiveStatus", 22, []uint64{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22,
	}, func(id uint64, v any) error {
		switch id {
		case 0, 1, 2, 3, 4:
			return stringValue(v, "repository status string")
		case 5, 6, 14, 15, 16, 21:
			return optional(v, func(x any) error { return stringValue(x, "repository status string") })
		case 7, 8:
			return optional(v, func(x any) error { return external(nested, "SeedLineageIdentity", x) })
		case 9, 10, 11, 12, 13, 18, 19, 20:
			return optional(v, func(x any) error { _, err := asUint(x, "repository status version"); return err })
		case 17:
			return optional(v, func(x any) error { return fixedBytes16(x, "source_lineage_id") })
		case 22:
			return enumNumber("SeedInstallationState", v, 2)
		}
		return nil
	})
}

func fixedBytes16(input any, what string) error {
	items, ok := input.([]any)
	if !ok || len(items) != 16 {
		return fmt.Errorf("%s must be a 16-item array", what)
	}
	for i, item := range items {
		n, ok := item.(uint64)
		if !ok || n > 255 {
			return fmt.Errorf("%s item %d must be u8", what, i)
		}
	}
	return nil
}

func optional(input any, check func(any) error) error {
	if input == nil {
		return nil
	}
	return check(input)
}
func tuple2(input any, first, second func(any) error, label string) error {
	items, err := arrayValue(input, label)
	if err != nil {
		return err
	}
	if len(items) != 2 {
		return fmt.Errorf("%s must have exactly two elements", label)
	}
	if err := first(items[0]); err != nil {
		return fmt.Errorf("%s[0]: %w", label, err)
	}
	return second(items[1])
}

func numDto(input any) error {
	m, ok := input.(msgpack.Map)
	if !ok || len(m) != 1 {
		return fmt.Errorf("must be a one-entry untagged enum map")
	}
	id, ok := m[0].Key.(uint64)
	if !ok {
		return fmt.Errorf("variant id must be unsigned")
	}
	switch id {
	case 0:
		if _, ok := m[0].Value.(int64); ok {
			return nil
		}
		if v, ok := m[0].Value.(uint64); ok && v <= (uint64(1)<<63)-1 {
			return nil
		}
		return fmt.Errorf("int payload must be an i64")
	case 1:
		switch m[0].Value.(type) {
		case float32, float64:
			return nil
		default:
			return fmt.Errorf("F64 payload must be a float")
		}
	default:
		return fmt.Errorf("unknown variant %d", id)
	}
}

func validStringOneOf(input any, label string, values ...string) error {
	if err := stringValue(input, label); err != nil {
		return err
	}
	v := input.(string)
	for _, allowed := range values {
		if v == allowed {
			return nil
		}
	}
	return fmt.Errorf("%s has unsupported value %q", label, v)
}
func listActivity(input any, nested func(string, any) error) error {
	return object(input, "ListActivityReq", 3, []uint64{0, 1}, func(id uint64, v any) error {
		switch id {
		case 0:
			return enumNumber("ActivityScope", v, 1)
		case 1:
			return enumNumber("ActivityKind", v, 4)
		case 2:
			return optional(v, func(x any) error { return uint32Value(x, "limit") })
		case 3:
			return optional(v, func(x any) error { return stringValue(x, "continuation") })
		}
		return nil
	})
}
func listShapeStats(input any) error {
	return object(input, "ListShapeStatsReq", 1, []uint64{0}, func(id uint64, v any) error {
		if id == 0 {
			return stringValue(v, "repo")
		}
		return optional(v, func(x any) error { return uint32Value(x, "limit") })
	})
}
func resetShapeStats(input any) error {
	return object(input, "ResetShapeStatsReq", 0, []uint64{0}, func(_ uint64, v any) error { return stringValue(v, "repo") })
}

func requestEnvelope(input any) error {
	v, err := arrayValue(input, "request envelope")
	if err != nil {
		return err
	}
	if len(v) != 4 {
		return fmt.Errorf("request envelope must have four elements")
	}
	role, err := asUint(v[0], "role")
	if err != nil || role != 0 {
		return fmt.Errorf("request envelope role must be 0")
	}
	if err = bytesValue(v[1], "session id"); err != nil {
		return err
	}
	if v[2] != nil {
		if err = uint32Value(v[2], "request id"); err != nil {
			return err
		}
	}
	return bytesValue(v[3], "request body")
}
func responseEnvelope(input any) error {
	v, err := arrayValue(input, "response envelope")
	if err != nil {
		return err
	}
	if len(v) != 3 {
		return fmt.Errorf("response envelope must have three elements")
	}
	role, err := asUint(v[0], "role")
	if err != nil || role != 1 {
		return fmt.Errorf("response envelope role must be 1")
	}
	if v[1] != nil {
		if err = uint32Value(v[1], "request id"); err != nil {
			return err
		}
	}
	return bytesValue(v[2], "response body")
}
func errorEnvelope(input any) error {
	v, err := arrayValue(input, "error envelope")
	if err != nil {
		return err
	}
	if len(v) != 3 {
		return fmt.Errorf("error envelope must have three elements")
	}
	role, err := asUint(v[0], "role")
	if err != nil || role != 2 {
		return fmt.Errorf("error envelope role must be 2")
	}
	if v[1] != nil {
		if err = uint32Value(v[1], "request id"); err != nil {
			return err
		}
	}
	return stringValue(v[2], "error text")
}
func pushEnvelope(input any, nested func(string, any) error) error {
	v, err := arrayValue(input, "push envelope")
	if err != nil {
		return err
	}
	if len(v) != 2 {
		return fmt.Errorf("push envelope must have two elements")
	}
	role, err := asUint(v[0], "role")
	if err != nil || role != 3 {
		return fmt.Errorf("push envelope role must be 3")
	}
	return pushPayload(v[1], nested)
}

func pushPayload(input any, nested func(string, any) error) error {
	values := make(map[uint64]any)
	err := object(input, "PushEnvelope", 4, []uint64{0, 1, 2}, func(id uint64, v any) error {
		values[id] = v
		switch id {
		case 0:
			return enumNumber("PushKind", v, 4)
		case 1, 2:
			_, err := asUint(v, "push integer")
			return err
		case 3:
			return optional(v, func(x any) error { return bytesValue(x, "push data") })
		case 4:
			return optional(v, func(x any) error { _, err := asUint(x, "gap_at"); return err })
		}
		return nil
	})
	if err != nil {
		return err
	}
	kind, _ := values[0].(uint64)
	data, hasData := values[3]
	gap, hasGap := values[4]
	switch kind {
	case 0:
		if !hasData || data == nil || (hasGap && gap != nil) {
			return fmt.Errorf("event push requires data and forbids gap_at")
		}
	case 1:
		if hasData && data != nil {
			return fmt.Errorf("gap push forbids data")
		}
	case 2, 3, 4:
		if (hasData && data != nil) || (hasGap && gap != nil) {
			return fmt.Errorf("push kind forbids data and gap_at")
		}
	default:
		return fmt.Errorf("unknown push kind %d", kind)
	}
	return nil
}
