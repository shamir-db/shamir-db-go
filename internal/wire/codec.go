package wire

import (
	"errors"
	"fmt"
	"math"

	"github.com/shamir-db/shamir-db-go/internal/adminwire"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/readwire"
	"github.com/shamir-db/shamir-db-go/internal/receipt"
	"github.com/shamir-db/shamir-db-go/internal/subscription"
	"github.com/shamir-db/shamir-db-go/internal/writewire"
	"github.com/shamir-db/shamir-db-go/value"
)

// ErrNoFamilyRunner indicates that no decoder is registered for a family/type pair.
var ErrNoFamilyRunner = errors.New("wire: no decoder for family/type")

// EncodeRequest validates and canonically encodes a numeric DbRequest tree.
func EncodeRequest(v any) ([]byte, error) {
	wireValue, err := normalizeInput(v, 0)
	if err != nil {
		return nil, err
	}
	normalized, err := validateRoot("DbRequest", wireValue, true)
	if err != nil {
		return nil, err
	}
	return msgpack.Encode(normalized)
}

// EncodeBatchRequest validates and canonically encodes an independent BatchRequest tree.
func EncodeBatchRequest(v any) ([]byte, error) {
	wireValue, err := normalizeInput(v, 0)
	if err != nil {
		return nil, err
	}
	if err := writewire.Validate("BatchRequest", wireValue, validateNested); err != nil {
		return nil, err
	}
	return msgpack.Encode(wireValue)
}

// DecodeRequest decodes one strict numeric DbRequest. Unit variants represented
// by the tolerated {id:nil} form are returned as their canonical bare id.
func DecodeRequest(body []byte) (any, error) {
	return DecodeFamily("root", "DbRequest", body)
}

// DecodeResponse decodes one strict numeric DbResponse. DbResponse::Error uses
// its forward-compatible fault validation; standalone and nested WireFaults are strict.
func DecodeResponse(body []byte) (any, error) {
	return DecodeFamily("root", "DbResponse", body)
}

// DecodeFamily strictly decodes a numeric wire value selected by its family and
// exact Rust type name. No reflection or generic unknown-type fallback is used.
func DecodeFamily(family, typeName string, body []byte) (any, error) {
	if family == "" || typeName == "" {
		return nil, fmt.Errorf("wire: family and type name are required")
	}
	if err := validateFamilyDispatch(family, typeName); err != nil {
		return nil, err
	}
	decoded, err := msgpack.Decode(body)
	if err != nil {
		return nil, err
	}
	return decodeFamilyValue(family, typeName, decoded)
}

func decodeSubscriptionValue(typeName string, input any) (any, error) {
	if err := subscription.Validate(typeName, input); err != nil {
		return nil, err
	}
	return input, nil
}

func validateFamilyDispatch(family, typeName string) error {
	handled := false
	switch family {
	case "root":
		handled = typeName == "DbRequest" || typeName == "DbResponse"
	case "admin":
		handled = adminwire.Handles(typeName) || hasGeneratedType(typeName)
	case "write":
		handled = writewire.Handles(typeName) || hasGeneratedType(typeName)
	case "batch":
		handled = writewire.Handles(typeName) || receipt.Handles(typeName) || typeName == "DVal" || hasGeneratedType(typeName)
	case "Select":
		handled = typeName == "Select" || typeName == "SelectItem"
	case "read":
		handled = readwire.Handles(typeName) || hasGeneratedType(typeName)
	case "replication":
		handled = typeName == "ReplicatedEvent" && hasGeneratedType(typeName)
	case "reject":
		handled = isSubscriptionType(typeName) || adminwire.Handles(typeName) || writewire.Handles(typeName) || receipt.Handles(typeName) || readwire.Handles(typeName) || hasGeneratedType(typeName) || typeName == "WireFault"
	case "subscription":
		handled = isSubscriptionType(typeName)
	case "session-envelope":
		handled = typeName == "RequestEnvelope" || typeName == "ResponseEnvelope" || typeName == "ErrorEnvelope" || typeName == "PushEnvelope"
	case "scalar":
		handled = typeName == "RecordId" || typeName == "FieldId" || typeName == "QueryValue" || typeName == "DVal" || isScalarType(typeName)
	case "RecordId", "FieldId":
		handled = family == typeName
	case "ByteBuf":
		handled = typeName == "serde_bytes::ByteBuf"
	case "QueryValue", "DVal":
		handled = family == typeName || family == "batch" && typeName == "DVal"
	case "errors", "WireFault":
		handled = typeName == "WireFault"
	}
	if !handled && family == typeName {
		handled = knownTypeRunner(typeName)
	}
	if !handled {
		return fmt.Errorf("%w: family %q type %q", ErrNoFamilyRunner, family, typeName)
	}
	return nil
}

