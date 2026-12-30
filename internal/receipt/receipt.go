// Package receipt validates MessagePack receipt trees using the same value
// shapes emitted by the Rust numeric receipt codec.
package receipt

import (
	"fmt"
	"math"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// Nested validates a type whose codec is owned by another package.
type Nested func(name string, input any) error

type field struct {
	id       uint64
	required bool
	rule     rule
}

type rule struct {
	kind   string
	name   string
	max    uint64
	items  *rule
	fields []field
}

func scalar(kind string) rule     { return rule{kind: kind} }
func choice(max uint64) rule      { return rule{kind: "choice", max: max} }
func external(name string) rule   { return rule{kind: "external", name: name} }
func array(item rule) rule        { return rule{kind: "array", items: &item} }
func object(fields ...field) rule { return rule{kind: "object", fields: fields} }
func req(id uint64, r rule) field { return field{id: id, required: true, rule: r} }
func opt(id uint64, r rule) field { return field{id: id, rule: r} }

func invalid(path, want string, got any) error {
	return fmt.Errorf("receipt: %s must be %s (got %T)", path, want, got)
}

func asMap(input any, path string) (msgpack.Map, error) {
	m, ok := input.(msgpack.Map)
	if !ok {
		return nil, invalid(path, "a numeric map", input)
	}
	return m, nil
}

func asArray(input any, path string) ([]any, error) {
	a, ok := input.([]any)
	if !ok {
		return nil, invalid(path, "an array", input)
	}
	return a, nil
}

func unsigned(input any, bits int, path string) error {
	n, ok := input.(uint64)
	if !ok {
		return invalid(path, "an unsigned integer", input)
	}
	if bits < 64 && n >= uint64(1)<<bits {
		return fmt.Errorf("receipt: %s overflows u%d", path, bits)
	}
	return nil
}

func check(input any, r rule, path string, nested Nested, depth int) error {
	if depth > 256 {
		return fmt.Errorf("receipt: nesting limit exceeded at %s", path)
	}
	switch r.kind {
	case "string":
		if _, ok := input.(string); !ok {
			return invalid(path, "a string", input)
		}
	case "bool":
		if _, ok := input.(bool); !ok {
			return invalid(path, "a boolean", input)
		}
	case "uint":
		return unsigned(input, 64, path)
	case "u8":
		return unsigned(input, 8, path)
	case "u16":
		return unsigned(input, 16, path)
	case "u32":
		return unsigned(input, 32, path)
	case "choice":
		if err := unsigned(input, 8, path); err != nil {
			return err
		}
		if input.(uint64) > r.max {
			return fmt.Errorf("receipt: invalid %s tag %d", path, input.(uint64))
		}
	case "i64":
		if _, ok := input.(int64); !ok {
			if n, ok := input.(uint64); !ok || n > math.MaxInt64 {
				return invalid(path, "an i64", input)
			}
		}
	case "bytes":
		if _, ok := input.([]byte); !ok {
			return invalid(path, "MessagePack bin", input)
		}
	case "bytes16":
		b, ok := input.([]byte)
		if !ok || len(b) != 16 {
			return invalid(path, "a 16-byte bin", input)
		}
	case "bytes32":
		b, ok := input.([]byte)
		if !ok || len(b) != 32 {
			return invalid(path, "a 32-byte bin", input)
		}
	case "array":
		a, err := asArray(input, path)
		if err != nil {
			return err
		}
		for i, item := range a {
			if err := check(item, *r.items, fmt.Sprintf("%s[%d]", path, i), nested, depth+1); err != nil {
				return err
			}
		}
	case "object":
		return structValue(input, r.fields, path, nested, depth+1)
	case "external":
		if Handles(r.name) && !externalOnly[r.name] {
			return validate(r.name, input, nested)
		}
		if nested == nil {
			return fmt.Errorf("receipt: nested validator required for %s at %s", r.name, path)
		}
		if err := nested(r.name, input); err != nil {
			return fmt.Errorf("receipt: %s: %w", path, err)
		}
	default:
		return fmt.Errorf("receipt: internal invalid rule %q at %s", r.kind, path)
	}
	return nil
}

func structValue(input any, fields []field, path string, nested Nested, depth int) error {
	m, err := asMap(input, path)
	if err != nil {
		return err
	}
	seen := make(map[uint64]bool, len(m))
	for _, entry := range m {
		id, ok := entry.Key.(uint64)
		if !ok || id > 255 {
			return invalid(path+" member key", "an unsigned byte field ID", entry.Key)
		}
		if seen[id] {
			return fmt.Errorf("receipt: duplicate %s member %d", path, id)
		}
		seen[id] = true
		var found *field
		for i := range fields {
			if fields[i].id == id {
				found = &fields[i]
				break
			}
		}
		if found == nil {
			return fmt.Errorf("receipt: unknown %s member %d", path, id)
		}
		if entry.Value == nil && !found.required {
			continue
		}
		if err := check(entry.Value, found.rule, fmt.Sprintf("%s.%d", path, id), nested, depth+1); err != nil {
			return err
		}
	}
	for _, f := range fields {
		if f.required && !seen[f.id] {
			return fmt.Errorf("receipt: missing %s member %d", path, f.id)
		}
	}
	return nil
}

func oneTagged(input any, path string) (uint64, any, error) {
	m, err := asMap(input, path)
	if err != nil {
		return 0, nil, err
	}
	if len(m) != 1 {
		return 0, nil, fmt.Errorf("receipt: %s must have exactly one variant", path)
	}
	id, ok := m[0].Key.(uint64)
	if !ok {
		return 0, nil, invalid(path+" variant", "an unsigned ID", m[0].Key)
	}
	return id, m[0].Value, nil
}

func tagged(input any, path string, variants map[uint64]rule, nested Nested) error {
	id, payload, err := oneTagged(input, path)
	if err != nil {
		return err
	}
	r, ok := variants[id]
	if !ok {
		return fmt.Errorf("receipt: unknown %s variant %d", path, id)
	}
	if r.kind == "unit" {
		if payload != nil {
			return fmt.Errorf("receipt: %s unit variant %d has a payload", path, id)
		}
		return nil
	}
	return check(payload, r, fmt.Sprintf("%s.%d", path, id), nested, 1)
}
