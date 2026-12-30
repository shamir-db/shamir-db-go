package wire

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/value"
)

const dictionaryPath = "../../testdata/contract/docs/guide-docs/client-server-protocol-spec/wire-dictionary.json"

type testDictionary struct {
	Types map[string]testType `json:"types"`
}

type testType struct {
	Kind     string        `json:"kind"`
	Impl     string        `json:"impl"`
	Variants []testVariant `json:"variants"`
	Fields   []testField   `json:"fields"`
	Reserved []uint64      `json:"reserved"`
}

type testVariant struct {
	ID     *uint64     `json:"id"`
	Name   string      `json:"name"`
	Shape  string      `json:"shape"`
	Fields []testField `json:"fields"`
}

type testField struct {
	ID        *uint64          `json:"id"`
	NumericID *uint64          `json:"numeric_id"`
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	Serde     []testSerdeEntry `json:"serde"`
}

type testSerdeEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type testSchemaOverride struct {
	Type       string      `json:"type"`
	Variant    string      `json:"variant"`
	Before     []testField `json:"before"`
	After      []testField `json:"after"`
	Reason     string      `json:"reason"`
	RustSource string      `json:"rust_source"`
}

func loadTestSchemaOverrides(t *testing.T) []testSchemaOverride {
	t.Helper()
	data, err := os.ReadFile("gen/overrides.json")
	if err != nil {
		t.Fatalf("read wire schema overrides: %v", err)
	}
	var overrides []testSchemaOverride
	if err := json.Unmarshal(data, &overrides); err != nil {
		t.Fatalf("decode wire schema overrides: %v", err)
	}
	return overrides
}

func loadDictionary(t *testing.T) testDictionary {
	t.Helper()
	data, err := os.ReadFile(dictionaryPath)
	if err != nil {
		t.Fatalf("read wire dictionary: %v", err)
	}
	var dictionary testDictionary
	if err := json.Unmarshal(data, &dictionary); err != nil {
		t.Fatalf("decode wire dictionary: %v", err)
	}
	return dictionary
}

func TestTablesMatchWireDictionary(t *testing.T) {
	dictionary := loadDictionary(t)
	overrides := loadTestSchemaOverrides(t)
	want := make(map[string]schema, len(dictionary.Types))
	for name, source := range dictionary.Types {
		expected, err := expectedSchema(name, source, overrides)
		if err != nil {
			t.Fatal(err)
		}
		want[name] = expected
	}
	if !reflect.DeepEqual(tables, want) {
		t.Errorf("generated tables differ from dictionary (got %d types, want %d)", len(tables), len(want))
		for name, expected := range want {
			actual, ok := tables[name]
			if !ok {
				t.Errorf("generated table %q is missing", name)
				continue
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Errorf("generated table %q differs from dictionary", name)
			}
		}
		for name := range tables {
			if _, ok := want[name]; !ok {
				t.Errorf("generated table %q is absent from dictionary", name)
			}
		}
	}
}

func TestOperationSchemaIntegrity(t *testing.T) {
	for _, rootName := range []string{"DbRequest", "DbResponse"} {
		root, ok := tables[rootName]
		if !ok {
			t.Fatalf("operation root table %q is missing", rootName)
		}
		if root.Kind != "enum" || len(root.Variants) == 0 {
			t.Fatalf("operation root %q has no enum variants", rootName)
		}

		ids := sortedMemberIDs(root.Variants)
		for _, id := range ids {
			variant := root.Variants[id]
			if variant.Name == "" {
				t.Errorf("%s operation %d has no name", rootName, id)
			}
			if variant.Kind == "unit" {
				continue
			}
			if len(variant.Fields) == 0 {
				t.Errorf("%s operation %q (%d) has no payload fields", rootName, variant.Name, id)
			}
			for fieldID, field := range variant.Fields {
				if field.Name == "" || field.Type == "" {
					t.Errorf("%s operation %q field %d is incomplete", rootName, variant.Name, fieldID)
				}
				for _, referenced := range referencedSchemaNames(field.Type) {
					if _, exists := tables[referenced]; !exists && !isPrimitiveWireType(referenced) {
						t.Errorf("%s operation %q field %q references missing schema table %q", rootName, variant.Name, field.Name, referenced)
					}
				}
			}
		}
		for id := range root.Reserved {
			if _, present := root.Variants[id]; present {
				t.Errorf("%s reserved operation id %d is also populated", rootName, id)
			}
		}
	}
}

