package value

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

const maxConversionDepth = 256

// ToWire converts a public database value to the restricted MessagePack value
// tree used by the internal wire codec. Integers stay exact: nonnegative
// int64s use uint64 markers, uint64s remain unsigned, and a *big.Int is only a
// uint64 when it is above MaxInt64 and no greater than MaxUint64; other big
// integers use their exact decimal string form.
func ToWire(v any) (any, error) {
	return toWire(v, 0)
}

func toWire(v any, depth int) (any, error) {
	if depth > maxConversionDepth {
		return nil, errors.New("value: nesting limit exceeded")
	}
	switch x := v.(type) {
	case nil, bool, uint64, float32, float64, string:
		return x, nil
	case int64:
		if x >= 0 {
			return uint64(x), nil
		}
		return x, nil
	case []byte:
		return append([]byte(nil), x...), nil
	case Decimal:
		if _, err := ParseDecimal(string(x)); err != nil {
			return nil, err
		}
		return string(x), nil
	case RecordID:
		return x.String(), nil
	case big.Int:
		return toWire(&x, depth)
	case *big.Int:
		if x == nil {
			return nil, unsupported(v)
		}
		max := new(big.Int).SetUint64(math.MaxUint64)
		if x.Sign() > 0 && x.Cmp(big.NewInt(math.MaxInt64)) > 0 && x.Cmp(max) <= 0 {
			return x.Uint64(), nil
		}
		return x.String(), nil
	case List:
		return toWireSlice([]any(x), depth)
	case Set:
		return toWireSlice([]any(x), depth)
	case []any:
		return toWireSlice(x, depth)
	case FieldMap:
		entries := make(msgpack.Map, 0, len(x))
		ids := make([]uint64, 0, len(x))
		for id := range x {
			if id == 0 {
				return nil, errors.New("value: field id must be nonzero")
			}
			ids = append(ids, uint64(id))
		}
		slices.SortFunc(ids, cmp.Compare[uint64])
		for _, id := range ids {
			value, err := toWire(x[FieldID(id)], depth+1)
			if err != nil {
				return nil, fmt.Errorf("field %d: %w", id, err)
			}
			entries = append(entries, msgpack.Entry{Key: fieldIDWireKey(id), Value: value})
		}
		return entries, nil
	case map[FieldID]any:
		return toWire(FieldMap(x), depth)
	case map[string]any:
		entries := make(msgpack.Map, 0, len(x))
		keys := make([]string, 0, len(x))
		for key := range x {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			value, err := toWire(x[key], depth+1)
			if err != nil {
				return nil, fmt.Errorf("key %q: %w", key, err)
			}
			entries = append(entries, msgpack.Entry{Key: key, Value: value})
		}
		return entries, nil
	case msgpack.Map:
		entries := make(msgpack.Map, len(x))
		seen := make(map[string]struct{}, len(x))
		keyMode := ""
		for i, entry := range x {
			key, err := wireMapKey(entry.Key)
			if err != nil {
				return nil, err
			}
			mode := "string"
			if _, ok := key.([]byte); ok {
				mode = "field"
			}
			if keyMode != "" && keyMode != mode {
				return nil, errors.New("value: mixed string and field-id map keys")
			}
			keyMode = mode
			identity := mapKeyIdentity(key)
			if _, duplicate := seen[identity]; duplicate {
				return nil, errors.New("value: duplicate map key")
			}
			seen[identity] = struct{}{}
			value, err := toWire(entry.Value, depth+1)
			if err != nil {
				return nil, fmt.Errorf("map entry %d: %w", i, err)
			}
			entries[i] = msgpack.Entry{Key: key, Value: value}
		}
		return entries, nil
	default:
		return nil, unsupported(v)
	}
}

func toWireSlice(values []any, depth int) ([]any, error) {
	out := make([]any, len(values))
	for i, item := range values {
		wire, err := toWire(item, depth+1)
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		out[i] = wire
	}
	return out, nil
}

func wireMapKey(key any) (any, error) {
	switch x := key.(type) {
	case string:
		return x, nil
	case []byte:
		if _, err := fieldIDFromWireKey(x); err != nil {
			return nil, err
		}
		return append([]byte(nil), x...), nil
	default:
		return nil, fmt.Errorf("value: invalid map key type %T", key)
	}
}