func knownTypeRunner(name string) bool {
	return isSubscriptionType(name) || adminwire.Handles(name) || writewire.Handles(name) || receipt.Handles(name) || readwire.Handles(name) || hasGeneratedType(name) || name == "WireFault" || name == "RecordId" || name == "FieldId" || name == "QueryValue" || name == "DVal" || isScalarType(name)
}

func hasGeneratedType(name string) bool {
	_, ok := tables[name]
	return ok
}

func isScalarType(name string) bool {
	switch name {
	case "u64", "i64", "f32", "f64", "String", "serde_bytes::ByteBuf":
		return true
	default:
		return false
	}
}

func decodeFamilyValue(family, typeName string, input any) (any, error) {
	if (family == "reject" && isSubscriptionType(typeName)) || family == "subscription" {
		return decodeSubscriptionValue(typeName, input)
	}
	switch typeName {
	case "DbRequest", "DbResponse":
		if family != "root" {
			return nil, wrongFamily(family, typeName)
		}
		return validateRoot(typeName, input, true)
	case "SubscriptionPush", "SubscriptionData", "SubscriptionResultValue", "SubscriptionRecord", "SubscriptionKeyRecord":
		if family != typeName {
			return nil, wrongFamily(family, typeName)
		}
		return decodeSubscriptionValue(typeName, input)
	case "RequestEnvelope", "ResponseEnvelope", "ErrorEnvelope", "PushEnvelope":
		if family != "session-envelope" {
			return nil, wrongFamily(family, typeName)
		}
		if err := validateSessionEnvelope(typeName, input); err != nil {
			return nil, err
		}
		return input, nil
	case "RecordId":
		if family != "RecordId" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		bytes, ok := input.([]byte)
		if !ok || len(bytes) != 16 {
			return nil, fmt.Errorf("wire: RecordId must be a 16-byte MessagePack bin")
		}
		var id value.RecordID
		copy(id[:], bytes)
		return id, nil
	case "FieldId":
		if family != "FieldId" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		id, ok := input.(uint64)
		if !ok || id == 0 {
			return nil, fmt.Errorf("wire: FieldId must be a nonzero unsigned integer")
		}
		return value.FieldID(id), nil
	case "QueryValue":
		if family != "QueryValue" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		decoded, err := value.FromWire(input)
		if err != nil {
			return nil, fmt.Errorf("wire: invalid QueryValue: %w", err)
		}
		return decoded, nil
	case "DVal":
		if family != "DVal" && family != "batch" {
			return nil, wrongFamily(family, typeName)
		}
		decoded, err := value.DocumentFromWire(input)
		if err != nil {
			return nil, fmt.Errorf("wire: invalid DVal: %w", err)
		}
		return decoded, nil
	case "u64", "i64", "f32", "f64", "String", "serde_bytes::ByteBuf":
		if family != "scalar" && !(family == "ByteBuf" && typeName == "serde_bytes::ByteBuf") {
			return nil, wrongFamily(family, typeName)
		}
		if err := validateScalar(typeName, input); err != nil {
			return nil, err
		}
		return input, nil
	case "WireFault":
		if family != "errors" && family != "WireFault" && family != "reject" {
			return nil, wrongFamily(family, typeName)
		}
		if err := validateStrictFault(input); err != nil {
			return nil, err
		}
		return input, nil
	}

	if family == "admin" {
		if adminwire.Handles(typeName) {
			if err := adminwire.Validate(typeName, input, validateNested); err != nil {
				return nil, err
			}
			return input, nil
		}
		return validateNamedResult(typeName, input)
	}
	if family == "write" {
		if writewire.Handles(typeName) {
			if err := writewire.Validate(typeName, input, validateNested); err != nil {
				return nil, err
			}
			return input, nil
		}
		return validateNamedResult(typeName, input)
	}
	if family == "batch" {
		if writewire.Handles(typeName) {
			if err := writewire.Validate(typeName, input, validateNested); err != nil {
				return nil, err
			}
			return input, nil
		}
		if receipt.Handles(typeName) {
			if err := receipt.Validate(typeName, input, validateNested); err != nil {
				return nil, err
			}
			return input, nil
		}
		return validateNamedResult(typeName, input)
	}
	if family == "Select" {
		if typeName != "Select" && typeName != "SelectItem" {
			return nil, wrongFamily(family, typeName)
		}
		if err := readwire.Validate(typeName, input, validateNested); err != nil {
			return nil, err
		}
		return input, nil
	}
	if family == "read" {
		if readwire.Handles(typeName) {
			if err := readwire.Validate(typeName, input, validateNested); err != nil {
				return nil, err
			}
			return input, nil
		}
		return validateNamedResult(typeName, input)
	}
	if family == "replication" {
		if typeName != "ReplicatedEvent" {
			return nil, wrongFamily(family, typeName)
		}
		return validateNamedResult(typeName, input)
	}
	if family == "reject" {
		return validateKnownType(typeName, input)
	}
	if family != typeName {
		return nil, wrongFamily(family, typeName)
	}
	return validateKnownType(typeName, input)
}