func TestOperationCodecs(t *testing.T) {
	for _, rootName := range []string{"DbRequest", "DbResponse"} {
		root := tables[rootName]
		for _, id := range sortedMemberIDs(root.Variants) {
			variant := root.Variants[id]
			t.Run(rootName+"/"+variant.Name, func(t *testing.T) {
				valid, err := validOperationTree(rootName, id, variant)
				if err != nil {
					t.Fatalf("no valid sample for operation %q: %v", variant.Name, err)
				}
				var encoded []byte
				if rootName == "DbRequest" {
					encoded, err = EncodeRequest(valid)
				} else {
					encoded, err = msgpack.Encode(valid)
				}
				if err != nil {
					t.Fatalf("encode valid operation: %v", err)
				}
				var decoded any
				if rootName == "DbRequest" {
					decoded, err = DecodeRequest(encoded)
				} else {
					decoded, err = DecodeResponse(encoded)
				}
				if err != nil {
					t.Fatalf("decode valid operation: %v", err)
				}
				if !reflect.DeepEqual(decoded, valid) {
					t.Fatalf("codec round trip changed tree: got %#v, want %#v", decoded, valid)
				}

				malformedCases := []struct {
					name string
					tree any
				}{{name: "wrong-payload-type", tree: malformedOperationTree(id, variant)}}
				if variant.Kind == "struct" && hasRequiredField(variant.Fields) {
					malformedCases = append(malformedCases, struct {
						name string
						tree any
					}{name: "missing-required-fields", tree: msgpack.Map{{Key: id, Value: msgpack.Map{}}}})
				}
				for _, malformed := range malformedCases {
					if rootName == "DbRequest" {
						if _, err := EncodeRequest(malformed.tree); err == nil {
							t.Errorf("EncodeRequest accepted %s", malformed.name)
						}
					}
					body, encodeErr := msgpack.Encode(malformed.tree)
					if encodeErr != nil {
						t.Fatalf("msgpack.Encode(%s) error: %v", malformed.name, encodeErr)
					}
					if rootName == "DbRequest" {
						if _, err := DecodeRequest(body); err == nil {
							t.Errorf("DecodeRequest accepted %s", malformed.name)
						}
					} else if _, err := DecodeResponse(body); err == nil {
						t.Errorf("DecodeResponse accepted %s", malformed.name)
					}
				}
			})
		}
	}
}

func validOperationTree(rootName string, id uint64, variant member) (any, error) {
	if variant.Kind == "unit" {
		return id, nil
	}
	if rootName == "DbResponse" && id == 14 {
		fault := tables["WireFault"]
		return msgpack.Map{{Key: id, Value: faultValue(fault)}}, nil
	}
	if rootName == "DbResponse" && id == 27 {
		record, err := validTypedQueryRecord()
		if err != nil {
			return nil, err
		}
		return msgpack.Map{{Key: id, Value: msgpack.Map{{Key: uint64(0), Value: record}}}}, nil
	}
	payload, err := validMemberValue(variant, rootName+"."+variant.Name, make(map[string]bool), 0)
	if err != nil {
		return nil, err
	}
	return msgpack.Map{{Key: id, Value: payload}}, nil
}

func validTypedQueryRecord() (any, error) {
	encoded, err := hex.DecodeString("810587000101a16d020303dc0020000000000000000000000000000000000000000000000000000000000000000004a76170706c69656405050609")
	if err != nil {
		return nil, err
	}
	return msgpack.Decode(encoded)
}

func validReadQuery() (any, error) {
	encoded, err := hex.DecodeString("8300a57573657273018200910001c2")
	if err != nil {
		return nil, err
	}
	return msgpack.Decode(encoded)
}

func firstUnitVariant(s schema) (uint64, bool) {
	for _, id := range sortedMemberIDs(s.Variants) {
		if s.Variants[id].Kind == "unit" {
			return id, true
		}
	}
	return 0, false
}