func mapKeyIdentity(key any) string {
	switch value := key.(type) {
	case string:
		return "s" + value
	case []byte:
		return "b" + string(value)
	default:
		panic("wireMapKey returned an unsupported key")
	}
}

// FieldMap is represented by a Rust storage map with minimal-width little-endian
// binary InternerKey keys. The wire dictionary's numeric struct maps are not
// database value maps.
func fieldIDWireKey(id uint64) []byte {
	switch {
	case id <= math.MaxUint8:
		return []byte{byte(id)}
	case id <= math.MaxUint16:
		return []byte{byte(id), byte(id >> 8)}
	case id <= math.MaxUint32:
		return []byte{byte(id), byte(id >> 8), byte(id >> 16), byte(id >> 24)}
	default:
		return []byte{byte(id), byte(id >> 8), byte(id >> 16), byte(id >> 24), byte(id >> 32), byte(id >> 40), byte(id >> 48), byte(id >> 56)}
	}
}

func fieldIDFromWireKey(key []byte) (uint64, error) {
	if len(key) != 1 && len(key) != 2 && len(key) != 4 && len(key) != 8 {
		return 0, errors.New("value: field id bin key must have width 1, 2, 4, or 8")
	}
	var id uint64
	for i := len(key) - 1; i >= 0; i-- {
		id = id<<8 | uint64(key[i])
	}
	if id == 0 || !bytesEqual(key, fieldIDWireKey(id)) {
		return 0, errors.New("value: field id bin key is zero or noncanonical")
	}
	return id, nil
}

func bytesEqual(left, right []byte) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// ToWireWithSchema converts v to its MessagePack value and returns the schema
// required to reconstruct its exact public shape with FromWireWithSchema.
func ToWireWithSchema(v any) (wire any, schema WireSchema, err error) {
	schema, err = SchemaOf(v)
	if err != nil {
		return nil, WireSchema{}, err
	}
	wire, err = ToWire(v)
	if err != nil {
		return nil, WireSchema{}, err
	}
	return wire, schema, nil
}

// SchemaOf describes the exact public Go shape of v for schema-aware QueryValue
// reconstruction. It does not encode v; use the returned schema with
// FromWireWithSchema after decoding the MessagePack value.
func SchemaOf(v any) (WireSchema, error) {
	return schemaOf(v, 0)
}

