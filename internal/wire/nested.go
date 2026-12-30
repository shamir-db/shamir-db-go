package wire

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/adminwire"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/readwire"
	"github.com/shamir-db/shamir-db-go/internal/receipt"
	"github.com/shamir-db/shamir-db-go/internal/writewire"
	"github.com/shamir-db/shamir-db-go/value"
)

const maxNestedDepth = 256

func normalizeInput(input any, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
	if n, ok := input.(int64); ok && n >= 0 {
		return uint64(n), nil
	}
	switch x := input.(type) {
	case nil, bool, uint64, int64, float64, string:
		return x, nil
	case uint:
		return uint64(x), nil
	case uint8:
		return uint64(x), nil
	case uint16:
		return uint64(x), nil
	case uint32:
		return uint64(x), nil
	case int:
		return normalizeSigned(int64(x)), nil
	case int8:
		return normalizeSigned(int64(x)), nil
	case int16:
		return normalizeSigned(int64(x)), nil
	case int32:
		return normalizeSigned(int64(x)), nil
	case float32:
		return float64(x), nil
	case value.List:
		return normalizeInput([]any(x), depth)
	case value.Set:
		return normalizeInput([]any(x), depth)
	case value.FieldMap:
		wireValue, err := value.ToWire(x)
		if err != nil {
			return nil, fmt.Errorf("wire: field map: %w", err)
		}
		return normalizeInput(wireValue, depth)
	case map[value.FieldID]any:
		return normalizeInput(value.FieldMap(x), depth)
	case value.RecordID:
		return x.String(), nil
	case value.Decimal:
		return string(x), nil
	case msgpack.Ext:
		return msgpack.Ext{Type: x.Type, Data: append([]byte(nil), x.Data...)}, nil
	case []byte:
		return append([]byte(nil), x...), nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			value, err := normalizeInput(item, depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: array item %d: %w", i, err)
			}
			out[i] = value
		}
		return out, nil
	case msgpack.Map:
		out := make(msgpack.Map, len(x))
		for i, entry := range x {
			key, err := normalizeInput(entry.Key, depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: map key %d: %w", i, err)
			}
			item, err := normalizeInput(entry.Value, depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: map value %d: %w", i, err)
			}
			out[i] = msgpack.Entry{Key: key, Value: item}
		}
		return out, nil
	case map[uint64]any:
		ids := make([]uint64, 0, len(x))
		for id := range x {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		out := make(msgpack.Map, 0, len(x))
		for _, id := range ids {
			item, err := normalizeInput(x[id], depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: map member %d: %w", id, err)
			}
			out = append(out, msgpack.Entry{Key: id, Value: item})
		}
		return out, nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for key := range x {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := make(msgpack.Map, 0, len(x))
		for _, key := range keys {
			item, err := normalizeInput(x[key], depth+1)
			if err != nil {
				return nil, fmt.Errorf("wire: map member %q: %w", key, err)
			}
			out = append(out, msgpack.Entry{Key: key, Value: item})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("wire: unsupported value type %T", input)
	}
}

func normalizeSigned(n int64) any {
	if n >= 0 {
		return uint64(n)
	}
	return n
}

func validateNamed(typeName string, input any, depth int) error {
	if depth > maxNestedDepth {
		return errors.New("wire: nesting limit exceeded")
	}
	s, exists := tables[typeName]
	if !exists || s.Kind == "" {
		return fmt.Errorf("wire: no generated schema for %q", typeName)
	}
	switch s.Kind {
	case "struct":
		return validateFields(s.Fields, s.Reserved, input, typeName, depth+1)
	case "enum":
		if typeName == "QueryValue" {
			if _, err := value.FromWire(input); err != nil {
				return fmt.Errorf("wire: invalid QueryValue: %w", err)
			}
			return nil
		}
		return validateEnum(s, input, typeName, depth+1)
	case "newtype":
		m, ok := s.Fields[0]
		if !ok {
			return fmt.Errorf("wire: generated newtype %q has no member 0", typeName)
		}
		return validateMember(m, input, typeName, depth+1)
	default:
		return fmt.Errorf("wire: unsupported generated kind %q for %s", s.Kind, typeName)
	}
}

func validateEnum(s schema, input any, typeName string, depth int) error {
	if text, ok := input.(string); ok && s.Impl == "derived" {
		for _, variant := range s.Variants {
			if text == variant.Name || text == snakeName(variant.Name) {
				if variant.Kind != "unit" {
					return fmt.Errorf("wire: %s variant %q requires a payload", typeName, text)
				}
				return nil
			}
		}
		return fmt.Errorf("wire: unknown %s variant %q", typeName, text)
	}
	if id, ok := input.(uint64); ok {
		variant, exists := s.Variants[id]
		if !exists {
			return invalidVariant(typeName, id, s)
		}
		if variant.Kind != "unit" {
			return fmt.Errorf("wire: %s variant %d requires a payload", typeName, id)
		}
		return nil
	}
	root, ok := input.(msgpack.Map)
	if !ok || len(root) != 1 {
		return fmt.Errorf("wire: %s enum must be one entry", typeName)
	}
	if key, ok := root[0].Key.(string); ok && s.Impl == "derived" {
		for _, variant := range s.Variants {
			if key == variant.Name || key == snakeName(variant.Name) {
				if variant.Kind == "unit" {
					if root[0].Value != nil {
						return fmt.Errorf("wire: %s unit variant %q has a payload", typeName, key)
					}
					return nil
				}
				return validateMember(variant, root[0].Value, typeName+"."+variant.Name, depth+1)
			}
		}
		return fmt.Errorf("wire: unknown %s variant %q", typeName, key)
	}
	id, ok := root[0].Key.(uint64)
	if !ok {
		return fmt.Errorf("wire: %s variant id must be unsigned", typeName)
	}
	variant, exists := s.Variants[id]
	if !exists {
		return invalidVariant(typeName, id, s)
	}
	if variant.Kind == "unit" {
		if root[0].Value != nil {
			return fmt.Errorf("wire: %s unit variant %d has a payload", typeName, id)
		}
		return nil
	}
	return validateMember(variant, root[0].Value, typeName+"."+variant.Name, depth+1)
}

func validateMember(m member, input any, path string, depth int) error {
	if depth > maxNestedDepth {
		return errors.New("wire: nesting limit exceeded")
	}
	typ := strings.TrimSpace(m.Type)
	if strings.HasPrefix(typ, "Option<") && strings.HasSuffix(typ, ">") {
		if input == nil {
			return nil
		}
		typ = strings.TrimSpace(typ[len("Option<") : len(typ)-1])
	} else if input == nil && m.Optional {
		return nil
	}
	if m.Kind == "unit" {
		if input != nil {
			return fmt.Errorf("wire: %s unit value must be nil", path)
		}
		return nil
	}
	if input == nil {
		return fmt.Errorf("wire: %s must not be nil", path)
	}
	if m.Kind == "struct" {
		return validateFields(m.Fields, nil, input, path, depth+1)
	}
	if m.Kind == "newtype" {
		inner, ok := m.Fields[0]
		if !ok {
			return fmt.Errorf("wire: generated newtype at %s has no member 0", path)
		}
		return validateMember(inner, input, path, depth+1)
	}
	if m.Kind == "tuple" {
		return validateTuple(m.Fields, input, path, depth+1)
	}
	if typ == "RecordId" {
		if strings.HasSuffix(path, "DbRequest.GetRecord.key") {
			if bytes, ok := input.([]byte); ok && len(bytes) == 16 {
				return nil
			}
			return typeError(path, "16-byte bin", input)
		}
		if _, ok := input.(string); ok {
			if _, err := value.RecordIDFromWire(input); err != nil {
				return fmt.Errorf("wire: %s: %w", path, err)
			}
			return nil
		}
		return typeError(path, "record-id string", input)
	}
	if typ == "FieldId" {
		id, ok := input.(uint64)
		if !ok || id == 0 {
			return typeError(path, "nonzero field id", input)
		}
		return nil
	}
	if typ == "QueryValue" || typ == "Value<String>" {
		if _, err := value.FromWire(input); err != nil {
			return fmt.Errorf("wire: %s: %w", path, err)
		}
		return nil
	}
	if m.Kind == "literal" {
		if _, err := value.FromWire(input); err != nil {
			return fmt.Errorf("wire: %s: %w", path, err)
		}
		return nil
	}
	if inner, ok := unwrapGeneric(typ, "Box"); ok {
		return validateMember(member{Type: inner}, input, path, depth+1)
	}
	if inner, ok := unwrapGeneric(typ, "Vec"); ok {
		if strings.TrimSpace(inner) == "u8" {
			if _, ok := input.([]byte); !ok {
				return typeError(path, "bin", input)
			}
			return nil
		}
		items, ok := input.([]any)
		if !ok {
			return fmt.Errorf("wire: %s must be an array, got %T", path, input)
		}
		for i, item := range items {
			if err := validateMember(member{Type: inner}, item, fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if inner, ok := unwrapGeneric(typ, "TSet"); ok {
		items, ok := input.([]any)
		if !ok {
			return fmt.Errorf("wire: %s must be an array, got %T", path, input)
		}
		for i, item := range items {
			if err := validateMember(member{Type: inner}, item, fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if args, ok := genericArgs(typ, "TMap"); ok {
		if len(args) != 2 {
			return fmt.Errorf("wire: invalid map type %q", typ)
		}
		entries, ok := input.(msgpack.Map)
		if !ok {
			return fmt.Errorf("wire: %s must be a map, got %T", path, input)
		}
		seen := make(map[string]struct{}, len(entries))
		for i, entry := range entries {
			if err := validateMember(member{Type: args[0]}, entry.Key, fmt.Sprintf("%s key %d", path, i), depth+1); err != nil {
				return err
			}
			identity := fmt.Sprintf("%T:%v", entry.Key, entry.Key)
			if _, exists := seen[identity]; exists {
				return fmt.Errorf("wire: duplicate %s map key", path)
			}
			seen[identity] = struct{}{}
			if err := validateMember(member{Type: args[1]}, entry.Value, fmt.Sprintf("%s value %d", path, i), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if tuple, ok := tupleTypes(typ); ok {
		return validateTupleTypes(tuple, input, path, depth+1)
	}
	if typ == "bool" {
		if _, ok := input.(bool); !ok {
			return typeError(path, "bool", input)
		}
		return nil
	}
	if typ == "String" || typ == "str" || typ == "&str" {
		if _, ok := input.(string); !ok {
			return typeError(path, "string", input)
		}
		return nil
	}
	if typ == "f32" {
		if _, ok := input.(float32); !ok {
			return typeError(path, "float32", input)
		}
		return nil
	}
	if typ == "f64" {
		if _, ok := input.(float64); !ok {
			return typeError(path, "float64", input)
		}
		return nil
	}
	if strings.HasPrefix(typ, "u") && isIntegerType(typ) {
		n, ok := input.(uint64)
		if !ok {
			return typeError(path, "uint", input)
		}
		bits, _ := strconv.Atoi(typ[1:])
		if bits > 0 && bits < 64 && n >= uint64(1)<<bits {
			return fmt.Errorf("wire: %s overflows %s", path, typ)
		}
		return nil
	}
	if strings.HasPrefix(typ, "i") && isIntegerType(typ) {
		bits, _ := strconv.Atoi(typ[1:])
		if n, ok := input.(int64); ok {
			if bits > 0 && bits < 64 {
				min := -(int64(1) << (bits - 1))
				max := (int64(1) << (bits - 1)) - 1
				if n < min || n > max {
					return fmt.Errorf("wire: %s overflows %s", path, typ)
				}
			}
			return nil
		}
		if n, ok := input.(uint64); ok && n <= math.MaxInt64 && (bits == 64 || bits > 0 && n <= uint64((int64(1)<<(bits-1))-1)) {
			return nil
		}
		return typeError(path, "int", input)
	}
	if strings.HasPrefix(typ, "[") && strings.Contains(typ, ";") {
		return validateFixedArray(typ, input, path, depth+1)
	}
	if name := resolveSchemaName(typ); name != "" {
		if adminwire.Handles(name) || readwire.Handles(name) || writewire.Handles(name) || receipt.Handles(name) || isSubscriptionType(name) || name == "WireFault" {
			return validateNestedType(name, input, depth+1)
		}
		return validateNamed(name, input, depth+1)
	}
	if strings.HasPrefix(typ, "Vec<") || strings.HasPrefix(typ, "Option<") || strings.Contains(typ, "<") {
		return fmt.Errorf("wire: no nested generic schema for %q at %s", typ, path)
	}
	return fmt.Errorf("wire: no nested schema for %q at %s", typ, path)
}

func isSubscriptionType(name string) bool {
	switch name {
	case "SubscriptionPush", "SubscriptionData", "SubscriptionResultValue", "SubscriptionRecord", "SubscriptionKeyRecord":
		return true
	default:
		return false
	}
}

func validateDVal(input any, path string, depth int) error {
	if depth > maxNestedDepth {
		return errors.New("wire: nesting limit exceeded")
	}
	if _, err := value.DocumentFromWire(input); err != nil {
		return fmt.Errorf("wire: invalid DVal at %s: %w", path, err)
	}
	return nil
}

func validateFields(fields map[uint64]member, reserved map[uint64]bool, input any, path string, depth int) error {
	entries, ok := input.(msgpack.Map)
	if !ok {
		return fmt.Errorf("wire: %s must be a numeric map, got %T", path, input)
	}
	seen := make(map[uint64]struct{}, len(entries))
	for _, entry := range entries {
		id, ok := entry.Key.(uint64)
		if !ok {
			return fmt.Errorf("wire: %s member key must be unsigned, got %T", path, entry.Key)
		}
		if _, duplicate := seen[id]; duplicate {
			return fmt.Errorf("wire: duplicate %s member %d", path, id)
		}
		seen[id] = struct{}{}
		field, exists := fields[id]
		if !exists {
			if reserved[id] {
				return fmt.Errorf("wire: %s member %d is reserved", path, id)
			}
			return fmt.Errorf("wire: unknown %s member %d", path, id)
		}
		if err := validateMember(field, entry.Value, path+"."+field.Name, depth+1); err != nil {
			return err
		}
	}
	for id, field := range fields {
		if field.Optional || isOption(field.Type) {
			continue
		}
		if _, present := seen[id]; !present {
			return fmt.Errorf("wire: %s missing required member %d (%s)", path, id, field.Name)
		}
	}
	return nil
}

func isOption(typ string) bool {
	typ = strings.TrimSpace(typ)
	return strings.HasPrefix(typ, "Option<") && strings.HasSuffix(typ, ">")
}

func validateTuple(fields map[uint64]member, input any, path string, depth int) error {
	items, ok := input.([]any)
	if !ok {
		return fmt.Errorf("wire: %s must be a tuple array, got %T", path, input)
	}
	if len(items) != len(fields) {
		return fmt.Errorf("wire: %s tuple has %d items, want %d", path, len(items), len(fields))
	}
	for i := range items {
		field, exists := fields[uint64(i)]
		if !exists {
			return fmt.Errorf("wire: generated tuple %s has no member %d", path, i)
		}
		if err := validateMember(field, items[i], fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func validateTupleTypes(types []string, input any, path string, depth int) error {
	items, ok := input.([]any)
	if !ok || len(items) != len(types) {
		return fmt.Errorf("wire: %s must be a tuple array of length %d", path, len(types))
	}
	for i, typ := range types {
		if err := validateMember(member{Type: typ}, items[i], fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func genericArgs(typ, name string) ([]string, bool) {
	prefix := name + "<"
	if !strings.HasPrefix(typ, prefix) || !strings.HasSuffix(typ, ">") {
		return nil, false
	}
	inner := typ[len(prefix) : len(typ)-1]
	var args []string
	start, angle, bracket, paren := 0, 0, 0, 0
	for i, r := range inner {
		switch r {
		case '<':
			angle++
		case '>':
			angle--
		case '[':
			bracket++
		case ']':
			bracket--
		case '(':
			paren++
		case ')':
			paren--
		case ',':
			if angle == 0 && bracket == 0 && paren == 0 {
				args = append(args, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	args = append(args, strings.TrimSpace(inner[start:]))
	return args, true
}

func tupleTypes(typ string) ([]string, bool) {
	if len(typ) < 2 || typ[0] != '(' || typ[len(typ)-1] != ')' {
		return nil, false
	}
	inner := typ[1 : len(typ)-1]
	var types []string
	start, angle, bracket, paren := 0, 0, 0, 0
	for i, r := range inner {
		switch r {
		case '<':
			angle++
		case '>':
			angle--
		case '[':
			bracket++
		case ']':
			bracket--
		case '(':
			paren++
		case ')':
			paren--
		case ',':
			if angle == 0 && bracket == 0 && paren == 0 {
				types = append(types, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	if strings.TrimSpace(inner[start:]) != "" {
		types = append(types, strings.TrimSpace(inner[start:]))
	}
	return types, true
}

func unwrapGeneric(typ, name string) (string, bool) {
	args, ok := genericArgs(typ, name)
	if !ok || len(args) != 1 {
		return "", false
	}
	return args[0], true
}

func resolveSchemaName(typ string) string {
	if _, ok := tables[typ]; ok {
		return typ
	}
	if separator := strings.LastIndex(typ, "::"); separator >= 0 {
		candidate := typ[separator+2:]
		if _, ok := tables[candidate]; ok {
			return candidate
		}
	}
	return ""
}

func snakeName(name string) string {
	var out strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i != 0 {
				out.WriteByte('_')
			}
			out.WriteRune(r + ('a' - 'A'))
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func isIntegerType(typ string) bool {
	if len(typ) < 2 {
		return false
	}
	for _, r := range typ[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func validateFixedArray(typ string, input any, path string, depth int) error {
	end := strings.LastIndex(typ, "]")
	semi := strings.LastIndex(typ[:end], ";")
	if end < 0 || semi < 0 {
		return fmt.Errorf("wire: invalid fixed array type %q", typ)
	}
	itemType := strings.TrimSpace(typ[1:semi])
	count, err := strconv.Atoi(strings.TrimSpace(typ[semi+1 : end]))
	if err != nil || count < 0 {
		return fmt.Errorf("wire: invalid fixed array type %q", typ)
	}
	if inputBytes, ok := input.([]byte); ok && itemType == "u8" {
		if len(inputBytes) != count {
			return fmt.Errorf("wire: %s must be a bin of length %d", path, count)
		}
		return nil
	}
	items, ok := input.([]any)
	if !ok || len(items) != count {
		return fmt.Errorf("wire: %s must be an array of length %d", path, count)
	}
	for i, item := range items {
		if err := validateMember(member{Type: itemType}, item, fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func typeError(path, want string, got any) error {
	return fmt.Errorf("wire: %s must be %s, got %T", path, want, got)
}

func lookupField(entries msgpack.Map, id uint64) (any, bool) {
	for _, entry := range entries {
		key, ok := entry.Key.(uint64)
		if ok && key == id {
			return entry.Value, true
		}
	}
	return nil, false
}