func faultValue(s schema) msgpack.Map {
	code, _ := firstUnitVariant(s)
	return msgpack.Map{{Key: uint64(0), Value: code}}
}

func hasRequiredField(fields map[uint64]member) bool {
	for _, field := range fields {
		if !field.Optional && !isOption(field.Type) {
			return true
		}
	}
	return false
}

func malformedOperationTree(id uint64, variant member) any {
	if variant.Kind == "unit" {
		return msgpack.Map{{Key: id, Value: uint64(1)}}
	}
	return msgpack.Map{{Key: id, Value: nil}}
}

func validMemberValue(field member, path string, active map[string]bool, depth int) (any, error) {
	if depth > 80 {
		return nil, fmt.Errorf("valid sample nesting exceeded at %s", path)
	}
	if strings.HasSuffix(path, "DbRequest.CreateCursor.query") {
		return validNamedValue("ReadQuery", path, active, depth+1)
	}
	if strings.HasSuffix(path, ".batch.id") || strings.HasSuffix(path, ".response.id") {
		return uint64(0), nil
	}
	typ := strings.TrimSpace(field.Type)
	if isOption(typ) || field.Optional {
		return nil, nil
	}
	if field.Kind == "unit" {
		return nil, nil
	}
	if field.Kind == "struct" {
		return validStructValue(field.Fields, path, active, depth+1)
	}
	if field.Kind == "newtype" {
		inner, ok := field.Fields[0]
		if !ok {
			return nil, fmt.Errorf("newtype %s has no member 0", path)
		}
		return validMemberValue(inner, path, active, depth+1)
	}
	if field.Kind == "tuple" {
		return validTupleValue(field.Fields, path, active, depth+1)
	}
	if typ == "RecordId" {
		if strings.HasSuffix(path, "DbRequest.GetRecord.key") {
			return make([]byte, 16), nil
		}
		return value.RecordID{}.String(), nil
	}
	if typ == "DVal" {
		return uint64(0), nil
	}
	if typ == "QueryValue" || typ == "Value<String>" {
		return "sample", nil
	}
	if typ == "bool" {
		return false, nil
	}
	if typ == "String" || typ == "str" || typ == "&str" {
		return "sample", nil
	}
	if typ == "f32" || typ == "f64" {
		return float64(0), nil
	}
	if strings.HasPrefix(typ, "u") && isIntegerType(typ) {
		return uint64(0), nil
	}
	if strings.HasPrefix(typ, "i") && isIntegerType(typ) {
		return int64(0), nil
	}
	if inner, ok := unwrapGeneric(typ, "Box"); ok {
		return validMemberValue(member{Type: inner}, path, active, depth+1)
	}
	if inner, ok := unwrapGeneric(typ, "Vec"); ok {
		if strings.TrimSpace(inner) == "u8" {
			return []byte{}, nil
		}
		if typ == "Vec<(String, [u8; 16])>" {
			return []any{[]any{"repo", make([]byte, 16)}}, nil
		}
		return []any{}, nil
	}
	if _, ok := unwrapGeneric(typ, "TSet"); ok {
		return []any{}, nil
	}
	if _, ok := genericArgs(typ, "TMap"); ok {
		return msgpack.Map{}, nil
	}
	if tuple, ok := tupleTypes(typ); ok {
		items := make([]any, len(tuple))
		for index, itemType := range tuple {
			value, err := validMemberValue(member{Type: itemType}, fmt.Sprintf("%s[%d]", path, index), active, depth+1)
			if err != nil {
				return nil, err
			}
			items[index] = value
		}
		return items, nil
	}
	if strings.HasPrefix(typ, "[") && strings.Contains(typ, ";") {
		if strings.HasPrefix(strings.TrimSpace(typ[1:]), "u8;") {
			end := strings.LastIndex(typ, "]")
			separator := strings.LastIndex(typ[:end], ";")
			count, err := strconv.Atoi(strings.TrimSpace(typ[separator+1 : end]))
			if err == nil {
				return make([]byte, count), nil
			}
		}
		return nil, fmt.Errorf("no valid sample for fixed array %s", typ)
	}
	if name := resolveSchemaName(typ); name != "" {
		if active[name] {
			return nil, fmt.Errorf("recursive sample schema %s at %s", name, path)
		}
		active[name] = true
		defer delete(active, name)
		return validNamedValue(name, path, active, depth+1)
	}
	if strings.Contains(typ, "<") {
		return nil, fmt.Errorf("no sample builder for generic %s at %s", typ, path)
	}
	if field.Kind == "bin" || typ == "bytes" || typ == "Bytes" {
		return []byte{}, nil
	}
	return "sample", nil
}

