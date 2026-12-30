package receipt

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// Canonical removes unrecognized fields from receipt-owned structures in a
// TypedReplyDto, canonicalizes delegated nested types, and then strictly
// validates the complete reply.
func Canonical(input any, nested func(string, any) (any, error)) (any, error) {
	id, payload, err := oneTagged(input, "TypedReplyDto")
	if err != nil {
		return nil, err
	}
	name, ok := typedPayloadName(id)
	if !ok {
		return nil, fmt.Errorf("receipt: unsupported TypedReplyDto identifier %d", id)
	}
	canonicalPayload, err := canonicalType(name, payload, nested)
	if err != nil {
		return nil, err
	}
	canonical := msgpack.Map{{Key: id, Value: canonicalPayload}}
	validateNested := func(name string, value any) error {
		if nested == nil {
			return fmt.Errorf("receipt: nested validator required for %s", name)
		}
		_, err := nested(name, value)
		return err
	}
	if err := Validate("TypedReplyDto", canonical, validateNested); err != nil {
		return nil, err
	}
	return canonical, nil
}

var typedPayloadNameResolver func(uint64) (string, bool)

// SetTypedPayloadName sets the generated TypedReplyDto identifier resolver.
func SetTypedPayloadName(resolve func(uint64) (string, bool)) {
	typedPayloadNameResolver = resolve
}

func typedPayloadName(id uint64) (string, bool) {
	if typedPayloadNameResolver == nil {
		return "", false
	}
	return typedPayloadNameResolver(id)
}

func canonicalType(name string, input any, nested func(string, any) (any, error)) (any, error) {
	if r, ok := canonicalRule(name); ok {
		return canonicalRuleValue(input, r, name, nested, 0)
	}
	switch name {
	case "RepoReceiptDto":
		return canonicalPair(input, name, map[uint64]string{0: "DescribeRepoReceipt", 1: "AlterRepoDurabilityReceipt"}, nested)
	case "AccessReceiptDto":
		return canonicalPair(input, name, map[uint64]string{0: "AccessTreeReceipt", 1: "ChmodAckReceipt", 2: "ChownAckReceipt", 3: "ChgrpAckReceipt"}, nested)
	case "FunctionValidatorReceiptDto":
		return canonicalPair(input, name, map[uint64]string{0: "DescribeFunctionReceipt", 1: "ListValidatorsReceipt"}, nested)
	case "SchemaReceiptDto":
		return canonicalPair(input, name, map[uint64]string{52: "SchemaMutationReceipt", 53: "SchemaMutationReceipt", 54: "SchemaMutationReceipt", 55: "SchemaGetReceipt"}, nested)
	case "ListDirectoryReceipt":
		return canonicalPair(input, name, map[uint64]string{4: "UserDirectoryEntry[]", 5: "FunctionDirectoryEntry[]", 6: "ValidatorDirectoryEntry[]", 7: "string[]"}, nested)
	case "BackupReceiptDto":
		return canonicalPair(input, name, map[uint64]string{0: "StartBackupReceipt", 1: "StatusBackupReceipt", 2: "CancelBackupReceipt"}, nested)
	case "SeedStatusRow":
		return canonicalTagged(input, name, map[uint64]string{0: "SeedRepositoryLiveStatus", 1: "SeedCatalogueLiveStatus"}, nested)
	case "DescribeFunctionState":
		return input, nil
	default:
		if nested == nil {
			return nil, fmt.Errorf("receipt: nested validator required for %s", name)
		}
		return nested(name, input)
	}
}

func canonicalRule(name string) (rule, bool) {
	switch name {
	case "SeedSubscriptionLiveStatus":
		return object(req(0, array(external("SeedStatusRow")))), true
	case "SubscriptionCatalogueRow":
		return subscriptionRow, true
	case "BindingDestination":
		return bindingDestination, true
	case "SeedReceiptRow":
		return seedReceiptRow, true
	case "SeedIdentityRow":
		return seedIdentityRow, true
	case "ListSubscriptionsReceipt":
		return object(req(0, array(subscriptionRow))), true
	case "ListPublicationsReceipt":
		return object(req(0, array(publicationRow))), true
	case "PublicationCatalogueRow":
		return publicationRow, true
	case "PublicationScope":
		return publicationScope, true
	case "DescribeRepoReceipt":
		return describeRepo, true
	case "AlterRepoDurabilityReceipt":
		return alterRepo, true
	case "RepoDurability":
		return repoDurability, true
	case "AccessTreeReceipt":
		return accessTree, true
	case "AccessTreeNode":
		return accessNode, true
	case "AccessPrincipals":
		return accessPrincipals, true
	case "AccessPrincipal":
		return accessPrincipal, true
	case "AccessGroup":
		return accessGroup, true
	case "ChmodAckReceipt":
		return chmodAck, true
	case "ChownAckReceipt":
		return chownAck, true
	case "ChgrpAckReceipt":
		return chgrpAck, true
	case "DescribeFunctionReceipt":
		return describeFunction, true
	case "DescribeFunctionTier":
		return describeFunctionTier, true
	case "ListValidatorsReceipt":
		return listValidators, true
	case "ListIndexesReceipt":
		return object(req(0, scalar("u8")), req(1, array(external("SchemaIndexEntry")))), true
	case "ValidatorBindingRow", "ValidatorBindingDto":
		return validatorBinding, true
	case "BufferConfigReceipt":
		return bufferConfig, true
	case "SchemaGetReceipt":
		return schemaGet, true
	case "SchemaMutationReceipt":
		return schemaMutation, true
	case "DescribeTableReceipt":
		return describeTable, true
	case "SchemaIndexEntry":
		return schemaIndex, true
	case "UserDirectoryEntry":
		return userDirectory, true
	case "FunctionDirectoryEntry":
		return functionDirectory, true
	case "ValidatorDirectoryEntry":
		return validatorDirectory, true
	case "StartBackupReceipt":
		return startBackup, true
	case "StatusBackupReceipt":
		return statusBackup, true
	case "CancelBackupReceipt":
		return object(req(0, boolean)), true
	case "BackupProgress":
		return backupProgress, true
	case "BackupRepoProgress":
		return backupRepoProgress, true
	case "BackupSchedule":
		return backupSchedule, true
	case "BackupScheduleLastRun":
		return backupScheduleLastRun, true
	case "BackupScheduleRuns":
		return backupScheduleRuns, true
	default:
		return rule{}, false
	}
}

