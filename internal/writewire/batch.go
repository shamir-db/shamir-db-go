package writewire

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

var batchVariants = map[uint64]string{
	0: "ReadQuery", 1: "InsertOp", 2: "UpdateOp", 3: "SetOp", 4: "DeleteOp",
	5: "CreateDbOp", 6: "DropDbOp", 7: "CreateRepoOp", 8: "DropRepoOp", 9: "RenameRepoOp",
	10: "AlterRepoOp", 11: "RenameDbOp", 12: "CreateTableOp", 13: "DropTableOp", 14: "RenameTableOp",
	15: "CreateIndexOp", 16: "DropIndexOp", 17: "RenameIndexOp", 18: "SetBufferConfigOp", 19: "GetBufferConfigOp",
	20: "AlterBufferConfigOp", 21: "ListOp", 26: "CreateUserOp", 27: "DropUserOp", 28: "GrantRoleOp",
	29: "RevokeRoleOp", 30: "ChmodOp", 31: "ChownOp", 32: "ChgrpOp", 33: "CreateGroupOp",
	34: "DropGroupOp", 35: "RenameGroupOp", 36: "AddGroupMemberOp", 37: "RemoveGroupMemberOp", 38: "AccessTreeOp",
	39: "CreateFunctionOp", 40: "DropFunctionOp", 41: "RenameFunctionOp", 42: "DescribeFunctionOp", 43: "ExportFunctionOp",
	44: "CheckFunctionOp", 45: "AlterFunctionOp", 46: "CreateValidatorOp", 47: "DropValidatorOp", 48: "RenameValidatorOp",
	49: "BindValidatorOp", 50: "UnbindValidatorOp", 51: "ListValidatorsOp", 52: "SetTableSchemaOp", 53: "AddSchemaRuleOp",
	54: "RemoveSchemaRuleOp", 55: "GetTableSchemaOp", 56: "DescribeTableOp", 57: "DescribeRepoOp", 58: "CreateFunctionFolderOp",
	59: "RenameFunctionFolderOp", 60: "InternerDumpOp", 61: "InternerTouchOp", 62: "PurgeHistoryOp", 63: "SetRetentionOp",
	64: "ChangesSinceOp", 65: "CallOp", 66: "SubBatchOp", 67: "ForEachOp", 68: "SubscribeOp", 69: "UnsubscribeOp",
	70: "CreateReplicationProfileOp", 71: "DropReplicationProfileOp", 72: "CreatePublicationOp", 73: "DropPublicationOp",
	74: "CreateSubscriptionOp", 75: "DropSubscriptionOp", 76: "AlterSubscriptionOp", 77: "ListPublicationsOp",
	78: "ListSubscriptionsOp", 79: "ReplicationStatusOp", 80: "SchemaMigrationAdminOp", 81: "StartBackupOp",
	82: "BackupStatusOp", 83: "CancelBackupOp", 84: "ListActivityReq", 85: "StartExportOp", 86: "ExportStatusOp",
	87: "CancelExportOp", 88: "RequestExecId", 89: "u64", 90: "CursorId", 91: "ListShapeStatsReq",
	92: "ResetShapeStatsReq", 93: "ListJournalHoldsOp", 94: "CancelJournalHoldOp",
}

func validateBatchOp(input any, nested func(string, any) error, depth int) error {
	entry, ok := input.(msgpack.Map)
	if !ok || len(entry) != 1 {
		return fmt.Errorf("writewire: BatchOp must be a one-entry numeric map")
	}
	id, ok := entry[0].Key.(uint64)
	if !ok {
		return fmt.Errorf("writewire: BatchOp variant id must be unsigned")
	}
	typ, known := batchVariants[id]
	if !known {
		if id >= 22 && id <= 25 {
			return fmt.Errorf("writewire: BatchOp variant %d is reserved", id)
		}
		return fmt.Errorf("writewire: unknown BatchOp variant %d", id)
	}
	if typ == "InsertOp" || typ == "UpdateOp" || typ == "SetOp" || typ == "DeleteOp" {
		return validateWriteType(typ, entry[0].Value, nested, depth+1)
	}
	if typ == "SubBatchOp" {
		return validateSubBatch(entry[0].Value, nested, depth+1)
	}
	if typ == "ForEachOp" {
		return validateForEach(entry[0].Value, nested, depth+1)
	}
	if typ == "u64" {
		return checkUint(entry[0].Value)
	}
	return checkNested(typ, entry[0].Value, nested)
}

func validateBatchRequest(input any, nested func(string, any) error, depth int, inSubBatch bool) error {
	stringEntries := func(v any) error {
		return checkMap(v, "BatchRequest.queries", checkUint, func(item any) error {
			return validateQueryEntry(item, nested, depth+1)
		})
	}
	returnOnly := checkOptional(checkUintArray)
	scopes := func(v any) error { return validateScopes(v) }
	rules := map[uint64]fieldRule{
		0:  {name: "id", required: true, check: checkUint},
		2:  {name: "transactional", check: checkBool},
		3:  {name: "isolation", check: checkOptional(checkExternal("IsolationLevel", nested))},
		4:  {name: "durability", check: checkOptional(checkExternal("RequestDurability", nested))},
		5:  {name: "index_visibility", check: checkOptional(checkExternal("IndexVisibility", nested))},
		6:  {name: "visibility_wait", check: checkOptional(checkExternal("VisibilityWait", nested))},
		7:  {name: "queries", required: true, check: stringEntries},
		8:  {name: "return_all", check: checkBool},
		9:  {name: "return_only", check: returnOnly},
		10: {name: "limits", check: func(v any) error { return validateBatchLimits(v) }},
		13: {name: "scopes", check: scopes},
	}
	reserved := map[uint64]bool{1: true, 11: true, 12: true}
	values, err := fields(input, "BatchRequest", rules, reserved)
	if err != nil {
		return err
	}
	if inSubBatch {
		if _, present := values[13]; present {
			return fmt.Errorf("writewire: nested BatchRequest must not declare scopes")
		}
	}
	return nil
}

