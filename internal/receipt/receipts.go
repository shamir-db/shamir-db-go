package receipt

import "fmt"

var (
	str     = scalar("string")
	boolean = scalar("bool")
	u64     = scalar("uint")
	u16     = scalar("u16")
	u32     = scalar("u32")
	bin16   = scalar("bytes16")

	bindingDestination    = object(req(0, str), req(1, str))
	seedIdentityRow       = object(req(0, bin16), req(1, u64))
	seedReceiptRow        = object(req(0, str), req(1, str), req(2, str), req(3, external("SeedIdentityRow")), req(4, str), req(5, u64), req(6, u64))
	subscriptionRow       = object(req(0, str), req(1, str), req(2, str), req(3, str), req(4, u64), req(5, u64), req(6, array(external("BindingDestination"))), req(7, str), opt(8, external("SeedReceiptRow")), opt(9, external("SeedReceiptRow")), opt(10, boolean), opt(11, str), opt(12, str), opt(13, boolean))
	publicationRow        = object(req(0, str), req(1, array(external("PublicationScope"))))
	publicationScope      = object(req(0, str), opt(1, str), opt(2, str))
	describeRepo          = object(req(0, str), req(1, str), req(2, str), opt(3, str), req(4, external("RepoDurability")), opt(5, external("RepoDurability")), opt(6, str), opt(7, u64))
	alterRepo             = object(req(0, str), req(1, boolean), req(2, external("RepoDurability")))
	repoDurability        = object(opt(0, choice(1)), opt(1, u64), opt(2, choice(1)), opt(3, choice(1)), opt(4, u64), opt(5, u64))
	accessTree            = object(req(0, external("AccessTreeNode")), req(1, array(external("AccessTreeNode"))), req(2, external("AccessPrincipals")))
	accessNode            = object(req(0, str), req(1, str), req(2, u64), opt(3, str), opt(4, u64), opt(5, str), req(6, u32), req(7, boolean), opt(8, array(external("AccessTreeNode"))), opt(9, boolean))
	accessPrincipals      = object(req(0, array(external("AccessPrincipal"))), req(1, array(external("AccessGroup"))))
	accessPrincipal       = object(req(0, u64), req(1, str))
	accessGroup           = object(req(0, u64), req(1, str), req(2, array(external("AccessPrincipal"))))
	chmodAck              = object(req(0, external("ResourceRef")), req(1, u16))
	chownAck              = object(req(0, external("ResourceRef")), req(1, u64))
	chgrpAck              = object(req(0, external("ResourceRef")), opt(1, u64))
	describeFunction      = object(req(0, str), req(1, str), opt(2, str), opt(3, u32), opt(4, str), opt(5, u64), req(6, choice(2)), opt(7, external("DescribeFunctionTier")), req(8, external("DescribeFunctionState")))
	describeFunctionTier  = object(req(0, choice(1)), req(1, choice(2)), req(2, u64), req(3, choice(4)))
	listValidators        = object(req(0, array(external("ValidatorBindingRow"))), req(1, str))
	validatorBinding      = object(req(0, str), req(1, u16))
	bufferConfig          = object(opt(0, external("BufferConfigDto")), req(1, choice(2)), req(2, str), req(3, str))
	schemaGet             = object(req(0, str), req(1, str), req(2, array(external("FieldRuleDto"))), req(3, u64))
	schemaMutation        = object(opt(0, str), opt(1, str), opt(2, boolean), req(3, u64), opt(4, boolean))
	describeTable         = object(req(0, str), req(1, str), req(2, array(external("FieldRuleDto"))), req(3, u64), req(4, array(external("SchemaIndexEntry"))), req(5, array(external("ValidatorBindingDto"))), opt(6, external("Retention")), opt(7, external("BufferConfigDto")), opt(8, str), opt(9, str), opt(10, u32))
	schemaIndex           = object(req(0, str), req(1, boolean), opt(2, str))
	userDirectory         = object(req(0, str), req(1, u64), req(2, boolean), opt(3, str))
	functionDirectory     = object(req(0, str), req(1, str))
	validatorDirectory    = object(req(0, str), req(1, str), req(2, str), req(3, array(str)))
	startBackup           = object(req(0, str), req(1, str))
	statusBackup          = object(req(0, str), req(1, str), opt(2, str), req(3, str), req(4, boolean), req(5, boolean), req(6, str), req(7, external("BackupProgress")), req(8, array(str)), req(9, u64), req(10, u64), opt(11, str), opt(12, external("BackupSchedule")))
	backupProgress        = object(req(0, str), opt(1, str), req(2, str), req(3, array(external("BackupRepoProgress"))), opt(4, str))
	backupRepoProgress    = object(req(0, str), req(1, u64), req(2, u64))
	backupSchedule        = object(req(0, boolean), req(1, u64), opt(2, str), req(3, u64), req(4, boolean), opt(5, str), opt(6, external("BackupScheduleLastRun")), req(7, external("BackupScheduleRuns")))
	backupScheduleLastRun = object(req(0, str), req(1, str), req(2, str), opt(3, str))
	backupScheduleRuns    = object(req(0, u64), req(1, u64), req(2, u64), req(3, u64), req(4, u64), req(5, u64), req(6, u64), req(7, u64))
)

