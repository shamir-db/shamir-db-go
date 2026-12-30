package wire

import (
	"errors"
	"fmt"
	"math"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire/gen/wireclass"
	"github.com/shamir-db/shamir-db-go/value"
)

// ClassifyError returns the stable protocol classification of a decode failure.
func ClassifyError(typeName string, body []byte, err error) string {
	return wireclass.ClassifyError(typeName, body, err)
}

// ErrNoFamilyRunner indicates that no decoder is registered for a family/type pair.
var ErrNoFamilyRunner = errors.New("wire: no decoder for family/type")

// EncodeRequest validates and canonically encodes a numeric DbRequest tree.
func EncodeRequest(v any) ([]byte, error) {
	wireValue, err := normalizeInput(v, 0)
	if err != nil {
		return nil, err
	}
	validated, err := validateRoot("DbRequest", wireValue, false)
	if err != nil {
		return nil, err
	}
	return msgpack.Encode(validated)
}

// EncodeBatchRequest validates and canonically encodes an independent BatchRequest tree.
func EncodeBatchRequest(v any) ([]byte, error) {
	wireValue, err := normalizeInput(v, 0)
	if err != nil {
		return nil, err
	}
	if err := validateRegistered("BatchRequest", wireValue, 0); err != nil {
		return nil, err
	}
	return msgpack.Encode(wireValue)
}

func DecodeRequest(body []byte) (any, error)  { return DecodeFamily("root", "DbRequest", body) }
func DecodeResponse(body []byte) (any, error) { return DecodeFamily("root", "DbResponse", body) }

// DecodeFamily validates a numeric wire value and returns its canonical tree.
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
	if isReplyType(typeName) {
		decoded, err = canonicalReply(typeName, decoded)
		if err != nil {
			return nil, err
		}
	}
	return decodeFamilyValue(family, typeName, decoded)
}

func validateFamilyDispatch(family, typeName string) error {
	owner := registeredOwner(typeName)
	hasOwner := owner != ""
	accepted := false
	switch family {
	case "root":
		accepted = typeName == "DbRequest" || typeName == "DbResponse"
	case "admin":
		accepted = owner == "adminwire" || owner == "generated"
	case "write":
		accepted = owner == "writewire" || owner == "generated"
	case "batch":
		accepted = owner == "writewire" || owner == "receipt" || owner == "generated" || typeName == "DVal"
	case "Select":
		accepted = typeName == "Select" || typeName == "SelectItem"
	case "read":
		accepted = owner == "readwire" || owner == "generated" || typeName == "AlterSubscriptionOp" || typeName == "DdlOpKind"
	case "replication":
		accepted = typeName == "ReplicatedEvent" && owner == "generated"
	case "reject":
		accepted = hasOwner
	case "subscription":
		accepted = owner == "subscription"
	case "session-envelope":
		accepted = typeName == "RequestEnvelope" || typeName == "ResponseEnvelope" || typeName == "ErrorEnvelope" || typeName == "PushEnvelope"
	case "scalar":
		accepted = typeName == "RecordId" || typeName == "FieldId" || typeName == "QueryValue" || typeName == "DVal" || isScalarType(typeName)
	case "RecordId", "FieldId":
		accepted = family == typeName
	case "ByteBuf":
		accepted = typeName == "serde_bytes::ByteBuf"
	case "QueryValue", "DVal":
		accepted = family == typeName || family == "batch" && typeName == "DVal"
	case "errors", "WireFault":
		accepted = typeName == "WireFault"
	default:
		accepted = family == typeName && (hasOwner || isScalarType(typeName))
	}
	if !accepted {
		return fmt.Errorf("%w: family %q type %q", ErrNoFamilyRunner, family, typeName)
	}
	return nil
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
		if err := validateRegistered(typeName, input, 0); err != nil {
			return nil, err
		}
		return input, nil
	}
	switch typeName {
	case "DbRequest", "DbResponse":
		if family != "root" {
			return nil, wrongFamily(family, typeName)
		}
		return validateRoot(typeName, input, typeName != "DbRequest")
	case "RequestEnvelope", "ResponseEnvelope", "ErrorEnvelope", "PushEnvelope":
		if family != "session-envelope" {
			return nil, wrongFamily(family, typeName)
		}
		if err := validateRegistered(typeName, input, 0); err != nil {
			return nil, err
		}
		return input, nil
	case "RecordId":
		if family != "RecordId" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		if err := validateNestedType(typeName, input, 0); err != nil {
			return nil, err
		}
		return input, nil
	case "FieldId":
		if family != "FieldId" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		if err := validateNestedType(typeName, input, 0); err != nil {
			return nil, err
		}
		return input, nil
	case "QueryValue":
		if family != "QueryValue" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		if _, err := value.FromWire(input); err != nil {
			return nil, fmt.Errorf("wire: invalid QueryValue: %w", err)
		}
		return input, nil
	case "DVal":
		if family != "DVal" && family != "batch" && family != "scalar" {
			return nil, wrongFamily(family, typeName)
		}
		if _, err := value.DocumentFromWire(input); err != nil {
			return nil, fmt.Errorf("wire: invalid DVal: %w", err)
		}
		return input, nil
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
	if family == "Select" && typeName != "Select" && typeName != "SelectItem" {
		return nil, wrongFamily(family, typeName)
	}
	if family == "replication" && typeName != "ReplicatedEvent" {
		return nil, wrongFamily(family, typeName)
	}
	if family != "reject" && family != "Select" && family != "replication" && family != typeName && !familyAllowsOwner(family, registeredOwner(typeName), typeName) {
		return nil, wrongFamily(family, typeName)
	}
	if err := validateRegistered(typeName, input, 0); err != nil {
		return nil, err
	}
	return input, nil
}

