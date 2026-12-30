// Package subscription validates the independent numeric subscription wire roots.
package subscription

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/value"
)

var knownFaultCodeCheck func(uint64) bool

// SetKnownFaultCode installs the generated WireFaultCode membership check.
// Call it during package initialization before validating subscription data.
func SetKnownFaultCode(check func(uint64) bool) {
	knownFaultCodeCheck = check
}

// Validate strictly checks one decoded numeric wire tree for a subscription type.
// The input is normally the tree returned by msgpack.Decode; map entries remain
// ordered so duplicate member identifiers can be rejected rather than collapsed.
func Validate(typeName string, input any) error {
	var err error
	switch typeName {
	case "SubscriptionPush":
		err = validatePush(input)
	case "SubscriptionData":
		err = validateData(input)
	case "SubscriptionResultValue":
		err = validateResultValue(input)
	case "SubscribeGrant":
		err = validateSubscribeGrant(input)
	case "UnsubscribeGrant":
		err = validateUnsubscribeGrant(input)
	case "SubscriptionRecord":
		err = validateRecord(input, false)
	case "SubscriptionKeyRecord":
		err = validateRecord(input, true)
	case "ReactiveError":
		err = validateReactiveError(input)
	case "BatchResponse":
		err = validateBatchResponse(input)
	case "WireFault":
		err = validateWireFault(input, false)
	default:
		return fmt.Errorf("subscription: unsupported type %q", typeName)
	}
	if err != nil {
		return fmt.Errorf("subscription: %s: %w", typeName, err)
	}
	return nil
}

type fields map[uint64]any

func numericFields(input any, label string, allowed ...uint64) (fields, error) {
	m, ok := input.(msgpack.Map)
	if !ok {
		return nil, fmt.Errorf("%s must be a numeric-keyed map", label)
	}
	valid := make(map[uint64]bool, len(allowed))
	for _, id := range allowed {
		valid[id] = true
	}
	out := make(fields, len(m))
	for _, entry := range m {
		id, ok := entry.Key.(uint64)
		if !ok {
			return nil, fmt.Errorf("%s member key must be unsigned", label)
		}
		if !valid[id] {
			return nil, fmt.Errorf("%s has unknown member %d", label, id)
		}
		if _, duplicate := out[id]; duplicate {
			return nil, fmt.Errorf("%s has duplicate member %d", label, id)
		}
		out[id] = entry.Value
	}
	return out, nil
}

func required(f fields, id uint64, label string) (any, error) {
	v, ok := f[id]
	if !ok {
		return nil, fmt.Errorf("%s is missing member %d", label, id)
	}
	return v, nil
}

func unsigned(v any, label string) error {
	if _, ok := v.(uint64); !ok {
		return fmt.Errorf("%s must be an unsigned integer", label)
	}
	return nil
}

func union(input any, label string, allowed ...uint64) (uint64, any, error) {
	m, ok := input.(msgpack.Map)
	if !ok || len(m) != 1 {
		return 0, nil, fmt.Errorf("%s must be a one-entry numeric map", label)
	}
	id, ok := m[0].Key.(uint64)
	if !ok {
		return 0, nil, fmt.Errorf("%s tag must be unsigned", label)
	}
	for _, accepted := range allowed {
		if id == accepted {
			return id, m[0].Value, nil
		}
	}
	return 0, nil, fmt.Errorf("%s has unknown tag %d", label, id)
}

func validatePush(input any) error {
	f, err := numericFields(input, "push", 0, 1, 2, 3, 4)
	if err != nil {
		return err
	}
	kindValue, err := required(f, 0, "push")
	if err != nil {
		return err
	}
	if err := unsigned(kindValue, "push kind"); err != nil {
		return err
	}
	kind := kindValue.(uint64)
	for _, id := range []uint64{1, 2} {
		v, err := required(f, id, "push")
		if err != nil {
			return err
		}
		if err := unsigned(v, fmt.Sprintf("push member %d", id)); err != nil {
			return err
		}
	}
	data, hasData := f[3]
	gap, hasGap := f[4]
	if hasGap {
		if err := unsigned(gap, "push gap_at"); err != nil {
			return err
		}
	}
	switch kind {
	case 0:
		if !hasData || hasGap {
			return fmt.Errorf("event requires data and forbids gap_at")
		}
		if _, ok := data.([]byte); !ok {
			return fmt.Errorf("event data must be a MessagePack bin")
		}
	case 1:
		if hasData {
			return fmt.Errorf("gap forbids data")
		}
	case 2, 3, 4:
		if hasData || hasGap {
			return fmt.Errorf("control push forbids data and gap_at")
		}
	default:
		return fmt.Errorf("unknown push kind %d", kind)
	}
	return nil
}