func schemaOf(v any, depth int) (WireSchema, error) {
	if depth > maxConversionDepth {
		return WireSchema{}, errors.New("value: nesting limit exceeded")
	}
	leaf := func(kind WireKind) (WireSchema, error) {
		return WireSchema{Kind: kind}, nil
	}
	switch x := v.(type) {
	case nil:
		return leaf(WireNull)
	case bool:
		return leaf(WireBool)
	case int64:
		return leaf(WireInt64)
	case uint64:
		return leaf(WireUint64)
	case float32:
		return leaf(WireFloat32)
	case float64:
		return leaf(WireFloat64)
	case string:
		return leaf(WireString)
	case []byte:
		return leaf(WireBytes)
	case Decimal:
		if _, err := ParseDecimal(string(x)); err != nil {
			return WireSchema{}, err
		}
		return leaf(WireDecimal)
	case RecordID:
		return leaf(WireRecordID)
	case big.Int:
		return leaf(WireBigInt)
	case *big.Int:
		if x == nil {
			return WireSchema{}, unsupported(v)
		}
		return leaf(WireBigIntPointer)
	case List:
		return schemaOfSlice([]any(x), WireList, depth)
	case Set:
		return schemaOfSlice([]any(x), WireSet, depth)
	case []any:
		return schemaOfSlice(x, WireArray, depth)
	case FieldMap:
		return schemaOfFieldMap(x, WireFieldMap, depth)
	case map[FieldID]any:
		return schemaOfFieldMap(FieldMap(x), WireFieldIDMap, depth)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for key := range x {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		entries := make([]WireSchemaEntry, 0, len(keys))
		for _, key := range keys {
			child, err := schemaOf(x[key], depth+1)
			if err != nil {
				return WireSchema{}, fmt.Errorf("key %q: %w", key, err)
			}
			entries = append(entries, WireSchemaEntry{Key: key, Value: child})
		}
		return WireSchema{Kind: WireStringMap, Entries: entries}, nil
	case msgpack.Map:
		entries := make([]WireSchemaEntry, 0, len(x))
		seen := make(map[string]struct{}, len(x))
		keyMode := ""
		for i, entry := range x {
			key, err := wireMapKey(entry.Key)
			if err != nil {
				return WireSchema{}, err
			}
			mode := "string"
			if _, ok := key.([]byte); ok {
				mode = "field"
			}
			if keyMode != "" && keyMode != mode {
				return WireSchema{}, errors.New("value: mixed string and field-id map keys")
			}
			keyMode = mode
			identity := mapKeyIdentity(key)
			if _, duplicate := seen[identity]; duplicate {
				return WireSchema{}, errors.New("value: duplicate map key")
			}
			seen[identity] = struct{}{}
			child, err := schemaOf(entry.Value, depth+1)
			if err != nil {
				return WireSchema{}, fmt.Errorf("map entry %d: %w", i, err)
			}
			entries = append(entries, WireSchemaEntry{Key: key, Value: child})
		}
		return WireSchema{Kind: WireMessagePackMap, Entries: entries}, nil
	default:
		return WireSchema{}, unsupported(v)
	}
}

func schemaOfFieldMap(values map[FieldID]any, kind WireKind, depth int) (WireSchema, error) {
	ids := make([]uint64, 0, len(values))
	for id := range values {
		if id == 0 {
			return WireSchema{}, errors.New("value: field id must be nonzero")
		}
		ids = append(ids, uint64(id))
	}
	slices.SortFunc(ids, cmp.Compare[uint64])
	entries := make([]WireSchemaEntry, 0, len(ids))
	for _, id := range ids {
		child, err := schemaOf(values[FieldID(id)], depth+1)
		if err != nil {
			return WireSchema{}, fmt.Errorf("field %d: %w", id, err)
		}
		entries = append(entries, WireSchemaEntry{Key: fieldIDWireKey(id), Value: child})
	}
	return WireSchema{Kind: kind, Entries: entries}, nil
}

func schemaOfSlice(values []any, kind WireKind, depth int) (WireSchema, error) {
	elements := make([]WireSchema, len(values))
	for i, item := range values {
		child, err := schemaOf(item, depth+1)
		if err != nil {
			return WireSchema{}, fmt.Errorf("element %d: %w", i, err)
		}
		elements[i] = child
	}
	return WireSchema{Kind: kind, Elements: elements}, nil
}

// FromWireWithSchema reconstructs an untagged QueryValue using the schema of
// the original public value. This preserves distinctions that MessagePack
// cannot carry, including sets, Decimal, big integers, uint64, and RecordID,
// recursively through arrays and maps.
func FromWireWithSchema(wire any, schema WireSchema) (any, error) {
	return fromWireWithSchema(wire, schema, 0)
}

func fromWireWithSchema(wire any, schema WireSchema, depth int) (any, error) {
	if depth > maxConversionDepth {
		return nil, errors.New("value: nesting limit exceeded")
	}
	mismatch := func(want string) (any, error) {
		return nil, fmt.Errorf("value: schema %q requires %s, got %T", schema.Kind, want, wire)
	}
	switch schema.Kind {
	case WireNull:
		if wire != nil {
			return mismatch("nil")
		}
		return nil, nil
	case WireBool:
		value, ok := wire.(bool)
		if !ok {
			return mismatch("bool")
		}
		return value, nil
	case WireInt64:
		switch value := wire.(type) {
		case int64:
			return value, nil
		case uint64:
			if value <= math.MaxInt64 {
				return int64(value), nil
			}
		}
		return mismatch("int64")
	case WireUint64:
		value, ok := wire.(uint64)
		if !ok {
			return mismatch("uint64")
		}
		return value, nil
	case WireFloat32:
		value, ok := wire.(float32)
		if !ok {
			return mismatch("float32")
		}
		return value, nil
	case WireFloat64:
		value, ok := wire.(float64)
		if !ok {
			return mismatch("float64")
		}
		return value, nil
	case WireString:
		value, ok := wire.(string)
		if !ok {
			return mismatch("string")
		}
		return value, nil
	case WireBytes:
		value, ok := wire.([]byte)
		if !ok {
			return mismatch("bytes")
		}
		return append([]byte(nil), value...), nil
	case WireDecimal:
		return DecimalFromWire(wire)
	case WireBigInt, WireBigIntPointer:
		value, ok := wire.(string)
		integer := new(big.Int)
		if ok {
			if _, valid := integer.SetString(value, 10); !valid || integer.String() != value {
				return nil, fmt.Errorf("value: invalid decimal big integer %q", value)
			}
		} else if unsigned, ok := wire.(uint64); ok {
			integer.SetUint64(unsigned)
		} else {
			return mismatch("decimal string or uint64")
		}
		if schema.Kind == WireBigIntPointer {
			return integer, nil
		}
		return *integer, nil
	case WireRecordID:
		return RecordIDFromWire(wire)
	case WireList, WireSet, WireArray:
		values, ok := wire.([]any)
		if !ok {
			return mismatch("array")
		}
		if len(values) != len(schema.Elements) {
			return nil, fmt.Errorf("value: schema %q has %d elements, wire array has %d", schema.Kind, len(schema.Elements), len(values))
		}
		result := make([]any, len(values))
		for i, item := range values {
			decoded, err := fromWireWithSchema(item, schema.Elements[i], depth+1)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
			result[i] = decoded
		}
		switch schema.Kind {
		case WireList:
			return List(result), nil
		case WireSet:
			return Set(result), nil
		default:
			return result, nil
		}
	case WireStringMap, WireFieldMap, WireFieldIDMap, WireMessagePackMap:
		entries, ok := wire.(msgpack.Map)
		if !ok {
			return mismatch("map")
		}
		values, err := decodeMapWithSchema(entries, schema, depth)
		if err != nil {
			return nil, err
		}
		switch schema.Kind {
		case WireStringMap:
			result := make(map[string]any, len(entries))
			for _, entry := range entries {
				key, ok := entry.Key.(string)
				if !ok {
					return mismatch("string-keyed map")
				}
				result[key] = values[mapKeyIdentity(key)]
			}
			return result, nil
		case WireFieldMap:
			result := make(FieldMap, len(entries))
			for _, entry := range entries {
				key, ok := entry.Key.([]byte)
				if !ok {
					return mismatch("field-id-keyed map")
				}
				id, err := fieldIDFromWireKey(key)
				if err != nil {
					return nil, err
				}
				result[FieldID(id)] = values[mapKeyIdentity(key)]
			}
			return result, nil
		case WireFieldIDMap:
			result := make(map[FieldID]any, len(entries))
			for _, entry := range entries {
				key, ok := entry.Key.([]byte)
				if !ok {
					return mismatch("field-id-keyed map")
				}
				id, err := fieldIDFromWireKey(key)
				if err != nil {
					return nil, err
				}
				result[FieldID(id)] = values[mapKeyIdentity(key)]
			}
			return result, nil
		default:
			result := make(msgpack.Map, len(entries))
			for i, entry := range entries {
				key, err := wireMapKey(entry.Key)
				if err != nil {
					return nil, err
				}
				result[i] = msgpack.Entry{Key: key, Value: values[mapKeyIdentity(key)]}
			}
			return result, nil
		}
	default:
		return nil, fmt.Errorf("value: unsupported schema kind %q", schema.Kind)
	}
}

func decodeMapWithSchema(entries msgpack.Map, schema WireSchema, depth int) (map[string]any, error) {
	if len(entries) != len(schema.Entries) {
		return nil, fmt.Errorf("value: schema %q has %d entries, wire map has %d", schema.Kind, len(schema.Entries), len(entries))
	}
	children := make(map[string]WireSchema, len(schema.Entries))
	for _, entry := range schema.Entries {
		key, err := wireMapKey(entry.Key)
		if err != nil {
			return nil, fmt.Errorf("value: invalid schema map key: %w", err)
		}
		identity := mapKeyIdentity(key)
		if _, duplicate := children[identity]; duplicate {
			return nil, errors.New("value: duplicate schema map key")
		}
		children[identity] = entry.Value
	}
	values := make(map[string]any, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		key, err := wireMapKey(entry.Key)
		if err != nil {
			return nil, err
		}
		identity := mapKeyIdentity(key)
		if _, duplicate := seen[identity]; duplicate {
			return nil, errors.New("value: duplicate wire map key")
		}
		seen[identity] = struct{}{}
		child, exists := children[identity]
		if !exists {
			return nil, fmt.Errorf("value: schema %q has no entry for wire key %v", schema.Kind, key)
		}
		value, err := fromWireWithSchema(entry.Value, child, depth+1)
		if err != nil {
			return nil, fmt.Errorf("map key %v: %w", key, err)
		}
		values[identity] = value
	}
	return values, nil
}

// FromWire decodes the self-describing MessagePack representation of a
// QueryValue. Since arrays and strings do not distinguish sets, decimals, big
// integers, or record IDs, use FromWireWithSchema with the original value's
// SchemaOf result when exact public-type recovery is required.
func FromWire(v any) (any, error) {
	return fromWire(v, 0)
}

func fromWire(v any, depth int) (any, error) {
	if depth > maxConversionDepth {
		return nil, errors.New("value: nesting limit exceeded")
	}
	switch x := v.(type) {
	case nil, bool, float32, float64, string:
		return x, nil
	case int64:
		return x, nil
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), nil
		}
		return new(big.Int).SetUint64(x), nil
	case []byte:
		return append([]byte(nil), x...), nil
	case []any:
		values := make(List, len(x))
		for i, item := range x {
			value, err := fromWire(item, depth+1)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
			values[i] = value
		}
		return values, nil
	case msgpack.Map:
		return fromMap(x, depth)
	default:
		return nil, unsupported(v)
	}
}