func validateScopes(v any) error {
	items, err := checkArray(v)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(items))
	for i, item := range items {
		pair, err := checkArray(item)
		if err != nil || len(pair) != 2 {
			return fmt.Errorf("writewire: BatchRequest.scopes item %d must be [repo, 16-byte bin]", i)
		}
		repo, ok := pair[0].(string)
		if !ok {
			return fmt.Errorf("writewire: BatchRequest.scopes item %d repo must be string", i)
		}
		if _, duplicate := seen[repo]; duplicate {
			return fmt.Errorf("writewire: duplicate BatchRequest.scopes repo")
		}
		seen[repo] = struct{}{}
		inc, ok := pair[1].([]byte)
		if !ok || len(inc) != 16 {
			return fmt.Errorf("writewire: BatchRequest.scopes incarnation must be 16-byte bin")
		}
	}
	return nil
}

func validateBatchLimits(input any) error {
	uint := func(v any) error { return checkedUsize(v) }
	rules := map[uint64]fieldRule{}
	names := []string{"max_queries", "max_dependency_depth", "max_execution_time_secs", "max_result_size", "max_nesting_depth", "max_iterations", "max_total_queries", "max_total_work", "max_page_size", "max_offset"}
	for id, name := range names {
		check := checkUint
		if id == 0 || id == 1 || id == 3 || id == 4 || id == 5 || id == 6 {
			check = uint
		}
		rules[uint64(id)] = fieldRule{name: name, check: check}
	}
	_, err := fields(input, "BatchLimits", rules, nil)
	return err
}

func validateQueryEntry(input any, nested func(string, any) error, depth int) error {
	rules := map[uint64]fieldRule{
		0: {name: "op", required: true, check: func(v any) error { return validateBatchOp(v, nested, depth+1) }},
		1: {name: "return_result", check: checkBool},
		2: {name: "after", check: checkUintArray},
		3: {name: "when", check: checkOptional(checkExternal("Filter", nested))},
		4: {name: "abort_on_skip", check: checkBool},
	}
	_, err := fields(input, "QueryEntry", rules, nil)
	return err
}

func validateSubBatch(input any, nested func(string, any) error, depth int) error {
	checkBatch := func(v any) error { return validateBatchRequest(v, nested, depth+1, true) }
	bindValue := checkExternal("FilterValue", nested)
	checkBind := func(v any) error { return checkMap(v, "SubBatchOp.bind", checkUint, bindValue) }
	rules := map[uint64]fieldRule{
		0: {name: "batch", required: true, check: checkBatch},
		1: {name: "bind", check: checkBind},
	}
	_, err := fields(input, "SubBatchOp", rules, nil)
	return err
}

func validateBatchResponse(input any, nested func(string, any) error, depth int) error {
	slotKey := checkUint
	result := checkExternal("QueryResult", nested)
	results := func(v any) error { return checkMap(v, "BatchResponse.results", slotKey, result) }
	plan := func(v any) error {
		stages, err := checkArray(v)
		if err != nil {
			return err
		}
		for i, stage := range stages {
			if err := checkUintArray(stage); err != nil {
				return fmt.Errorf("stage %d: %w", i, err)
			}
		}
		return nil
	}
	edges := func(v any) error {
		return checkMap(v, "BatchResponse.edge_provenance", slotKey, func(inner any) error {
			return checkMap(inner, "BatchResponse.edge_provenance inner", slotKey, checkExternal("EdgeKind", nested))
		})
	}
	rules := map[uint64]fieldRule{
		0: {name: "id", required: true, check: checkUint},
		1: {name: "results", check: results},
		2: {name: "execution_plan", required: true, check: plan},
		3: {name: "edge_provenance", check: edges},
		4: {name: "execution_time_us", required: true, check: checkUint},
		5: {name: "transaction", check: checkOptional(checkExternal("TransactionInfo", nested))},
	}
	_, err := fields(input, "BatchResponse", rules, map[uint64]bool{6: true})
	return err
}

func validateTableRef(input any) error {
	if _, ok := input.(string); ok {
		return nil
	}
	items, err := checkArray(input)
	if err != nil || len(items) != 2 {
		return fmt.Errorf("writewire: TableRef must be a table string or [repo, table]")
	}
	if err := checkString(items[0]); err != nil {
		return fmt.Errorf("writewire: TableRef repo: %w", err)
	}
	if err := checkString(items[1]); err != nil {
		return fmt.Errorf("writewire: TableRef table: %w", err)
	}
	return nil
}