func validateData(input any) error {
	tag, payload, err := union(input, "subscription data", 0, 1, 2, 3)
	if err != nil {
		return err
	}
	switch tag {
	case 0:
		return validateRecord(payload, false)
	case 1:
		return validateRecord(payload, true)
	case 2:
		return validateBatchResponse(payload)
	case 3:
		return validateReactiveError(payload)
	default:
		panic("union returned an unsupported subscription data tag")
	}
}

func validateRecord(input any, keyOnly bool) error {
	name := "SubscriptionRecord"
	maximum := uint64(6)
	if keyOnly {
		name = "SubscriptionKeyRecord"
		maximum = 5
	}
	allowed := make([]uint64, maximum+1)
	for i := range allowed {
		allowed[i] = uint64(i)
	}
	f, err := numericFields(input, name, allowed...)
	if err != nil {
		return err
	}
	for _, id := range []uint64{0, 1, 2} {
		if _, err := required(f, id, name); err != nil {
			return err
		}
	}
	if _, ok := f[0].(string); !ok {
		return fmt.Errorf("%s table must be a string", name)
	}
	if err := unsigned(f[1], name+" op"); err != nil {
		return err
	}
	if f[1].(uint64) > 1 {
		return fmt.Errorf("%s op must be 0 or 1", name)
	}
	if keyOnly {
		for _, id := range []uint64{3, 4} {
			if _, err := required(f, id, name); err != nil {
				return err
			}
			if err := unsigned(f[id], fmt.Sprintf("%s member %d", name, id)); err != nil {
				return err
			}
		}
		if _, hasIncarnation := f[5]; hasIncarnation {
			if err := incarnation(f[5], name); err != nil {
				return err
			}
		}
	} else {
		for _, id := range []uint64{4, 5} {
			if _, err := required(f, id, name); err != nil {
				return err
			}
			if err := unsigned(f[id], fmt.Sprintf("%s member %d", name, id)); err != nil {
				return err
			}
		}
		if value, present := f[3]; present {
			if err := literalDocument(value); err != nil {
				return fmt.Errorf("%s value: %w", name, err)
			}
		}
		if value, present := f[6]; present {
			if err := incarnation(value, name); err != nil {
				return err
			}
		}
		if f[1].(uint64) == 1 {
			if _, hasValue := f[3]; hasValue {
				return fmt.Errorf("delete record change must omit value")
			}
		}
	}
	if err := literalDocument(f[2]); err != nil {
		return fmt.Errorf("%s key: %w", name, err)
	}
	return nil
}

func incarnation(v any, name string) error {
	items, ok := v.([]any)
	if !ok || len(items) != 16 {
		return fmt.Errorf("%s incarnation must be a 16-byte array", name)
	}
	for _, item := range items {
		b, ok := item.(uint64)
		if !ok || b > 255 {
			return fmt.Errorf("%s incarnation entries must be bytes", name)
		}
	}
	return nil
}

func literalDocument(input any) error {
	if err := rejectExtensions(input, 0); err != nil {
		return err
	}
	if _, err := value.DocumentFromWire(input); err != nil {
		return fmt.Errorf("invalid literal DVal: %w", err)
	}
	return nil
}

