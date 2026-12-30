package outcome

// What the code of a refusal proves. A write that is no transaction left nothing only by a
// code of these lists, which the server gives before the first change; each group names the
// place that shows it, in the repository of the server under crates/. Every other code, one
// of a newer server too, leaves the outcome unknown. The lists are those of
// query/shamir-query-named/src/reply/plan/codes.rs.
//
// `execute/` stands for engine/shamir-db/src/shamir_db/execute/, `db/` for
// engine/shamir-db/src/shamir_db/shamir_db/db/ and `db_handler/` for
// server/shamir-server/src/engine/db_handler/.
//
// These operations have more than one step and can stop half way. Their other codes,
// `internal` and `invalid_request` above all, do not tell where:
//
//	create_scram_user, create_user      the user without its roles (db_handler/handlers/admin.rs)
//	create_repo                         the repository with some of its tables (db/db_management/repository.rs)
//	rename_db, rename_repo              rows of the catalogue under both names (db/db_management)
//	drop_db, drop_repo                  some tables and repositories are gone (execute/admin_db/admin_db_repo.rs)
//	alter_repo, set_retention           a setting that is stored and not in force (execute/repo_admin/admin_repo_durability.rs)
//	create_table                        the row of a table that is not open (db/table_management.rs)
//	drop_table                          the table without its indexes or validators (db/table_management.rs)
//	rename_table                        a rename that ends when the repository is opened again (db/table_management.rs)
//	create_index, drop_index            an index half built or half removed (execute/admin_ddl/admin_index_ops.rs)
//	rename_index                        both indexes (engine/shamir-engine-table, write_domain_rename_admitted.rs)
//	set_table_schema, *_schema_rule     stored rules that are not in force (execute/admin_ddl/admin_schema.rs)
//	*_function                          a stored function that is not the one that runs, or two names (db/function)
//	*_validator                         the same for a validator (db/validator)
//	bind_validator, unbind_validator    a binding in doubt until the server starts again (engine/shamir-engine-table)
//	*_function_folder                   some of the folders (db/function/management.rs)
//	*_subscription                      an unfinished, stopped or released one (execute/admin_db/admin_replication.rs)
//	*_publication, *_replication_profile  the change itself, when only its flush failed (execute/admin_db/admin_replication.rs)
//	purge_history                       some of the history is gone (execute/admin_db/admin_retention.rs)
//	interner_touch                      the names before the refused one (execute/admin_meta/admin_interner.rs)
//	application_schema                  the operations before the refused one (execute/admin_db/schema_migration/apply)

const migration = "application_schema"

type list map[string]struct{}

func listOf(words ...string) list {
	l := make(list, len(words))
	for _, word := range words {
		l[word] = struct{}{}
	}
	return l
}

func (l list) has(word string) bool {
	_, ok := l[word]
	return ok
}

// Codes with a meaning of their own.
const (
	codeVisibilityPending = "write_committed_visibility_pending"
	codeUnknownScope      = "unknown_repo_scope"
	codeMigrationRuns     = "schema_migration_in_progress"
	codeMigrationInDoubt  = "schema_migration_in_doubt"
	codeUnknownDB         = "unknown_db"
	codeDictionary        = "dictionary_mismatch"
	codeWALUnknown        = "wal_outcome_unknown"
	codeServerBusy        = "server_busy"
)