func fromMap(entries msgpack.Map, depth int) (any, error) {
	stringKeys := true
	fieldKeys := true
	for _, entry := range entries {
		switch key := entry.Key.(type) {
		case string:
			fieldKeys = false
		case []byte:
			stringKeys = false
			if _, err := fieldIDFromWireKey(key); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("value: invalid map key type %T", entry.Key)
		}
	}
	if !stringKeys && !fieldKeys && len(entries) != 0 {
		return nil, errors.New("value: mixed string and field-id map keys")
	}
	if stringKeys {
		result := make(map[string]any, len(entries))
		for _, entry := range entries {
			key := entry.Key.(string)
			if _, duplicate := result[key]; duplicate {
				return nil, errors.New("value: duplicate map key")
			}
			value, err := fromWire(entry.Value, depth+1)
			if err != nil {
				return nil, fmt.Errorf("key %q: %w", key, err)
			}
			result[key] = value
		}
		return result, nil
	}
	result := make(FieldMap, len(entries))
	for _, entry := range entries {
		id, _ := fieldIDFromWireKey(entry.Key.([]byte))
		field := FieldID(id)
		if _, duplicate := result[field]; duplicate {
			return nil, errors.New("value: duplicate field id")
		}
		value, err := fromWire(entry.Value, depth+1)
		if err != nil {
			return nil, fmt.Errorf("field %d: %w", id, err)
		}
		result[field] = value
	}
	return result, nil
}