func validNamedValue(name, path string, active map[string]bool, depth int) (any, error) {
	if name == "TransactionInfo" {
		return msgpack.Map{
			{Key: uint64(0), Value: uint64(1)},
			{Key: uint64(1), Value: uint64(0)},
			{Key: uint64(5), Value: uint64(41)},
			{Key: uint64(6), Value: uint64(42)},
			{Key: uint64(7), Value: true},
			{Key: uint64(8), Value: uint64(0)},
		}, nil
	}
	if name == "QueryRecord" {
		return validTypedQueryRecord()
	}
	if name == "ReadQuery" {
		return validReadQuery()
	}
	if name == "VisibilityWait" || name == "VisibilityState" || name == "AuthKeyAlgorithm" {
		if unit, ok := firstUnitVariant(tables[name]); ok {
			return unit, nil
		}
		return "strict", nil
	}
	s := tables[name]
	switch s.Kind {
	case "struct":
		return validStructValue(s.Fields, path, active, depth+1)
	case "newtype":
		field, ok := s.Fields[0]
		if !ok {
			return nil, fmt.Errorf("named newtype %s has no member 0", name)
		}
		return validMemberValue(field, path, active, depth+1)
	case "enum":
		ids := sortedMemberIDs(s.Variants)
		for _, id := range ids {
			variant := s.Variants[id]
			if variant.Kind == "unit" {
				return id, nil
			}
			payload, err := validMemberValue(variant, path+"."+variant.Name, active, depth+1)
			if err == nil {
				return msgpack.Map{{Key: id, Value: payload}}, nil
			}
		}
		return nil, fmt.Errorf("named enum %s has no constructible variant", name)
	default:
		return nil, fmt.Errorf("named schema %s has unsupported kind %q", name, s.Kind)
	}
}

func validStructValue(fields map[uint64]member, path string, active map[string]bool, depth int) (msgpack.Map, error) {
	out := make(msgpack.Map, 0, len(fields))
	for _, id := range sortedMemberIDs(fields) {
		field := fields[id]
		if field.Optional || isOption(field.Type) {
			continue
		}
		item, err := validMemberValue(field, path+"."+field.Name, active, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, msgpack.Entry{Key: id, Value: item})
	}
	return out, nil
}

func validTupleValue(fields map[uint64]member, path string, active map[string]bool, depth int) ([]any, error) {
	items := make([]any, len(fields))
	for index := range items {
		field, ok := fields[uint64(index)]
		if !ok {
			return nil, fmt.Errorf("tuple %s is missing member %d", path, index)
		}
		item, err := validMemberValue(field, fmt.Sprintf("%s[%d]", path, index), active, depth+1)
		if err != nil {
			return nil, err
		}
		items[index] = item
	}
	return items, nil
}

func sortedMemberIDs(fields map[uint64]member) []uint64 {
	ids := make([]uint64, 0, len(fields))
	for id := range fields {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(left, right uint64) int {
		if left < right {
			return -1
		}
		if left > right {
			return 1
		}
		return 0
	})
	return ids
}

func applyTestSchemaOverrides(name string, source testType, overrides []testSchemaOverride) (testType, error) {
	for _, override := range overrides {
		if override.Type != name {
			continue
		}
		variantIndex := -1
		for index := range source.Variants {
			if source.Variants[index].Name == override.Variant {
				variantIndex = index
				break
			}
		}
		if variantIndex < 0 {
			return testType{}, testError(name+"."+override.Variant, "schema override variant is missing")
		}
		if strings.TrimSpace(override.Reason) == "" || strings.TrimSpace(override.RustSource) == "" {
			return testType{}, testError(name+"."+override.Variant, "schema override is missing reason or Rust source")
		}
		variant := &source.Variants[variantIndex]
		if !matchesTestOverrideFields(variant.Fields, override.Before) {
			return testType{}, testError(name+"."+variant.Name, "obsolete test data override: "+override.Reason+" (source "+override.RustSource+"); source fields no longer match")
		}
		variant.Fields = append([]testField(nil), override.After...)
	}
	return source, nil
}