var (
	// before the first operation of a batch: the version, the wait, the node that only
	// reads and the declared dictionaries (db_handler/repo_admin/execute.rs,
	// execute_unlogged; db_handler/repo_admin/tx_handlers.rs, tx_execute_inner;
	// execute/core/scope_pin/pinned_repos.rs, bind).
	before = listOf("unsupported_query_version", codeDictionary, "read_only_replica",
		"online_backup_follower_read_only", "visibility_wait_invalid")

	// beforeWithoutMigration: the same for rights and tags (db_handler/handlers/admin.rs,
	// refused_admin_op and check_destructive_hmacs), unless the batch holds a schema
	// migration, which asks for them itself
	// (execute/admin_db/schema_migration/function_family/admission.rs).
	beforeWithoutMigration = listOf("permission_denied", "hmac_required", "hmac_mismatch")

	// beforeInTransaction: its transaction is another one, is over or can only be rolled
	// back (tx_execute_inner; engine/shamir-engine/src/query/batch/exec/interactive_tx.rs).
	beforeInTransaction = listOf("tx_not_found", "tx_expired", "tx_wrong_db", "tx_wrong_repo", "tx_rollback_only")

	// beforeCommit: about the transaction that is open (db_handler/repo_admin/tx_handlers.rs,
	// tx_commit_with_options). Not here: tx_not_found, because a commit whose reply was
	// lost has ended the transaction too, and access_denied and tx_wrong_db, because its
	// number may be that of another transaction since then.
	beforeCommit = listOf("unsupported_query_version", "visibility_wait_invalid", "read_only_replica", "tx_rollback_only")

	// everyOperation but a migration, which gives them between its steps: a right, a
	// database, a migration that runs or is in doubt (execute/repo_admin/db_execute.rs,
	// execute/core/admin_dispatch.rs, execute/admin_db/schema_migration/fence.rs), a
	// repository that is another one by now (pinned_repos.rs, require_live), and the queues
	// of the server (db_handler/handlers/admin.rs, server/shamir-sync/src/sync/ports.rs).
	everyOperation = listOf("access_denied", codeUnknownDB, codeMigrationRuns, codeMigrationInDoubt,
		"repository_replaced", codeServerBusy)

	// inDoubt: the server itself cannot tell what became of a write. A transaction is
	// judged by this list and the next two: its other codes come before the commit.
	// wal_requires_reopen is the answer to a commit without a known end
	// (db_handler/repo_admin/execute.rs, engine_error_reply). Not here is timeout: the
	// deadline is asked before a commit and never after it (engine/shamir-engine/src/query/
	// batch/exec/batch_execute/transactional.rs, batch/control/receipts/propagation.rs).
	inDoubt = listOf(codeWALUnknown, "wal_durability", "wal_requires_reopen", "internal",
		"schema_migration_postcondition_failed")

	// after: also given when the operations ran.
	after = listOf("result_too_large", "cancelled", "wal_durability")

	// activation: also given when the operations are committed and the subscriptions
	// beside them do not start (db_handler/repo_admin/execute.rs;
	// db_handler/handlers/subscribe_handler.rs, finalize_reply).
	activation = listOf("unknown_table", codeServerBusy)

	// passing: the same request can succeed later, and nothing else has to be done for it.
	passing = listOf("lock_timeout", "tx_conflict", "wal_retention_exceeded", codeServerBusy,
		"online_export_scope_unavailable", "index_drain_in_progress", codeMigrationRuns,
		"tx_handle_conflict", "cursor_id_conflict", "table_rename_in_progress")
)

// guard: these codes stand before the first change of these operations and requests.
type guard struct{ of, codes list }