func validateKnownType(typeName string, input any) (any, error) {
	if isSubscriptionType(typeName) {
		return decodeSubscriptionValue(typeName, input)
	}
	if adminwire.Handles(typeName) {
		if err := adminwire.Validate(typeName, input, validateNested); err != nil {
			return nil, err
		}
		return input, nil
	}
	if writewire.Handles(typeName) {
		if err := writewire.Validate(typeName, input, validateNested); err != nil {
			return nil, err
		}
		return input, nil
	}
	if receipt.Handles(typeName) {
		if err := receipt.Validate(typeName, input, validateNested); err != nil {
			return nil, err
		}
		return input, nil
	}
	if readwire.Handles(typeName) {
		if err := readwire.Validate(typeName, input, validateNested); err != nil {
			return nil, err
		}
		return input, nil
	}
	return validateNamedResult(typeName, input)
}

func validateNamedResult(typeName string, input any) (any, error) {
	if _, exists := tables[typeName]; !exists {
		return nil, fmt.Errorf("wire: unsupported generated type %q", typeName)
	}
	if err := validateNestedType(typeName, input, 0); err != nil {
		return nil, err
	}
	return input, nil
}

func wrongFamily(family, typeName string) error {
	return fmt.Errorf("wire: type %q is not in family %q", typeName, family)
}

func validateNested(name string, input any) error {
	return validateNestedType(name, input, 1)
}

func validateNestedType(name string, input any, depth int) error {
	if depth > maxNestedDepth {
		return fmt.Errorf("wire: nesting limit exceeded")
	}
	nested := func(child string, value any) error {
		return validateNestedType(child, value, depth+1)
	}
	if name == "WireFault" {
		return validateStrictFault(input)
	}
	if name == "QueryValue" {
		_, err := value.FromWire(input)
		return err
	}
	if name == "DVal" {
		_, err := value.DocumentFromWire(input)
		return err
	}
	if name == "FieldId" {
		id, ok := input.(uint64)
		if !ok || id == 0 {
			return fmt.Errorf("wire: FieldId must be a nonzero unsigned integer")
		}
		return nil
	}
	if name == "RecordId" {
		if text, ok := input.(string); ok {
			_, err := value.RecordIDFromWire(text)
			return err
		}
		if bytes, ok := input.([]byte); ok && len(bytes) == 16 {
			return nil
		}
		return fmt.Errorf("wire: RecordId must be a canonical string or 16-byte bin")
	}
	if err := validateScalar(name, input); name == "u64" || name == "i64" || name == "f32" || name == "f64" || name == "String" || name == "serde_bytes::ByteBuf" {
		return err
	}
	if name == "bool" {
		if _, ok := input.(bool); !ok {
			return typeError(name, "bool", input)
		}
		return nil
	}
	if adminwire.Handles(name) {
		return adminwire.Validate(name, input, nested)
	}
	if readwire.Handles(name) {
		return readwire.Validate(name, input, nested)
	}
	if writewire.Handles(name) {
		return writewire.Validate(name, input, nested)
	}
	if receipt.Handles(name) {
		return receipt.Validate(name, input, nested)
	}
	return validateNamed(name, input, depth)
}

func validateScalar(typeName string, input any) error {
	switch typeName {
	case "u64":
		if _, ok := input.(uint64); !ok {
			return typeError(typeName, "uint64", input)
		}
	case "i64":
		if _, ok := input.(int64); !ok {
			if n, ok := input.(uint64); !ok || n > math.MaxInt64 {
				return typeError(typeName, "int64", input)
			}
		}
	case "f32":
		if _, ok := input.(float32); !ok {
			return typeError(typeName, "float32", input)
		}
	case "f64":
		if _, ok := input.(float64); !ok {
			return typeError(typeName, "float64", input)
		}
	case "String":
		if _, ok := input.(string); !ok {
			return typeError(typeName, "string", input)
		}
	case "serde_bytes::ByteBuf":
		if _, ok := input.([]byte); !ok {
			return typeError(typeName, "MessagePack bin", input)
		}
	}
	return nil
}