func familyAllowsOwner(family, owner, typeName string) bool {
	switch family {
	case "admin":
		return owner == "adminwire" || owner == "generated"
	case "write":
		return owner == "writewire" || owner == "generated"
	case "batch":
		return owner == "writewire" || owner == "receipt" || owner == "generated"
	case "read":
		return owner == "readwire" || owner == "generated" || typeName == "AlterSubscriptionOp" || typeName == "DdlOpKind"
	case "subscription":
		return owner == "subscription"
	}
	return false
}

func validateRegistered(typeName string, input any, depth int) error {
	if depth > maxNestedDepth {
		return errors.New("wire: nesting limit exceeded")
	}
	if typeName == "DbRequest" || typeName == "DbResponse" {
		_, err := validateRootDepth(typeName, input, false, depth)
		return err
	}
	if owner := registeredOwner(typeName); owner == "generated" {
		return validateNamed(typeName, input, depth)
	}
	validate, ok := registeredValidator(typeName)
	if !ok {
		return fmt.Errorf("wire: unsupported type %q", typeName)
	}
	return validate(input, func(name string, nested any) error {
		return validateNestedType(name, nested, depth+1)
	}, depth)
}

func wrongFamily(family, typeName string) error {
	return fmt.Errorf("wire: type %q is not in family %q", typeName, family)
}
func validateNestedType(name string, input any, depth int) error {
	if depth > maxNestedDepth {
		return fmt.Errorf("wire: nesting limit exceeded")
	}
	if name == "bool" {
		if _, ok := input.(bool); !ok {
			return typeError(name, "bool", input)
		}
		return nil
	}
	if isScalarType(name) {
		return validateScalar(name, input)
	}
	if name == "QueryValue" {
		_, err := value.FromWire(input)
		return err
	}
	if name == "DVal" {
		_, err := value.DocumentFromWire(input)
		return err
	}
	if name == "RecordId" {
		if b, ok := input.([]byte); ok && len(b) == 16 {
			return nil
		}
		return fmt.Errorf("wire: RecordId must be a 16-byte MessagePack bin")
	}
	if name == "FieldId" {
		id, ok := input.(uint64)
		if !ok || id == 0 {
			return fmt.Errorf("wire: FieldId must be a nonzero unsigned integer")
		}
		return nil
	}
	if name == "DbRequest" || name == "DbResponse" {
		_, err := validateRootDepth(name, input, false, depth)
		return err
	}
	return validateRegistered(name, input, depth)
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

func validateRoot(name string, input any, normalizeUnit bool) (any, error) {
	return validateRootDepth(name, input, normalizeUnit, 0)
}

func validateRootDepth(name string, input any, normalizeUnit bool, depth int) (any, error) {
	if depth > maxNestedDepth {
		return nil, errors.New("wire: nesting limit exceeded")
	}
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
	if err := validateMember(variant, root[0].Value, name+"."+variant.Name, depth); err != nil {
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

func isReplyType(name string) bool { return name == "DbResponse" || replyTypes[name] }

var replyTypes = map[string]bool{
	"BatchResponse": true, "QueryRecord": true, "QueryResult": true, "QueryResultValue": true, "QueryStats": true,
	"PaginationInfo": true, "ExplainPlan": true, "ActivityPage": true, "ShapeStatsPage": true, "TypedReplyDto": true,
	"SeedSubscriptionLiveStatus": true, "SeedStatusRow": true, "SubscriptionCatalogueRow": true, "ListSubscriptionsReceipt": true,
	"ListPublicationsReceipt": true, "PublicationCatalogueRow": true, "RepoReceiptDto": true, "DescribeRepoReceipt": true,
	"AlterRepoDurabilityReceipt": true, "RepoDurability": true, "AccessReceiptDto": true, "AccessAckReceipt": true,
	"AccessTreeReceipt": true, "AccessTreeNode": true, "AccessPrincipals": true, "AccessPrincipal": true, "AccessGroup": true,
	"ChmodAckReceipt": true, "ChownAckReceipt": true, "ChgrpAckReceipt": true, "FunctionValidatorReceiptDto": true,
	"DescribeFunctionReceipt": true, "DescribeFunctionTier": true, "DescribeFunctionState": true, "ListValidatorsReceipt": true,
	"ValidatorBindingRow": true, "ValidatorBindingDto": true, "BufferConfigReceipt": true, "SchemaReceiptDto": true,
	"SchemaGetReceipt": true, "SchemaMutationReceipt": true, "DescribeTableReceipt": true, "ListIndexesReceipt": true,
	"SchemaIndexEntry": true, "ListDirectoryReceipt": true, "UserDirectoryEntry": true, "FunctionDirectoryEntry": true,
	"ValidatorDirectoryEntry": true, "BackupReceiptDto": true, "StartBackupReceipt": true, "StatusBackupReceipt": true,
	"CancelBackupReceipt": true, "BackupProgress": true, "BackupRepoProgress": true, "BackupSchedule": true,
	"BackupScheduleLastRun": true, "BackupScheduleRuns": true, "DictionaryReceipt": true, "DictionaryDumpReceipt": true,
	"DictionaryTouchReceipt": true, "ExportStartReceipt": true, "ExportStatusReceipt": true, "ExportCancelReceipt": true,
	"ChangesSinceResponse": true, "SchemaMigrationApplyResult": true, "SchemaMigrationPlanResult": true,
	"SchemaMigrationStatusResult": true, "SeedRepositoryLiveStatus": true, "SeedCatalogueLiveStatus": true,
}

// DecodePush decodes one numeric subscription push.
func DecodePush(body []byte) (any, error)             { return decodeSubscriptionBody("SubscriptionPush", body) }
func DecodeSubscriptionPush(body []byte) (any, error) { return DecodePush(body) }
func DecodeSubscriptionData(body []byte) (any, error) {
	return decodeSubscriptionBody("SubscriptionData", body)
}
func DecodeSubscriptionResultValue(body []byte) (any, error) {
	return decodeSubscriptionBody("SubscriptionResultValue", body)
}
func decodeSubscriptionBody(typeName string, body []byte) (any, error) {
	input, err := msgpack.Decode(body)
	if err != nil {
		return nil, err
	}
	if err := validateRegistered(typeName, input, 0); err != nil {
		return nil, err
	}
	return input, nil
}