func pairTag(input any, path string, variants map[uint64]func(any) error) error {
	m, err := asMap(input, path)
	if err != nil {
		return err
	}
	if len(m) != 2 {
		return fmt.Errorf("receipt: %s must have exactly two members", path)
	}
	var tag uint64
	var haveTag, havePayload bool
	var payload any
	for _, entry := range m {
		id, ok := entry.Key.(uint64)
		if !ok || id > 1 {
			return invalid(path+" member", "unsigned member 0 or 1", entry.Key)
		}
		if id == 0 {
			if haveTag {
				return fmt.Errorf("receipt: duplicate %s tag", path)
			}
			tag, ok = entry.Value.(uint64)
			if !ok {
				return invalid(path+" tag", "an unsigned integer", entry.Value)
			}
			haveTag = true
		} else {
			if !haveTag {
				return fmt.Errorf("receipt: %s tag must precede payload", path)
			}
			if havePayload {
				return fmt.Errorf("receipt: duplicate %s payload", path)
			}
			payload, havePayload = entry.Value, true
		}
	}
	if !haveTag || !havePayload {
		return fmt.Errorf("receipt: incomplete %s", path)
	}
	validatePayload, ok := variants[tag]
	if !ok {
		return fmt.Errorf("receipt: invalid %s tag %d", path, tag)
	}
	return validatePayload(payload)
}
func repoReceipt(input any, nested Nested) error {
	return pairTag(input, "RepoReceiptDto", map[uint64]func(any) error{0: func(v any) error { return validate("DescribeRepoReceipt", v, nested) }, 1: func(v any) error { return validate("AlterRepoDurabilityReceipt", v, nested) }})
}
func accessReceipt(input any, nested Nested) error {
	return pairTag(input, "AccessReceiptDto", map[uint64]func(any) error{0: func(v any) error { return validate("AccessTreeReceipt", v, nested) }, 1: func(v any) error { return validate("ChmodAckReceipt", v, nested) }, 2: func(v any) error { return validate("ChownAckReceipt", v, nested) }, 3: func(v any) error { return validate("ChgrpAckReceipt", v, nested) }})
}
func accessAck(input any, nested Nested) error {
	return pairTag(input, "AccessAckReceipt", map[uint64]func(any) error{1: func(v any) error { return validate("ChmodAckReceipt", v, nested) }, 2: func(v any) error { return validate("ChownAckReceipt", v, nested) }, 3: func(v any) error { return validate("ChgrpAckReceipt", v, nested) }})
}
func functionReceipt(input any, nested Nested) error {
	return pairTag(input, "FunctionValidatorReceiptDto", map[uint64]func(any) error{0: func(v any) error { return validate("DescribeFunctionReceipt", v, nested) }, 1: func(v any) error { return validate("ListValidatorsReceipt", v, nested) }})
}
func schemaReceipt(input any, nested Nested) error {
	return pairTag(input, "SchemaReceiptDto", map[uint64]func(any) error{52: func(v any) error { return validate("SchemaMutationReceipt", v, nested) }, 53: func(v any) error { return validate("SchemaMutationReceipt", v, nested) }, 54: func(v any) error { return validate("SchemaMutationReceipt", v, nested) }, 55: func(v any) error { return validate("SchemaGetReceipt", v, nested) }})
}
func directoryReceipt(input any, nested Nested) error {
	return pairTag(input, "ListDirectoryReceipt", map[uint64]func(any) error{4: func(v any) error {
		return check(v, array(external("UserDirectoryEntry")), "ListDirectoryReceipt.users", nested, 0)
	}, 5: func(v any) error {
		return check(v, array(external("FunctionDirectoryEntry")), "ListDirectoryReceipt.functions", nested, 0)
	}, 6: func(v any) error {
		return check(v, array(external("ValidatorDirectoryEntry")), "ListDirectoryReceipt.validators", nested, 0)
	}, 7: func(v any) error { return check(v, array(str), "ListDirectoryReceipt.function_folders", nested, 0) }})
}
func backupReceipt(input any, nested Nested) error {
	return pairTag(input, "BackupReceiptDto", map[uint64]func(any) error{0: func(v any) error { return validate("StartBackupReceipt", v, nested) }, 1: func(v any) error { return validate("StatusBackupReceipt", v, nested) }, 2: func(v any) error { return validate("CancelBackupReceipt", v, nested) }})
}

func listIndexes(input any, nested Nested) error {
	m, err := asMap(input, "ListIndexesReceipt")
	if err != nil {
		return err
	}
	if len(m) != 2 {
		return fmt.Errorf("receipt: ListIndexesReceipt must have exactly two members")
	}
	target, err := find(input, 0, "ListIndexesReceipt")
	if err != nil {
		return err
	}
	if err := unsigned(target, 8, "ListIndexesReceipt.target"); err != nil {
		return err
	}
	if target != uint64(3) {
		return fmt.Errorf("receipt: LIST INDEXES target must be 3")
	}
	indexes, err := find(input, 1, "ListIndexesReceipt")
	if err != nil {
		return err
	}
	return check(indexes, array(external("SchemaIndexEntry")), "ListIndexesReceipt.indexes", nested, 0)
}
func functionState(input any) error {
	m, err := asMap(input, "DescribeFunctionState")
	if err != nil {
		return err
	}
	kind, err := find(input, 0, "DescribeFunctionState")
	if err != nil {
		return err
	}
	if err := unsigned(kind, 8, "DescribeFunctionState.kind"); err != nil {
		return err
	}
	tag := kind.(uint64)
	if tag > 2 || len(m) != int(tag)+1 {
		return fmt.Errorf("receipt: invalid DescribeFunctionState shape")
	}
	for _, entry := range m {
		id, ok := entry.Key.(uint64)
		if !ok || id > tag {
			return fmt.Errorf("receipt: invalid DescribeFunctionState member")
		}
		if id > 0 {
			if _, ok := entry.Value.(string); !ok {
				return invalid("DescribeFunctionState.payload", "a string", entry.Value)
			}
		}
	}
	return nil
}
