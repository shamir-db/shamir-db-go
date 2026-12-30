package receipt

import "fmt"

var handled = map[string]struct{}{
	"TypedReplyDto": {}, "ReplyTypeId": {},
	"ListSubscriptionsReceipt": {}, "SubscriptionCatalogueRow": {}, "BindingDestination": {}, "SeedReceiptRow": {}, "SeedIdentityRow": {},
	"ListPublicationsReceipt": {}, "PublicationCatalogueRow": {}, "PublicationScope": {},
	"RepoReceiptDto": {}, "DescribeRepoReceipt": {}, "AlterRepoDurabilityReceipt": {}, "RepoDurability": {},
	"AccessReceiptDto": {}, "AccessAckReceipt": {}, "AccessTreeReceipt": {}, "AccessTreeNode": {}, "AccessPrincipals": {}, "AccessPrincipal": {}, "AccessGroup": {}, "ChmodAckReceipt": {}, "ChownAckReceipt": {}, "ChgrpAckReceipt": {},
	"FunctionValidatorReceiptDto": {}, "DescribeFunctionReceipt": {}, "DescribeFunctionTier": {}, "DescribeFunctionState": {}, "ListValidatorsReceipt": {}, "ValidatorBindingRow": {},
	"BufferConfigReceipt": {}, "SchemaReceiptDto": {}, "SchemaGetReceipt": {}, "SchemaMutationReceipt": {}, "DescribeTableReceipt": {}, "ListIndexesReceipt": {}, "SchemaIndexEntry": {}, "ValidatorBindingDto": {},
	"SeedSubscriptionLiveStatus": {}, "SeedStatusRow": {},
	"ListDirectoryReceipt": {}, "UserDirectoryEntry": {}, "FunctionDirectoryEntry": {}, "ValidatorDirectoryEntry": {},
	"BackupReceiptDto": {}, "StartBackupReceipt": {}, "StatusBackupReceipt": {}, "CancelBackupReceipt": {}, "BackupProgress": {}, "BackupRepoProgress": {}, "BackupSchedule": {}, "BackupScheduleLastRun": {}, "BackupScheduleRuns": {},
	"DictionaryReceipt": {}, "DictionaryDumpReceipt": {}, "DictionaryTouchReceipt": {},
}

// Handles reports whether name is a supported receipt-family type.
func Handles(name string) bool {
	_, ok := handled[name]
	return ok
}

// Validate strictly checks a decoded numeric MessagePack receipt tree. The
// nested callback validates types owned by a different codec package.
func Validate(name string, input any, nested func(string, any) error) error {
	if !Handles(name) {
		return fmt.Errorf("receipt: unsupported type %q", name)
	}
	return validate(name, input, nested)
}

