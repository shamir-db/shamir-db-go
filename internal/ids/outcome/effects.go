// Package outcome says what a request that failed has left on the server. It is a port of
// the reply half of the server's crate shamir-query-named (src/reply/plan), whose rule it
// keeps: "not applied" needs a proof, "unknown" does not.
package outcome

import "github.com/shamir-db/shamir-db-go/internal/named"

// Outcome says whether a request was carried out.
type Outcome uint8

const (
	// Unknown: some or all of it may be in effect, or nothing.
	Unknown Outcome = iota
	// NotApplied: nothing of it is left on the server.
	NotApplied
	// Applied: all of it was carried out.
	Applied
)

// String is the word of the named form.
func (o Outcome) String() string {
	switch o {
	case NotApplied:
		return "not_applied"
	case Applied:
		return "applied"
	default:
		return "unknown"
	}
}

var (
	// readingRequests change nothing.
	readingRequests = listOf("ping", "wait_for_visibility", "status", "get_record", "list_auth_keys", "get_ddl_op_status")

	// repeatableRequests do no more when they are sent twice. Like the next ones they
	// store nothing: what they open or end is in the memory of the server.
	repeatableRequests = listOf("cancel_cursor", "tx_rollback", "repl", "open_rest_session", "issue_rest_nonces")
	unstoredRequests   = listOf("tx_begin", "create_cursor", "fetch_next", "change_password_challenge",
		"begin_auth_key_enrollment", "logout", "kick_sessions")

	// spentRequests have a challenge, which the first try uses up.
	spentRequests = listOf("change_password_verify", "add_auth_key")

	reads = listOf("from", "list", "access_tree", "describe_function", "export_function", "check_function",
		"describe_table", "describe_repo", "get_table_schema", "get_buffer_config", "list_validators",
		"changes_since", "list_activity", "list_shape_stats", "backup_status", "export_status",
		"list_publications", "list_subscriptions", "replication_status", "list_journal_holds", "interner_dump",
		"read_log", "read_audit", "server_metrics")

	repeatable = listOf("interner_touch", "cancel_request", "cancel_tx", "cancel_cursor_admin")

	// writes are the operations on records. A transaction holds them back until its commit.
	writes = listOf("insert_into", "update", "set", "delete_from", "call", "subscribe", "unsubscribe")

	// readingMigrations are the steps of a migration that only ask.
	readingMigrations = listOf("application_schema_plan", "application_schema_status")
)

// deed is what one operation does.
type deed uint8

const (
	deedReads deed = iota
	// deedRepeats changes something, and done twice no more than once.
	deedRepeats
	deedWrites
	// deedAdministers commits on its own, in a transaction too.
	deedAdministers
)

func deedOf(op named.Operation) deed {
	switch {
	case op.Name == migration && readingMigrations.has(op.Detail), op.Name != migration && reads.has(op.Name):
		return deedReads
	case repeatable.has(op.Name):
		return deedRepeats
	case writes.has(op.Name):
		return deedWrites
	}
	return deedAdministers
}

// reach is how a request takes effect, which decides what its refusal proves.
type reach uint8

const (
	// reachSteps: operation by operation.
	reachSteps reach = iota
	// reachNothing: it changes nothing.
	reachNothing
	// reachHeld: whatever refuses it, nothing is left. Its writes wait for the commit, which
	// is a request of its own, or it only starts subscriptions, which a refusal ends.
	reachHeld
	// reachWhole: one transaction, or a request that stores nothing.
	reachWhole
	// reachAlone: one operation or request that is no transaction.
	reachAlone
	// reachCommit: the commit of an open transaction.
	reachCommit
)

// Effects are what a request may leave behind.
type Effects struct {
	reach reach
	// alone is the name of the operation or request of reachAlone.
	alone string
	// repeatable: done twice it does no more than once.
	repeatable bool
	inTx       bool
	// administers, migrates and calls: such an operation is in it. A function sends
	// requests of its own.
	administers, migrates, calls bool
	// activates: subscriptions start when its writes are committed.
	activates bool
	writes    bool
}

// Of gives the effects of a request.
func Of(request *named.Request) Effects {
	op := request.Op()
	if op == "execute" || op == "tx_execute" {
		return ofBatch(request.Operations(), request.Get("batch", "transactional") == true, op == "tx_execute")
	}
	return OfOp(op)
}

// ForOperation gives the effects of an operation, including its nested body.
func ForOperation(op named.Operation, inTx bool) Effects {
	return ofBatch([]named.Operation{op}, false, inTx)
}

// OfOp gives the effects of a request that is no batch, by its name.
func OfOp(op string) Effects {
	switch {
	case readingRequests.has(op):
		return Effects{reach: reachNothing, repeatable: true}
	case op == "tx_commit":
		return Effects{reach: reachCommit}
	case repeatableRequests.has(op):
		return Effects{reach: reachWhole, repeatable: true}
	case unstoredRequests.has(op):
		return Effects{reach: reachWhole}
	}
	return Effects{reach: reachAlone, alone: op}
}

func ofBatch(ops []named.Operation, transactional, inTx bool) Effects {
	has := func(name string) bool {
		return anyOf(ops, func(op named.Operation) bool { return op.Name == name })
	}
	e := Effects{
		repeatable: !anyOf(ops, func(op named.Operation) bool { return deedOf(op) >= deedWrites }),
		inTx:       inTx, administers: administers(ops), migrates: has(migration), calls: has("call"),
		writes: anyOf(ops, func(op named.Operation) bool { return deedOf(op) == deedWrites }),
	}
	e.reach, e.alone = reachOf(ops, transactional, inTx)
	e.activates = has("subscribe") && !onlySubscribes(ops)
	return e
}