// DecimalFromWire strictly decodes a decimal at a schema-declared decimal
// position. Decimal and ordinary strings share the MessagePack str marker, so
// generic FromWire intentionally returns string rather than guessing a type.
func DecimalFromWire(wire any) (Decimal, error) {
	text, ok := wire.(string)
	if !ok {
		return "", ErrInvalidDecimal
	}
	return ParseDecimal(text)
}

// RecordIDKeyToWire returns the fixed-width binary form used only for
// DbRequest.GetRecord.key. All other record-id fields use ToWire's canonical
// base58 string representation.
func RecordIDKeyToWire(id RecordID) []byte {
	return append([]byte(nil), id[:]...)
}

// RecordIDKeyFromWire decodes the GetRecord.key exception. It accepts exactly
// 16 raw bytes, a 16-byte raw string, or a 16-element byte array; it never
// interprets these forms as base58 text.
func RecordIDKeyFromWire(wire any) (RecordID, error) {
	var id RecordID
	switch value := wire.(type) {
	case []byte:
		if len(value) != len(id) {
			return id, ErrInvalidRecordID
		}
		copy(id[:], value)
		return id, nil
	case string:
		if len(value) != len(id) {
			return id, ErrInvalidRecordID
		}
		copy(id[:], value)
		return id, nil
	case []any:
		if len(value) != len(id) {
			return id, ErrInvalidRecordID
		}
		for i, item := range value {
			byteValue, ok := item.(uint64)
			if !ok || byteValue > math.MaxUint8 {
				return RecordID{}, ErrInvalidRecordID
			}
			id[i] = byte(byteValue)
		}
		return id, nil
	default:
		return id, ErrInvalidRecordID
	}
}

// RecordIDFromWire strictly decodes a base58 record-id field. It is separate
// because ordinary strings and record-id strings have the same wire type.
func RecordIDFromWire(wire any) (RecordID, error) {
	text, ok := wire.(string)
	if !ok {
		return RecordID{}, ErrInvalidRecordID
	}
	return ParseRecordID(text)
}