func validate(name string, input any, nested Nested) error {
	switch name {
	case "TypedReplyDto":
		return typedReply(input, nested)
	case "ReplyTypeId":
		return replyTypeID(input)
	case "SeedSubscriptionLiveStatus":
		return check(input, object(req(0, array(external("SeedStatusRow")))), name, nested, 0)
	case "SeedStatusRow":
		return tagged(input, name, map[uint64]rule{0: external("SeedRepositoryLiveStatus"), 1: external("SeedCatalogueLiveStatus")}, nested)
	case "SubscriptionCatalogueRow":
		return check(input, subscriptionRow, name, nested, 0)
	case "BindingDestination":
		return check(input, bindingDestination, name, nested, 0)
	case "SeedReceiptRow":
		return check(input, seedReceiptRow, name, nested, 0)
	case "SeedIdentityRow":
		return check(input, seedIdentityRow, name, nested, 0)
	case "ListSubscriptionsReceipt":
		return check(input, object(req(0, array(subscriptionRow))), name, nested, 0)
	case "ListPublicationsReceipt":
		return check(input, object(req(0, array(publicationRow))), name, nested, 0)
	case "PublicationCatalogueRow":
		return check(input, publicationRow, name, nested, 0)
	case "PublicationScope":
		return check(input, publicationScope, name, nested, 0)
	case "RepoReceiptDto":
		return repoReceipt(input, nested)
	case "DescribeRepoReceipt":
		return check(input, describeRepo, name, nested, 0)
	case "AlterRepoDurabilityReceipt":
		return check(input, alterRepo, name, nested, 0)
	case "RepoDurability":
		return check(input, repoDurability, name, nested, 0)
	case "AccessReceiptDto":
		return accessReceipt(input, nested)
	case "AccessAckReceipt":
		return accessAck(input, nested)
	case "AccessTreeReceipt":
		return check(input, accessTree, name, nested, 0)
	case "AccessTreeNode":
		return check(input, accessNode, name, nested, 0)
	case "AccessPrincipals":
		return check(input, accessPrincipals, name, nested, 0)
	case "AccessPrincipal":
		return check(input, accessPrincipal, name, nested, 0)
	case "AccessGroup":
		return check(input, accessGroup, name, nested, 0)
	case "ChmodAckReceipt":
		return check(input, chmodAck, name, nested, 0)
	case "ChownAckReceipt":
		return check(input, chownAck, name, nested, 0)
	case "ChgrpAckReceipt":
		return check(input, chgrpAck, name, nested, 0)
	case "FunctionValidatorReceiptDto":
		return functionReceipt(input, nested)
	case "DescribeFunctionReceipt":
		return check(input, describeFunction, name, nested, 0)
	case "DescribeFunctionTier":
		return check(input, describeFunctionTier, name, nested, 0)
	case "DescribeFunctionState":
		return functionState(input)
	case "ListValidatorsReceipt":
		return check(input, listValidators, name, nested, 0)
	case "ValidatorBindingRow", "ValidatorBindingDto":
		return check(input, validatorBinding, name, nested, 0)
	case "BufferConfigReceipt":
		return check(input, bufferConfig, name, nested, 0)
	case "SchemaReceiptDto":
		return schemaReceipt(input, nested)
	case "SchemaGetReceipt":
		return check(input, schemaGet, name, nested, 0)
	case "SchemaMutationReceipt":
		return check(input, schemaMutation, name, nested, 0)
	case "DescribeTableReceipt":
		return check(input, describeTable, name, nested, 0)
	case "ListIndexesReceipt":
		return listIndexes(input, nested)
	case "SchemaIndexEntry":
		return check(input, schemaIndex, name, nested, 0)
	case "ListDirectoryReceipt":
		return directoryReceipt(input, nested)
	case "UserDirectoryEntry":
		return check(input, userDirectory, name, nested, 0)
	case "FunctionDirectoryEntry":
		return check(input, functionDirectory, name, nested, 0)
	case "ValidatorDirectoryEntry":
		return check(input, validatorDirectory, name, nested, 0)
	case "BackupReceiptDto":
		return backupReceipt(input, nested)
	case "StartBackupReceipt":
		return check(input, startBackup, name, nested, 0)
	case "StatusBackupReceipt":
		return check(input, statusBackup, name, nested, 0)
	case "CancelBackupReceipt":
		return check(input, object(req(0, boolean)), name, nested, 0)
	case "BackupProgress":
		return check(input, backupProgress, name, nested, 0)
	case "BackupRepoProgress":
		return check(input, backupRepoProgress, name, nested, 0)
	case "BackupSchedule":
		return check(input, backupSchedule, name, nested, 0)
	case "BackupScheduleLastRun":
		return check(input, backupScheduleLastRun, name, nested, 0)
	case "BackupScheduleRuns":
		return check(input, backupScheduleRuns, name, nested, 0)
	case "DictionaryReceipt":
		return dictionaryReceipt(input)
	case "DictionaryDumpReceipt":
		return dictionaryDump(input)
	case "DictionaryTouchReceipt":
		return dictionaryTouch(input)
	default:
		return fmt.Errorf("receipt: unsupported type %q", name)
	}
}

func validateNested(name string, input any, nested Nested) error {
	if Handles(name) {
		return validate(name, input, nested)
	}
	if nested == nil {
		return fmt.Errorf("receipt: nested validator required for %s", name)
	}
	return nested(name, input)
}

func typedReply(input any, nested Nested) error {
	id, payload, err := oneTagged(input, "TypedReplyDto")
	if err != nil {
		return err
	}
	name, ok := typedPayloadName(id)
	if !ok {
		return fmt.Errorf("receipt: unsupported TypedReplyDto identifier %d", id)
	}
	return validateNested(name, payload, nested)
}

func replyTypeID(input any) error {
	id, ok := input.(uint64)
	if !ok {
		return invalid("ReplyTypeId", "an unsigned identifier", input)
	}
	if _, ok := typedPayloadName(id); !ok {
		return fmt.Errorf("receipt: invalid ReplyTypeId %d", id)
	}
	return nil
}