func validateSessionEnvelope(typeName string, input any) error {
	items, ok := input.([]any)
	if !ok {
		return fmt.Errorf("wire: %s must be a positional array", typeName)
	}
	wantLength, wantRole := 0, uint64(0)
	switch typeName {
	case "RequestEnvelope":
		wantLength, wantRole = 4, 0
	case "ResponseEnvelope":
		wantLength, wantRole = 3, 1
	case "ErrorEnvelope":
		wantLength, wantRole = 3, 2
	case "PushEnvelope":
		wantLength, wantRole = 2, 3
	}
	if len(items) != wantLength {
		return fmt.Errorf("wire: %s has %d array items, want %d", typeName, len(items), wantLength)
	}
	role, ok := items[0].(uint64)
	if !ok || role != wantRole {
		return fmt.Errorf("wire: %s has invalid role", typeName)
	}
	if typeName == "PushEnvelope" {
		return subscription.Validate("SubscriptionPush", items[1])
	}
	if typeName == "RequestEnvelope" {
		id, ok := items[1].([]byte)
		if !ok || len(id) != 32 {
			return fmt.Errorf("wire: RequestEnvelope session id must be a 32-byte bin")
		}
		if err := validateRequestID(items[2]); err != nil {
			return err
		}
		if _, ok := items[3].([]byte); !ok {
			return fmt.Errorf("wire: RequestEnvelope request body must be a bin")
		}
		return nil
	}
	if err := validateRequestID(items[1]); err != nil {
		return err
	}
	if typeName == "ResponseEnvelope" {
		if _, ok := items[2].([]byte); !ok {
			return fmt.Errorf("wire: ResponseEnvelope response body must be a bin")
		}
		return nil
	}
	if _, ok := items[2].(string); !ok {
		return fmt.Errorf("wire: ErrorEnvelope error code must be a string")
	}
	return nil
}

func validateRequestID(input any) error {
	if input == nil {
		return nil
	}
	id, ok := input.(uint64)
	if !ok || id > math.MaxUint32 {
		return fmt.Errorf("wire: request id must be nil or a u32")
	}
	return nil
}

func validateRoot(name string, input any, normalizeUnit bool) (any, error) {
	table, ok := tables[name]
	if !ok {
		return nil, fmt.Errorf("wire: generated schema %q is missing", name)
	}
	if table.Kind != "enum" {
		return nil, fmt.Errorf("wire: generated root %q is not an enum", name)
	}
	if id, ok := input.(uint64); ok {
		variant, exists := table.Variants[id]
		if !exists {
			return nil, invalidVariant(name, id, table)
		}
		if variant.Kind != "unit" {
			return nil, fmt.Errorf("wire: %s variant %d requires a payload", name, id)
		}
		return input, nil
	}
	root, ok := input.(msgpack.Map)
	if !ok || len(root) != 1 {
		return nil, fmt.Errorf("wire: %s must be a bare unit id or a one-entry numeric map", name)
	}
	id, ok := root[0].Key.(uint64)
	if !ok {
		return nil, fmt.Errorf("wire: %s variant id must be unsigned", name)
	}
	variant, exists := table.Variants[id]
	if !exists {
		return nil, invalidVariant(name, id, table)
	}
	if name == "DbResponse" && id == 14 {
		if err := validateFault(root[0].Value); err != nil {
			return nil, fmt.Errorf("wire: DbResponse::Error: %w", err)
		}
		return root, nil
	}
	if err := validateMember(variant, root[0].Value, name+"."+variant.Name, 0); err != nil {
		return nil, err
	}
	if normalizeUnit && variant.Kind == "unit" && root[0].Value == nil {
		return id, nil
	}
	return root, nil
}

func invalidVariant(name string, id uint64, table schema) error {
	if table.Reserved[id] {
		return fmt.Errorf("wire: %s variant id %d is reserved", name, id)
	}
	return fmt.Errorf("wire: unknown %s variant id %d", name, id)
}

// DecodePush decodes one numeric subscription push.
func DecodePush(body []byte) (any, error) {
	return decodeSubscriptionBody("SubscriptionPush", body)
}

// DecodeSubscriptionPush decodes the independent outer subscription push root.
func DecodeSubscriptionPush(body []byte) (any, error) { return DecodePush(body) }

// DecodeSubscriptionData decodes an independent SubscriptionData MessagePack root.
func DecodeSubscriptionData(body []byte) (any, error) {
	return decodeSubscriptionBody("SubscriptionData", body)
}

// DecodeSubscriptionResultValue decodes an independent SubscriptionResultValue root.
func DecodeSubscriptionResultValue(body []byte) (any, error) {
	return decodeSubscriptionBody("SubscriptionResultValue", body)
}

func decodeSubscriptionBody(typeName string, body []byte) (any, error) {
	input, err := msgpack.Decode(body)
	if err != nil {
		return nil, err
	}
	if err := subscription.Validate(typeName, input); err != nil {
		return nil, err
	}
	return input, nil
}