var guards = []guard{
	// The name is taken: execute/admin_db/admin_db_repo.rs,
	// execute/admin_ddl/admin_table_index.rs, execute/admin_db/admin_replication.rs.
	{listOf("create_db", "create_repo", "create_table", "create_index", "create_subscription"), listOf("exists")},
	// There is no such thing: execute/admin_ddl/admin_users_roles.rs, admin_schema.rs,
	// admin_index_ops.rs, execute/admin_db/admin_replication.rs, admin_retention.rs,
	// db_handler/handlers/admin.rs, db_handler/handlers/guards/auth_keys.rs.
	{listOf("drop_user", "grant_role", "revoke_role", "set_table_schema", "add_schema_rule", "remove_schema_rule",
		"drop_index", "alter_subscription", "cancel_journal_hold", "set_superuser", "set_replicator",
		"add_auth_key", "revoke_auth_key"), listOf("not_found")},
	// admin_db_repo.rs, admin_retention.rs.
	{listOf("rename_repo", "cancel_journal_hold"), listOf("unknown_repo")},
	// It is in use: admin_db_repo.rs, admin_table_index.rs, execute/admin_meta/admin_function.rs.
	{listOf("drop_db", "drop_repo", "drop_table", "drop_function"), listOf("still_referenced")},
	// A path is given: admin_db_repo.rs.
	{listOf("create_repo"), listOf("unsupported_operation")},
	// The user still owns something: admin_users_roles.rs.
	{listOf("drop_user"), listOf("validation")},
	// A backup runs: hold_off_backup in admin_index_ops.rs, admin_table_index.rs and
	// admin_schema.rs.
	{listOf("create_index", "drop_index", "rename_index", "drop_table", "set_table_schema", "add_schema_rule",
		"remove_schema_rule"), listOf("tx_conflict")},
	// The table follows a leader or is being renamed. What fails later in these two has no
	// code: admin_table_index.rs.
	{listOf("create_index", "drop_table"), listOf("replication_destination_bound")},
	{listOf("drop_table"), listOf("table_rename_in_progress")},
	// admin_index_ops.rs.
	{listOf("drop_index", "rename_index"), listOf("cross_family_collision")},
	// The rules are read before they are stored: admin_schema.rs.
	{listOf("set_table_schema", "add_schema_rule", "remove_schema_rule"), listOf("validation", "version_conflict",
		"unsupported_operation", "fk_requires_index", "unique_requires_index")},
	// execute/admin_ddl/schema/create_table_schema.rs.
	{listOf("create_table"), listOf("unsupported_operation", "fk_requires_index", "unique_requires_index")},
	// execute/admin_meta/admin_access.rs, db_handler/handlers/admin.rs.
	{listOf("chown", "chgrp", "add_group_member", "set_superuser"), listOf("invalid_owner")},
	// execute/admin_meta/admin_buffer.rs.
	{listOf("set_buffer_config", "alter_buffer_config"), listOf("buffer_config_no_effect")},
	// admin_replication.rs.
	{listOf("alter_subscription"), listOf("pending_creation_barrier")},
	// The server has no user directory: admin_users_roles.rs, db_handler/handlers/admin.rs,
	// auth_keys.rs.
	{listOf("create_user", "drop_user", "grant_role", "revoke_role", "create_scram_user", "set_superuser",
		"set_replicator", "change_password_verify", "add_auth_key", "revoke_auth_key"), listOf("unsupported_operation")},
	// db_handler/handlers/admin.rs.
	{listOf("create_scram_user"), listOf("user_exists", "invalid_username")},
	// The form, the challenge and the rules of the directory, under its write lock:
	// db_handler/handlers/admin.rs, auth_keys.rs,
	// server/shamir-server-security/src/security/user_directory/directory/key_admin.rs.
	{listOf("change_password_verify", "add_auth_key", "revoke_auth_key"), listOf("validation")},
	{listOf("add_auth_key"), listOf("conflicting_binding")},
	// No run is registered; at most the empty folder of the destination is there:
	// server/shamir-server/src/boot/config/diagnostics/backup_online/registry/core.rs.
	{listOf("start_backup"), listOf("backup_invalid_destination", "backup_unavailable", "backup_already_running")},
	// db_handler/repo_admin/support/export_gate.rs,
	// server/shamir-server/src/boot/config/diagnostics/logical/export_online/service.rs.
	{listOf("start_export"), listOf("validation", "unsupported_operation", "online_export_already_running",
		"online_export_unavailable", "online_export_scope_unavailable", "server_shutting_down")},
	{listOf("cancel_export"), listOf("unsupported_operation", "online_export_not_found")},
	// Before the fence: execute/admin_db/schema_migration/apply/apply.rs, or the gate of the
	// server (db_handler/repo_admin/execute.rs). A step of the run that is refused gives none
	// of these codes (effects/refusal.rs beside it).
	{listOf(migration), listOf("permission_denied", "hmac_required", "hmac_mismatch",
		"schema_migration_follower_read_only", "schema_migration_identity_mismatch",
		"schema_migration_predecessor_mismatch", "schema_migration_checksum_mismatch")},
}

// precedes reports whether the operation or request op, alone in its batch, gives the code
// only before its first change.
func precedes(op, code string) bool {
	if op != migration && everyOperation.has(code) {
		return true
	}
	for _, guard := range guards {
		if guard.of.has(op) && guard.codes.has(code) {
			return true
		}
	}
	return false
}
