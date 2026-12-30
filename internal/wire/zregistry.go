package wire

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/adminwire"
	"github.com/shamir-db/shamir-db-go/internal/readwire"
	"github.com/shamir-db/shamir-db-go/internal/receipt"
	"github.com/shamir-db/shamir-db-go/internal/subscription"
	"github.com/shamir-db/shamir-db-go/internal/writewire"
)

//go:generate go run ./gen

// schema describes one named numeric wire type.
type schema struct {
	Kind     string
	Impl     string
	Variants map[uint64]member
	Fields   map[uint64]member
	Reserved map[uint64]bool
}

// member describes a numbered variant or field in a schema.
type member struct {
	Name     string
	Type     string
	Kind     string
	Fields   map[uint64]member
	Optional bool
}

var tables = map[string]schema{}

type validator func(any, func(string, any) error, int) error

type validatorRegistration struct {
	name     string
	owner    string
	validate validator
}

var (
	validatorRegistry      map[string]validator
	validatorOwners        map[string]string
	validatorRegistryError error
)

func buildValidatorRegistry(generatedTables map[string]schema, registrations []validatorRegistration) (map[string]validator, map[string]string, error) {
	registry := make(map[string]validator, len(generatedTables)+len(registrations))
	owners := make(map[string]string, len(generatedTables)+len(registrations))
	for _, registration := range registrations {
		if registration.name == "" {
			return nil, nil, fmt.Errorf("wire: validator name must not be empty")
		}
		if registration.validate == nil {
			return nil, nil, fmt.Errorf("wire: validator for %q is nil", registration.name)
		}
		if _, duplicate := registry[registration.name]; duplicate {
			return nil, nil, fmt.Errorf("wire: duplicate validator registration for %q", registration.name)
		}
		registry[registration.name] = registration.validate
		owners[registration.name] = registration.owner
	}
	for name := range generatedTables {
		if _, registered := registry[name]; registered {
			continue
		}
		registeredName := name
		registry[name] = func(input any, _ func(string, any) error, depth int) error {
			return validateNamed(registeredName, input, depth)
		}
		owners[name] = "generated"
	}
	return registry, owners, nil
}

