package value

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

// DocumentFromWire decodes one Rust DVal value from its MessagePack tree.
// Arrays become List values, and document maps become FieldMap values keyed by
// nonzero field IDs. An integer is an int64 when it fits into one, else a uint64, and
// the two extensions of a document are a Computed and a Reflected.
func DocumentFromWire(input any) (any, error) {
	return documentFromWire(input, 0)
}

func documentFromWire(input any, depth int) (any, error) {
	if depth > maxConversionDepth {
		return nil, errors.New("value: document nesting limit exceeded")
	}
	switch v := input.(type) {
	case nil, bool, int64, float32, float64, string:
		return v, nil
	case uint64:
		if v <= math.MaxInt64 {
			return int64(v), nil
		}
		return v, nil
	case []byte:
		return append([]byte(nil), v...), nil
	case []any:
		result := make(List, len(v))
		for i, item := range v {
			converted, err := documentFromWire(item, depth+1)
			if err != nil {
				return nil, fmt.Errorf("value: document element %d: %w", i, err)
			}
			result[i] = converted
		}
		return result, nil
	case msgpack.Map:
		return documentMapFromWire(v, depth)
	case msgpack.Ext:
		return documentExtensionFromWire(v)
	default:
		return nil, unsupported(input)
	}
}

// The extensions of a document value.
const (
	extComputed  = 1
	extReflected = 2
)

func documentExtensionFromWire(ext msgpack.Ext) (any, error) {
	if err := validateDocumentExtension(ext); err != nil {
		return nil, err
	}
	if ext.Type == extComputed {
		return Computed(slices.Clone(ext.Data)), nil
	}
	decoded, err := msgpack.Decode(ext.Data)
	if err != nil {
		return nil, fmt.Errorf("value: invalid document extension: %w", err)
	}
	pair, _ := decoded.([]any)
	if len(pair) != 2 {
		return nil, errors.New("value: a reflected field is its scope and its id")
	}
	scope, _ := pair[0].(uint64)
	field, _ := pair[1].(uint64)
	return Reflected{Scope: scope, Field: FieldID(field)}, nil
}

func documentMapFromWire(entries msgpack.Map, depth int) (FieldMap, error) {
	result := make(FieldMap, len(entries))
	for i, entry := range entries {
		key, ok := entry.Key.([]byte)
		if !ok {
			return nil, fmt.Errorf("value: document map key %d must be a binary field id", i)
		}
		id, err := fieldIDFromWireKey(key)
		if err != nil {
			return nil, fmt.Errorf("value: document map key %d: %w", i, err)
		}
		field := FieldID(id)
		if _, duplicate := result[field]; duplicate {
			return nil, fmt.Errorf("value: duplicate document field id %d", id)
		}
		converted, err := documentFromWire(entry.Value, depth+1)
		if err != nil {
			return nil, fmt.Errorf("value: document field %d: %w", id, err)
		}
		result[field] = converted
	}
	return result, nil
}

// DocumentToWire encodes a Go DVal tree as the MessagePack value tree expected
// by the Rust document codec. Field maps use canonical minimal-width
// little-endian binary field IDs; unsigned and signed integers remain distinct.
func DocumentToWire(input any) (any, error) {
	return documentToWire(input, 0)
}

func documentToWire(input any, depth int) (any, error) {
	if depth > maxConversionDepth {
		return nil, errors.New("value: document nesting limit exceeded")
	}
	switch v := input.(type) {
	case nil, bool, uint64, float32, float64, string:
		return v, nil
	case int64:
		if v >= 0 {
			return uint64(v), nil
		}
		return v, nil
	case []byte:
		return append([]byte(nil), v...), nil
	case List:
		return documentSliceToWire([]any(v), depth)
	case []any:
		return documentSliceToWire(v, depth)
	case FieldMap:
		return documentFieldMapToWire(v, depth)
	case map[FieldID]any:
		return documentFieldMapToWire(FieldMap(v), depth)
	case msgpack.Map:
		return documentMapToWire(v, depth)
	case Computed:
		return checkedExtension(msgpack.Ext{Type: extComputed, Data: slices.Clone([]byte(v))})
	case Reflected:
		data, err := msgpack.Encode([]any{v.Scope, uint64(v.Field)})
		if err != nil {
			return nil, err
		}
		return checkedExtension(msgpack.Ext{Type: extReflected, Data: data})
	default:
		return nil, unsupported(input)
	}
}

func checkedExtension(ext msgpack.Ext) (any, error) {
	if err := validateDocumentExtension(ext); err != nil {
		return nil, err
	}
	return ext, nil
}

func documentSliceToWire(values []any, depth int) ([]any, error) {
	result := make([]any, len(values))
	for i, item := range values {
		converted, err := documentToWire(item, depth+1)
		if err != nil {
			return nil, fmt.Errorf("value: document element %d: %w", i, err)
		}
		result[i] = converted
	}
	return result, nil
}

func documentFieldMapToWire(fields FieldMap, depth int) (msgpack.Map, error) {
	order := make([]uint64, 0, len(fields))
	for id := range fields {
		if id == 0 {
			return nil, errors.New("value: document field id must be nonzero")
		}
		order = append(order, uint64(id))
	}
	slices.Sort(order)
	entries := make(msgpack.Map, 0, len(order))
	for _, id := range order {
		converted, err := documentToWire(fields[FieldID(id)], depth+1)
		if err != nil {
			return nil, fmt.Errorf("value: document field %d: %w", id, err)
		}
		entries = append(entries, msgpack.Entry{Key: ids.FieldKey(id), Value: converted})
	}
	return entries, nil
}

func documentMapToWire(entries msgpack.Map, depth int) (msgpack.Map, error) {
	result := make(msgpack.Map, len(entries))
	seen := make(map[uint64]struct{}, len(entries))
	for i, entry := range entries {
		key, ok := entry.Key.([]byte)
		if !ok {
			return nil, fmt.Errorf("value: document map key %d must be a binary field id", i)
		}
		id, err := fieldIDFromWireKey(key)
		if err != nil {
			return nil, fmt.Errorf("value: document map key %d: %w", i, err)
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, fmt.Errorf("value: duplicate document field id %d", id)
		}
		seen[id] = struct{}{}
		converted, err := documentToWire(entry.Value, depth+1)
		if err != nil {
			return nil, fmt.Errorf("value: document field %d: %w", id, err)
		}
		result[i] = msgpack.Entry{Key: append([]byte(nil), key...), Value: converted}
	}
	return result, nil
}

func validateDocumentExtension(ext msgpack.Ext) error {
	if err := wire.Check("DVal", ext); err != nil {
		return fmt.Errorf("value: invalid document extension: %w", err)
	}
	return nil
}