func matchesTestOverrideFields(fields, expected []testField) bool {
	if len(fields) != len(expected) {
		return false
	}
	for index, field := range fields {
		id, expectedID := uint64(index), uint64(index)
		if field.ID != nil {
			id = *field.ID
		}
		if field.NumericID != nil {
			if field.ID != nil && *field.ID != *field.NumericID {
				return false
			}
			id = *field.NumericID
		}
		if expected[index].NumericID != nil {
			expectedID = *expected[index].NumericID
		}
		if id != expectedID || field.Name != expected[index].Name || field.Type != expected[index].Type || !matchesTestSerde(field.Serde, expected[index].Serde) {
			return false
		}
	}
	return true
}

func matchesTestSerde(actual, expected []testSerdeEntry) bool {
	if len(actual) != len(expected) {
		return false
	}
	for index := range actual {
		if actual[index].Name != expected[index].Name || actual[index].Value != expected[index].Value {
			return false
		}
	}
	return true
}

func expectedSchema(name string, source testType, overrides []testSchemaOverride) (schema, error) {
	var err error
	source, err = applyTestSchemaOverrides(name, source, overrides)
	if err != nil {
		return schema{}, err
	}
	variants := make(map[uint64]member, len(source.Variants))
	for index, variant := range source.Variants {
		id := uint64(index)
		if variant.ID != nil {
			id = *variant.ID
		}
		if _, duplicate := variants[id]; duplicate {
			return schema{}, testError(name, "duplicate variant id")
		}
		fields, err := expectedFields(name+"."+variant.Name, variant.Fields)
		if err != nil {
			return schema{}, err
		}
		variants[id] = member{Name: variant.Name, Kind: variant.Shape, Fields: fields}
	}
	fields, err := expectedFields(name, source.Fields)
	if err != nil {
		return schema{}, err
	}
	reserved := make(map[uint64]bool, len(source.Reserved))
	for _, id := range source.Reserved {
		reserved[id] = true
	}
	return schema{Kind: source.Kind, Impl: source.Impl, Variants: variants, Fields: fields, Reserved: reserved}, nil
}

func expectedFields(owner string, source []testField) (map[uint64]member, error) {
	fields := make(map[uint64]member, len(source))
	for index, field := range source {
		id := uint64(index)
		if field.ID != nil {
			id = *field.ID
		}
		if field.NumericID != nil {
			if field.ID != nil && *field.ID != *field.NumericID {
				return nil, testError(owner, "conflicting field ids")
			}
			id = *field.NumericID
		}
		if _, duplicate := fields[id]; duplicate {
			return nil, testError(owner, "duplicate field id")
		}
		optional := strings.HasPrefix(strings.TrimSpace(field.Type), "Option<")
		for _, attribute := range field.Serde {
			if attribute.Name == "default" {
				optional = true
			}
		}
		fields[id] = member{Name: field.Name, Type: field.Type, Optional: optional}
	}
	return fields, nil
}

func referencedSchemaNames(typeName string) []string {
	typeName = strings.TrimSpace(typeName)
	for strings.HasPrefix(typeName, "Option<") && strings.HasSuffix(typeName, ">") {
		typeName = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(typeName, "Option<"), ">"))
	}
	if strings.ContainsAny(typeName, "<>,[]() ") {
		return nil
	}
	if separator := strings.LastIndex(typeName, "::"); separator >= 0 {
		typeName = typeName[separator+2:]
	}
	return []string{typeName}
}

func isPrimitiveWireType(name string) bool {
	switch name {
	case "String", "bool", "u8", "u16", "u32", "u64", "u128", "usize", "i8", "i16", "i32", "i64", "i128", "isize", "f32", "f64":
		return true
	default:
		return false
	}
}

func testError(owner, message string) error {
	return &dictionaryTestError{owner: owner, message: message}
}

type dictionaryTestError struct {
	owner   string
	message string
}

func (err *dictionaryTestError) Error() string {
	return err.owner + ": " + err.message
}