// onlySubscribes reports whether nothing but its subscriptions is more than a read.
func onlySubscribes(ops []named.Operation) bool {
	return !anyOf(ops, func(op named.Operation) bool { return deedOf(op) != deedReads && op.Name != "subscribe" })
}

func isBody(op named.Operation) bool { return op.Name == "batch" || op.Name == "for_each" }

// anyOf reports whether test holds for an operation or one of a body under it.
func anyOf(ops []named.Operation, test func(op named.Operation) bool) bool {
	for _, op := range ops {
		if isBody(op) {
			if anyOf(op.Operations, test) {
				return true
			}
		} else if test(op) {
			return true
		}
	}
	return false
}

func administers(ops []named.Operation) bool {
	return anyOf(ops, func(op named.Operation) bool { return deedOf(op) == deedAdministers })
}

func reachOf(ops []named.Operation, transactional, inTx bool) (r reach, alone string) {
	if !anyOf(ops, func(op named.Operation) bool { return deedOf(op) != deedReads }) {
		return reachNothing, ""
	}
	if onlySubscribes(ops) {
		return reachHeld, ""
	}
	if !administers(ops) {
		if inTx {
			return reachHeld, ""
		}
		if transactional {
			return reachWhole, ""
		}
	}
	if len(ops) != 1 {
		return reachSteps, ""
	}
	switch only := ops[0]; {
	case only.Name == "batch":
		return reachOf(only.Operations, only.Transactional, inTx)
	case only.Name == "for_each", only.Name == "call":
		// A function may write more than once.
		return reachSteps, ""
	case deedOf(only) == deedWrites:
		return reachWhole, ""
	default:
		return reachAlone, only.Name
	}
}

// Refused is the outcome after a refusal. known says that this module knows the code. Only
// the static check of the scopes names the operation it refused.
func (e Effects) Refused(code string, known, namesOperation bool) Outcome {
	if !known {
		return e.WithoutReply()
	}
	nothingLeft := false
	switch {
	case e.reach == reachNothing:
		nothingLeft = true
	case code == codeVisibilityPending:
		// One write is behind it, and all of the request is that write.
		if (e.reach == reachWhole || e.reach == reachCommit) && !e.activates {
			return Applied
		}
	case e.reach == reachHeld:
		nothingLeft = true
	case e.reach == reachWhole:
		nothingLeft = !inDoubt.has(code) && !after.has(code) && !(e.activates && activation.has(code))
	case e.reach == reachCommit:
		nothingLeft = beforeCommit.has(code)
	case e.reach == reachAlone:
		nothingLeft = e.isBeforeAll(code, namesOperation) || precedes(e.alone, code)
	default:
		nothingLeft = e.isBeforeAll(code, namesOperation)
	}
	if nothingLeft {
		return NotApplied
	}
	return Unknown
}

// isBeforeAll reports whether the code is only given before the first operation of a batch.
func (e Effects) isBeforeAll(code string, namesOperation bool) bool {
	switch code {
	case codeUnknownScope:
		// Without the operation it comes from one that ran in its turn
		// (engine/shamir-engine/src/query/batch/control/scope_fence/preflight.rs).
		return namesOperation
	case codeMigrationRuns, codeMigrationInDoubt, codeUnknownDB:
		// Also given in turn to an administrative write and to a function
		// (execute/admin_db/schema_migration/fence.rs, execute/repo_admin/db_execute.rs).
		return !e.migrates && !e.administers && !e.calls
	case codeDictionary:
		// A request of a function declares dictionaries too.
		return !e.calls
	}
	return before.has(code) || !e.migrates && beforeWithoutMigration.has(code) || e.inTx && beforeInTransaction.has(code)
}

// Aborted is the outcome after a transaction that was rolled back.
func (e Effects) Aborted(code string) Outcome {
	if e.administers || code == codeWALUnknown || code == codeVisibilityPending {
		return Unknown
	}
	return NotApplied
}

// WithoutReply is the outcome of a request that was sent, when there is no reply that could
// be read.
func (e Effects) WithoutReply() Outcome {
	if e.reach == reachNothing {
		return NotApplied
	}
	return Unknown
}

// Administers reports whether a request has an operation that takes effect on its own.
func (e Effects) Administers() bool { return e.administers }

// ReadsOnly reports whether the request changes nothing.
func (e Effects) ReadsOnly() bool { return e.reach == reachNothing }

// Writes reports whether any operation stages record writes.
func (e Effects) Writes() bool { return e.writes }

// Retryable reports whether the same request can succeed later, with nothing else done
// for it.
func (e Effects) Retryable(code string, o Outcome) bool {
	switch {
	case !passing.has(code), o != NotApplied && !e.repeatable:
		return false
	case e.reach == reachCommit:
		// The transaction is over, or the commit is refused again.
		return false
	case e.reach == reachAlone && spentRequests.has(e.alone):
		return false
	case e.inTx:
		// A write may have been staged before the refusal, and then the transaction can only
		// be rolled back.
		return e.reach == reachNothing && code == codeServerBusy
	}
	return true
}