func rejectExtensions(input any, depth int) error {
	if depth > 256 {
		return fmt.Errorf("DVal nesting limit exceeded")
	}
	switch v := input.(type) {
	case msgpack.Ext:
		return fmt.Errorf("DVal extension tag %d is not literal subscription data", v.Type)
	case []any:
		for _, item := range v {
			if err := rejectExtensions(item, depth+1); err != nil {
				return err
			}
		}
	case msgpack.Map:
		for _, entry := range v {
			if err := rejectExtensions(entry.Key, depth+1); err != nil {
				return err
			}
			if err := rejectExtensions(entry.Value, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateResultValue(input any) error {
	tag, payload, err := union(input, "subscription result value", 9, 10)
	if err != nil {
		return err
	}
	if tag == 9 {
		return validateSubscribeGrant(payload)
	}
	return validateUnsubscribeGrant(payload)
}

func validateSubscribeGrant(input any) error {
	f, err := numericFields(input, "SubscribeGrant", 0, 1, 2, 3)
	if err != nil {
		return err
	}
	marker, err := required(f, 0, "SubscribeGrant")
	if err != nil {
		return err
	}
	if marker != true {
		return fmt.Errorf("SubscribeGrant marker must be true")
	}
	count, err := required(f, 1, "SubscribeGrant")
	if err != nil {
		return err
	}
	if err := unsigned(count, "SubscribeGrant sources_count"); err != nil {
		return err
	}
	sub, hasSub := f[2]
	fault, hasFault := f[3]
	if hasSub == hasFault {
		return fmt.Errorf("SubscribeGrant requires exactly one of sub or error")
	}
	if hasSub {
		return unsigned(sub, "SubscribeGrant sub")
	}
	return validateWireFault(fault, false)
}

func validateUnsubscribeGrant(input any) error {
	f, err := numericFields(input, "UnsubscribeGrant", 0, 1)
	if err != nil {
		return err
	}
	marker, err := required(f, 0, "UnsubscribeGrant")
	if err != nil {
		return err
	}
	if marker != true {
		return fmt.Errorf("UnsubscribeGrant marker must be true")
	}
	sub, err := required(f, 1, "UnsubscribeGrant")
	if err != nil {
		return err
	}
	return unsigned(sub, "UnsubscribeGrant sub_id")
}

func validateReactiveError(input any) error {
	f, err := numericFields(input, "ReactiveError", 0)
	if err != nil {
		return err
	}
	fault, err := required(f, 0, "ReactiveError")
	if err != nil {
		return err
	}
	return validateWireFault(fault, false)
}

func validateWireFault(input any, nested bool) error {
	f, err := numericFields(input, "WireFault", 0, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	if err != nil {
		return err
	}
	code, err := required(f, 0, "WireFault")
	if err != nil {
		return err
	}
	if err := unsigned(code, "WireFault code"); err != nil {
		return err
	}
	if knownFaultCodeCheck == nil || !knownFaultCodeCheck(code.(uint64)) {
		return fmt.Errorf("WireFault code is unknown")
	}
	for _, id := range []uint64{2, 5, 6, 7, 8, 9} {
		if v, ok := f[id]; ok {
			if err := unsigned(v, fmt.Sprintf("WireFault member %d", id)); err != nil {
				return err
			}
		}
	}
	if v, ok := f[3]; ok {
		items, ok := v.([]any)
		if !ok {
			return fmt.Errorf("WireFault path must be an array")
		}
		if len(items) == 0 {
			return fmt.Errorf("WireFault path must not be empty")
		}
		for _, item := range items {
			field, ok := item.(uint64)
			if !ok || field == 0 {
				return fmt.Errorf("WireFault path items must be nonzero unsigned field ids")
			}
		}
		if _, hasRepo := f[2]; !hasRepo {
			return fmt.Errorf("WireFault path requires repo")
		}
	}
	if trace, ok := f[4]; ok {
		items, ok := trace.([]any)
		if !ok {
			return fmt.Errorf("WireFault op_trace must be an array")
		}
		if code.(uint64) != 13 && code.(uint64) != 106 {
			return fmt.Errorf("WireFault op_trace is not valid for this code")
		}
		for _, item := range items {
			if err := unsigned(item, "WireFault op_trace item"); err != nil {
				return err
			}
		}
	}
	if column, ok := f[6]; ok {
		if err := unsigned(column, "WireFault column"); err != nil {
			return err
		}
		if code.(uint64) != 13 {
			return fmt.Errorf("WireFault column is only valid for AmbiguousOutput")
		}
	}
	if code.(uint64) == 13 {
		if _, ok := f[4]; !ok {
			return fmt.Errorf("AmbiguousOutput requires op_trace")
		}
		if _, ok := f[6]; !ok {
			return fmt.Errorf("AmbiguousOutput requires column")
		}
		if _, ok := f[3]; ok {
			return fmt.Errorf("AmbiguousOutput forbids path")
		}
	}
	if children, ok := f[10]; ok {
		if nested {
			return fmt.Errorf("nested WireFault children are forbidden")
		}
		items, ok := children.([]any)
		if !ok || len(items) == 0 || len(items) > 32 {
			return fmt.Errorf("WireFault faults must contain 1..32 leaves")
		}
		for _, child := range items {
			if err := validateWireFault(child, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateBatchResponse(input any) error {
	f, err := numericFields(input, "BatchResponse", 0, 1, 2, 3, 4, 5)
	if err != nil {
		return err
	}
	for _, id := range []uint64{0, 1, 2, 4} {
		if _, err := required(f, id, "BatchResponse"); err != nil {
			return err
		}
	}
	if err := unsigned(f[0], "BatchResponse id"); err != nil {
		return err
	}
	if err := unsigned(f[4], "BatchResponse execution_time_us"); err != nil {
		return err
	}
	if _, err := required(f, 2, "BatchResponse"); err != nil {
		return err
	}
	if results, ok := f[1]; ok {
		if err := validateSlotMap(results, "BatchResponse results", true); err != nil {
			return err
		}
	}
	if err := validatePlan(f[2]); err != nil {
		return err
	}
	if provenance, ok := f[3]; ok {
		if err := validateProvenance(provenance); err != nil {
			return err
		}
	}
	if transaction, ok := f[5]; ok {
		if _, ok := transaction.(msgpack.Map); !ok {
			return fmt.Errorf("BatchResponse transaction must be a map")
		}
	}
	return nil
}

func validateSlotMap(input any, label string, resultValues bool) error {
	m, ok := input.(msgpack.Map)
	if !ok {
		return fmt.Errorf("%s must be a map", label)
	}
	seen := make(map[uint64]bool, len(m))
	for _, entry := range m {
		slot, ok := entry.Key.(uint64)
		if !ok {
			return fmt.Errorf("%s slot must be unsigned", label)
		}
		if seen[slot] {
			return fmt.Errorf("%s has duplicate slot %d", label, slot)
		}
		seen[slot] = true
		if resultValues {
			if err := validateQueryResult(entry.Value); err != nil {
				return fmt.Errorf("%s slot %d: %w", label, slot, err)
			}
		} else if err := validateSlotMap(entry.Value, label+" nested map", false); err != nil {
			return err
		}
	}
	return nil
}

func validatePlan(input any) error {
	plan, ok := input.([]any)
	if !ok {
		return fmt.Errorf("BatchResponse execution_plan must be an array")
	}
	for _, stage := range plan {
		items, ok := stage.([]any)
		if !ok {
			return fmt.Errorf("BatchResponse execution_plan stages must be arrays")
		}
		for _, slot := range items {
			if err := unsigned(slot, "BatchResponse execution-plan slot"); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateProvenance(input any) error {
	outer, ok := input.(msgpack.Map)
	if !ok {
		return fmt.Errorf("BatchResponse edge_provenance must be a map")
	}
	seenOuter := make(map[uint64]bool, len(outer))
	for _, entry := range outer {
		slot, ok := entry.Key.(uint64)
		if !ok {
			return fmt.Errorf("BatchResponse edge_provenance slot must be unsigned")
		}
		if seenOuter[slot] {
			return fmt.Errorf("BatchResponse edge_provenance has duplicate slot %d", slot)
		}
		seenOuter[slot] = true
		inner, ok := entry.Value.(msgpack.Map)
		if !ok {
			return fmt.Errorf("BatchResponse edge_provenance dependencies must be maps")
		}
		seenInner := make(map[uint64]bool, len(inner))
		for _, dependency := range inner {
			depSlot, ok := dependency.Key.(uint64)
			if !ok {
				return fmt.Errorf("BatchResponse edge dependency slot must be unsigned")
			}
			if seenInner[depSlot] {
				return fmt.Errorf("BatchResponse edge_provenance has duplicate dependency slot %d", depSlot)
			}
			seenInner[depSlot] = true
			kind, ok := dependency.Value.(string)
			if !ok || (kind != "explicit" && kind != "data_flow" && kind != "both") {
				return fmt.Errorf("BatchResponse edge kind is invalid")
			}
		}
	}
	return nil
}

func validateQueryResult(input any) error {
	f, err := numericFields(input, "QueryResult", 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	if err != nil {
		return err
	}
	records, ok := f[1].([]any)
	if !ok {
		return fmt.Errorf("QueryResult records must be an array")
	}
	for i, record := range records {
		if _, ok := record.(msgpack.Map); !ok {
			return fmt.Errorf("QueryResult record %d must be a map", i)
		}
	}
	if versions, ok := f[7]; ok {
		items, ok := versions.([]any)
		if !ok {
			return fmt.Errorf("QueryResult versions must be an array")
		}
		for _, version := range items {
			if err := unsigned(version, "QueryResult version"); err != nil {
				return err
			}
		}
	}
	if skipped, ok := f[6]; ok {
		if _, ok := skipped.(bool); !ok {
			return fmt.Errorf("QueryResult skipped must be boolean")
		}
	}
	return nil
}