func init() {
	var registrations []validatorRegistration
	add := func(owner string, validate validator, names ...string) {
		for _, name := range names {
			registrations = append(registrations, validatorRegistration{name: name, owner: owner, validate: validate})
		}
	}
	addNamed := func(owner string, validate func(string, any, func(string, any) error) error, names ...string) {
		for _, name := range names {
			registeredName := name
			add(owner, func(input any, nested func(string, any) error, _ int) error {
				return validate(registeredName, input, nested)
			}, name)
		}
	}
	add("root", func(input any, _ func(string, any) error, _ int) error {
		_, err := validateRoot("DbRequest", input, true)
		return err
	}, "DbRequest")
	add("root", func(input any, _ func(string, any) error, _ int) error {
		_, err := validateRoot("DbResponse", input, true)
		return err
	}, "DbResponse")

	addNamed("adminwire", adminwire.Validate,
		"NumDto", "FieldRuleDto", "ConstraintsDto", "CompareDto", "ForeignKeyDto", "CreateIndexOp", "DurabilityOverride",
		"SeedCatalogueLiveStatus", "SeedRepositoryLiveStatus", "ListActivityReq", "ListShapeStatsReq", "ResetShapeStatsReq", "TransactionInfo",
		"TransactionAbortReason", "TransactionStatus", "InternerDelta", "ActivityScope", "ActivityKind",
		"FkAction", "PushKind", "WalCommitTier", "RetentionOverflow", "ReplicationServe", "RequestEnvelope",
		"ResponseEnvelope", "ErrorEnvelope", "PushEnvelope")
	addNamed("readwire", readwire.Validate,
		"Filter", "FilterValue", "FnCall", "ReadQuery", "QueryRecord", "QueryResult", "QueryResultValue", "Select",
		"SelectItem", "SelectExpr", "SelectExprValue", "GroupBy", "AggregateField", "AggFunc", "OrderBy", "OrderByItem",
		"OrderDirection", "NullsOrder", "At", "Temporal", "Pagination", "QueryStats", "ExplainPlan", "PlanType",
		"CorruptRecordRef", "PaginationInfo", "FieldTarget", "FilterExprOp", "ValueCompareOp")
	addNamed("writewire", writewire.Validate,
		"BatchOp", "BatchRequest", "BatchResponse", "BatchLimits", "QueryEntry", "SubBatchOp", "ForEachOp", "InsertOp",
		"UpdateOp", "SetOp", "DeleteOp", "InsertSelect", "UpdateSelect", "DeleteSelect", "InsertConflict",
		"ConflictAction", "UpdateReturnMode", "InsertedRecord", "TableRef", "SubscribeGrant", "UnsubscribeGrant")
	addNamed("receipt", receipt.Validate,
		"TypedReplyDto", "ReplyTypeId", "SeedSubscriptionLiveStatus", "SeedStatusRow", "SubscriptionCatalogueRow", "BindingDestination",
		"SeedReceiptRow", "SeedIdentityRow", "ListSubscriptionsReceipt", "ListPublicationsReceipt", "PublicationCatalogueRow",
		"PublicationScope", "RepoReceiptDto", "DescribeRepoReceipt", "AlterRepoDurabilityReceipt", "RepoDurability",
		"AccessReceiptDto", "AccessAckReceipt", "AccessTreeReceipt", "AccessTreeNode", "AccessPrincipals", "AccessPrincipal",
		"AccessGroup", "ChmodAckReceipt", "ChownAckReceipt", "ChgrpAckReceipt", "FunctionValidatorReceiptDto",
		"DescribeFunctionReceipt", "DescribeFunctionTier", "DescribeFunctionState", "ListValidatorsReceipt", "ValidatorBindingRow",
		"ValidatorBindingDto", "BufferConfigReceipt", "SchemaReceiptDto", "SchemaGetReceipt", "SchemaMutationReceipt",
		"DescribeTableReceipt", "ListIndexesReceipt", "SchemaIndexEntry", "ListDirectoryReceipt", "UserDirectoryEntry",
		"FunctionDirectoryEntry", "ValidatorDirectoryEntry", "BackupReceiptDto", "StartBackupReceipt", "StatusBackupReceipt",
		"CancelBackupReceipt", "BackupProgress", "BackupRepoProgress", "BackupSchedule", "BackupScheduleLastRun",
		"BackupScheduleRuns", "DictionaryReceipt", "DictionaryDumpReceipt", "DictionaryTouchReceipt")
	addNamed("subscription", func(name string, input any, _ func(string, any) error) error {
		return subscription.Validate(name, input)
	}, "SubscriptionPush", "SubscriptionData", "SubscriptionRecord", "SubscriptionKeyRecord", "SubscriptionResultValue")
	add("fault", func(input any, _ func(string, any) error, _ int) error { return validateStrictFault(input) }, "WireFault")
	add("scalar-slot", func(input any, _ func(string, any) error, _ int) error {
		if _, ok := input.(uint64); !ok {
			return typeError("slot", "uint64", input)
		}
		return nil
	}, "OutputSlot", "BindingSlot", "OpSlot")
	addNamed("generated", func(name string, input any, _ func(string, any) error) error { return validateNamed(name, input, 0) },
		"ExportStartReceipt", "ExportStatusReceipt", "ExportCancelReceipt", "ChangesSinceResponse", "SchemaMigrationApplyResult",
		"SchemaMigrationPlanResult", "SchemaMigrationStatusResult", "BufferConfigDto", "Retention", "ResourceRef", "DdlOpState", "ReplicatedEvent")

	validatorRegistry, validatorOwners, validatorRegistryError = buildValidatorRegistry(tables, registrations)
	if validatorRegistryError != nil {
		validatorRegistry = map[string]validator{}
		validatorOwners = map[string]string{}
	}
	subscription.SetKnownFaultCode(KnownFaultCode)
	receipt.SetTypedPayloadName(typedReplyPayloadName)
}

var rustTypedReplyPayloadNames = map[uint64]string{
	0: "ExportStartReceipt", 1: "ExportStatusReceipt", 2: "ExportCancelReceipt",
	4: "ChangesSinceResponse", 5: "SchemaMigrationApplyResult", 6: "SchemaMigrationPlanResult",
	7: "SchemaMigrationStatusResult", 8: "SeedSubscriptionLiveStatus", 11: "ListSubscriptionsReceipt",
	12: "ListPublicationsReceipt", 13: "ListIndexesReceipt", 15: "RepoReceiptDto", 16: "AccessReceiptDto",
	17: "FunctionValidatorReceiptDto", 18: "SchemaReceiptDto", 20: "BufferConfigReceipt", 21: "DictionaryReceipt",
	25: "DescribeTableReceipt", 26: "ListDirectoryReceipt", 27: "BackupReceiptDto",
}

func typedReplyPayloadName(id uint64) (string, bool) {
	if replyType, ok := tables["ReplyTypeId"]; ok {
		replyVariant, exists := replyType.Variants[id]
		if !exists {
			return "", false
		}
		if _, exists := tables[replyVariant.Name]; exists {
			return replyVariant.Name, true
		}
		if typedReply, exists := tables["TypedReplyDto"]; exists {
			for _, variant := range typedReply.Variants {
				if variant.Name != replyVariant.Name {
					continue
				}
				payload, hasPayload := variant.Fields[0]
				if hasPayload && payload.Type != "" {
					if _, exists := tables[payload.Type]; exists {
						return payload.Type, true
					}
				}
			}
		}
		return "", false
	}
	name, ok := rustTypedReplyPayloadNames[id]
	return name, ok
}

// KnownFaultCode reports whether code is in the stable numeric fault namespace.
func KnownFaultCode(code uint64) bool { return knownFaultCode(code) }
func registeredValidator(name string) (validator, bool) {
	validate, ok := validatorRegistry[name]
	return validate, ok
}
func registeredOwner(name string) string { return validatorOwners[name] }
