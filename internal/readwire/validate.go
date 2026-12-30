package readwire

import (
	"fmt"
	"math"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// Nested validates one repository-owned type not implemented by this package.
type Nested func(name string, input any) error

type field struct {
	id       uint64
	name     string
	optional bool
	check    func(any) error
}

func invalid(path, want string, got any) error {
	return fmt.Errorf("readwire: %s must be %s (got %T)", path, want, got)
}

func asMap(path string, input any) (msgpack.Map, error) {
	m, ok := input.(msgpack.Map)
	if !ok {
		return nil, invalid(path, "a numeric map", input)
	}
	return m, nil
}

func asArray(path string, input any) ([]any, error) {
	a, ok := input.([]any)
	if !ok {
		return nil, invalid(path, "an array", input)
	}
	return a, nil
}

func unsigned(path string, input any) error {
	if _, ok := input.(uint64); !ok {
		return invalid(path, "an unsigned integer", input)
	}
	return nil
}

func signed(path string, input any) error {
	switch n := input.(type) {
	case int64:
		_ = n
	case uint64:
		if n > math.MaxInt64 {
			return invalid(path, "an i64", input)
		}
	default:
		return invalid(path, "an i64", input)
	}
	return nil
}

func boolean(path string, input any) error {
	if _, ok := input.(bool); !ok {
		return invalid(path, "a boolean", input)
	}
	return nil
}

func text(path string, input any) error {
	if _, ok := input.(string); !ok {
		return invalid(path, "a string", input)
	}
	return nil
}

func number(path string, input any) error {
	if _, ok := input.(float64); !ok {
		return invalid(path, "a float", input)
	}
	return nil
}

func external(nested Nested, name string, input any) error {
	if nested == nil {
		return fmt.Errorf("readwire: nested validator required for %s", name)
	}
	if err := nested(name, input); err != nil {
		return fmt.Errorf("readwire: %s: %w", name, err)
	}
	return nil
}

func structMap(path string, input any, fields []field) (map[uint64]any, error) {
	entries, err := asMap(path, input)
	if err != nil {
		return nil, err
	}
	specs := make(map[uint64]field, len(fields))
	for _, f := range fields {
		specs[f.id] = f
	}
	seen := make(map[uint64]bool, len(entries))
	values := make(map[uint64]any, len(entries))
	for _, entry := range entries {
		id, ok := entry.Key.(uint64)
		if !ok {
			return nil, invalid(path+" member key", "an unsigned integer", entry.Key)
		}
		f, exists := specs[id]
		if !exists {
			return nil, fmt.Errorf("readwire: unknown %s member %d", path, id)
		}
		if seen[id] {
			return nil, fmt.Errorf("readwire: duplicate %s member %d", path, id)
		}
		seen[id] = true
		values[id] = entry.Value
		if f.check != nil {
			if err := f.check(entry.Value); err != nil {
				return nil, fmt.Errorf("readwire: %s.%s: %w", path, f.name, err)
			}
		}
	}
	for _, f := range fields {
		if !f.optional && !seen[f.id] {
			return nil, fmt.Errorf("readwire: missing %s.%s (%d)", path, f.name, f.id)
		}
	}
	return values, nil
}

func enum(path string, input any, variants map[uint64]func(any) error) error {
	if id, ok := input.(uint64); ok {
		check, exists := variants[id]
		if !exists {
			return fmt.Errorf("readwire: unknown %s variant %d", path, id)
		}
		if check != nil {
			return fmt.Errorf("readwire: %s variant %d requires payload", path, id)
		}
		return nil
	}
	entries, err := asMap(path, input)
	if err != nil {
		return err
	}
	if len(entries) != 1 {
		return fmt.Errorf("readwire: %s enum must have exactly one entry", path)
	}
	id, ok := entries[0].Key.(uint64)
	if !ok {
		return invalid(path+" variant id", "an unsigned integer", entries[0].Key)
	}
	check, exists := variants[id]
	if !exists {
		return fmt.Errorf("readwire: unknown %s variant %d", path, id)
	}
	if check == nil {
		return fmt.Errorf("readwire: %s unit variant %d must use bare form", path, id)
	}
	if err := check(entries[0].Value); err != nil {
		return fmt.Errorf("readwire: %s variant %d: %w", path, id, err)
	}
	return nil
}

func unitOrPayload(path string, input any, id uint64, payload func(any) error) error {
	return enum(path, input, map[uint64]func(any) error{id: payload})
}

func arrayOf(path string, input any, check func(any) error) error {
	items, err := asArray(path, input)
	if err != nil {
		return err
	}
	for i, item := range items {
		if err := check(item); err != nil {
			return fmt.Errorf("readwire: %s[%d]: %w", path, i, err)
		}
	}
	return nil
}

func checkNested(name string, nested Nested) func(any) error {
	return func(input any) error { return external(nested, name, input) }
}

func numericRange(path string, input any, max uint64) error {
	n, ok := input.(uint64)
	if !ok || n > max {
		return invalid(path, fmt.Sprintf("an unsigned integer no greater than %d", max), input)
	}
	return nil
}