func canonicalRuleValue(input any, r rule, path string, nested func(string, any) (any, error), depth int) (any, error) {
	if depth > 256 {
		return nil, fmt.Errorf("receipt: nesting limit exceeded at %s", path)
	}
	switch r.kind {
	case "object":
		m, err := asMap(input, path)
		if err != nil {
			return nil, err
		}
		seen := make(map[uint64]bool, len(m))
		out := make(msgpack.Map, 0, len(m))
		for _, entry := range m {
			id, ok := entry.Key.(uint64)
			if !ok || id > 255 {
				return nil, invalid(path+" member key", "an unsigned byte field ID", entry.Key)
			}
			if seen[id] {
				return nil, fmt.Errorf("receipt: duplicate %s member %d", path, id)
			}
			seen[id] = true
			var f *field
			for i := range r.fields {
				if r.fields[i].id == id {
					f = &r.fields[i]
					break
				}
			}
			if f == nil {
				continue
			}
			value := entry.Value
			if value != nil || f.required {
				value, err = canonicalRuleValue(value, f.rule, fmt.Sprintf("%s.%d", path, id), nested, depth+1)
				if err != nil {
					return nil, err
				}
			}
			out = append(out, msgpack.Entry{Key: entry.Key, Value: value})
		}
		return out, nil
	case "array":
		a, err := asArray(input, path)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(a))
		for i, item := range a {
			out[i], err = canonicalRuleValue(item, *r.items, fmt.Sprintf("%s[%d]", path, i), nested, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return out, nil
	case "external":
		return canonicalType(r.name, input, nested)
	default:
		return input, nil
	}
}

func canonicalPair(input any, path string, variants map[uint64]string, nested func(string, any) (any, error)) (any, error) {
	m, ok := input.(msgpack.Map)
	if !ok || len(m) != 2 {
		return input, nil
	}
	tag, tagOK := m[0].Value.(uint64)
	payloadID, payloadOK := m[1].Key.(uint64)
	if !tagOK || !payloadOK || m[0].Key != uint64(0) || payloadID != 1 {
		return input, nil
	}
	name, ok := variants[tag]
	if !ok {
		return input, nil
	}
	if name == "UserDirectoryEntry[]" || name == "FunctionDirectoryEntry[]" || name == "ValidatorDirectoryEntry[]" || name == "string[]" {
		items, ok := m[1].Value.([]any)
		if !ok {
			return input, nil
		}
		out := make([]any, len(items))
		for i, item := range items {
			if name == "string[]" {
				out[i] = item
				continue
			}
			var err error
			out[i], err = canonicalType(name[:len(name)-2], item, nested)
			if err != nil {
				return nil, fmt.Errorf("receipt: %s[%d]: %w", path, i, err)
			}
		}
		result := msgpack.Map{{Key: m[0].Key, Value: m[0].Value}, {Key: m[1].Key, Value: out}}
		return result, nil
	}
	canonicalPayload, err := canonicalType(name, m[1].Value, nested)
	if err != nil {
		return nil, err
	}
	return msgpack.Map{{Key: m[0].Key, Value: m[0].Value}, {Key: m[1].Key, Value: canonicalPayload}}, nil
}

func canonicalTagged(input any, path string, variants map[uint64]string, nested func(string, any) (any, error)) (any, error) {
	id, payload, err := oneTagged(input, path)
	if err != nil {
		return input, nil
	}
	name, ok := variants[id]
	if !ok {
		return input, nil
	}
	canonicalPayload, err := canonicalType(name, payload, nested)
	if err != nil {
		return nil, err
	}
	return msgpack.Map{{Key: id, Value: canonicalPayload}}, nil
}
