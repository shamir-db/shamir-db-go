package outcome

import (
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

const (
	insert    = `{"insert_into": "users", "values": [{"name": "ann"}]}`
	update    = `{"update": "users", "where": {"op": "eq", "field": ["name"], "value": "ann"}, "set": {"age": 38}}`
	upsert    = `{"set": "users", "key": {"name": "ann"}, "value": {"name": "ann", "age": 38}}`
	remove    = `{"delete_from": "users", "where": {"op": "eq", "field": ["name"], "value": "ann"}}`
	read      = `{"from": "users"}`
	create    = `{"create_table": "notes", "repo": "main"}`
	cancel    = `{"cancel_request": 7}`
	subscribe = `{"subscribe": [{"table": "users", "events": "delete"}]}`
	call      = `{"call": "report", "params": []}`
	commit    = `{"op": "tx_commit", "query_version": 5, "db": "app", "tx_handle": 9}`
	ping      = `{"op": "ping"}`
)

// body is a batch of these operations, with other members of it in front of them.
func body(options string, entries ...string) string {
	named := make([]string, len(entries))
	for i, entry := range entries {
		named[i] = `"q` + strconv.Itoa(i) + `": ` + entry
	}
	return `{"id": 1, ` + options + `"queries": {` + strings.Join(named, ", ") + `}}`
}

func nested(body string) string { return `{"batch": ` + body + `}` }

const transaction = `"transactional": true, `

// batch: each operation commits on its own.
func batch(entries ...string) string {
	return `{"op": "execute", "query_version": 5, "db": "app", "batch": ` + body("", entries...) + `}`
}

func transactional(entries ...string) string {
	return `{"op": "execute", "query_version": 5, "db": "app", "batch": ` + body(transaction, entries...) + `}`
}

// inTransaction: the commit is a request of its own.
func inTransaction(entries ...string) string {
	return `{"op": "tx_execute", "query_version": 5, "db": "app", "tx_handle": 9, "batch": ` + body("", entries...) + `}`
}

func effects(t *testing.T, request string) Effects {
	t.Helper()
	parsed, err := named.Parse([]byte(request))
	if err != nil {
		t.Fatalf("%v\n%s", err, request)
	}
	return Of(parsed)
}

// check wants one outcome of a request after each of the codes.
func check(t *testing.T, request string, want Outcome, retryable bool, codes ...string) {
	t.Helper()
	e := effects(t, request)
	for _, code := range codes {
		got := e.Refused(code, true, false)
		if again := e.Retryable(code, got); got != want || again != retryable {
			t.Errorf("%s: %v, retryable %v, want %v, %v\n%s", code, got, again, want, retryable, request)
		}
	}
}

func TestRequestsThatChangeNothing(t *testing.T) {
	for _, request := range []string{
		ping, batch(read, read), batch(`{"read_log": true}`), batch(`{"read_audit": true}`), batch(`{"server_metrics": true}`),
	} {
		check(t, request, NotApplied, false, "internal", "timeout")
		check(t, request, NotApplied, true, "lock_timeout")
		if e := effects(t, request); !e.ReadsOnly() || e.WithoutReply() != NotApplied || e.Refused("later", false, false) != NotApplied {
			t.Errorf("%s changes nothing", request)
		}
	}
}

// One error answers all of a batch whose operations commit one by one.
func TestBatchThatWritesStepByStep(t *testing.T) {
	request := batch(insert, insert)
	check(t, request, Unknown, false, "validation", "missing_required", "server_busy", "lock_timeout",
		"as_of_future_version", "write_committed_visibility_pending", "unknown_repo_scope", "unknown_table",
		"access_denied", "invalid_request", "internal", "cancelled")
	// Given before the first operation runs.
	check(t, request, NotApplied, false, "dictionary_mismatch", "read_only_replica", "permission_denied",
		"unknown_db", "schema_migration_in_doubt")
	check(t, request, NotApplied, true, "schema_migration_in_progress")
	// The static check of the scopes names the operation, a later one does not.
	e := effects(t, request)
	if got := e.Refused("unknown_repo_scope", true, true); got != NotApplied {
		t.Errorf("a scope that the first check refuses: %v", got)
	}
	if e.ReadsOnly() || e.WithoutReply() != Unknown || e.Refused("later", false, false) != Unknown {
		t.Error("without a word nobody knows")
	}
}

func TestBatchWithAdministrativeWrites(t *testing.T) {
	check(t, batch(create, insert), NotApplied, false, "permission_denied")
	// An administrative write is refused with these in its turn.
	check(t, batch(create, insert), Unknown, false, "schema_migration_in_progress", "schema_migration_in_doubt", "unknown_db")
	// It commits on its own, in a transaction too.
	for _, request := range []string{transactional(insert, create), inTransaction(insert, create)} {
		check(t, request, Unknown, false, "validation")
		if got := effects(t, request).Aborted("tx_conflict"); got != Unknown {
			t.Errorf("rolled back: %v\n%s", got, request)
		}
	}
	// The transaction is over before the first operation.
	check(t, inTransaction(insert, create), NotApplied, false, "tx_not_found")
}

func TestRequestThatAppliesAsAWhole(t *testing.T) {
	for _, request := range []string{
		batch(insert), batch(nested(body(transaction, insert, insert))), batch(nested(body("", insert))), transactional(insert, insert),
	} {
		// The deadline is asked for the last time before the commit.
		check(t, request, NotApplied, false, "validation", "timeout", "schema_migration_in_doubt")
		check(t, request, NotApplied, true, "server_busy")
		// It ran, or nobody can tell.
		check(t, request, Unknown, false, "result_too_large", "cancelled", "internal", "wal_outcome_unknown",
			"wal_requires_reopen", "wal_durability")
		check(t, request, Applied, false, "write_committed_visibility_pending")
		e := effects(t, request)
		if e.Aborted("tx_conflict") != NotApplied || e.Aborted("wal_outcome_unknown") != Unknown || e.WithoutReply() != Unknown {
			t.Errorf("a transaction that was rolled back leaves nothing\n%s", request)
		}
	}
}

// The subscriptions start when the writes beside them are committed, and one error answers
// both.
func TestSubscriptionBesideAWrite(t *testing.T) {
	request := transactional(insert, subscribe)
	check(t, request, Unknown, false, "unknown_table", "server_busy", "result_too_large", "write_committed_visibility_pending")
	check(t, request, NotApplied, false, "unique_violation")
	// Without a write a refusal leaves nothing, whatever it is.
	for _, request := range []string{
		batch(subscribe), batch(read, subscribe), batch(subscribe, subscribe), transactional(read, subscribe),
	} {
		check(t, request, NotApplied, false, "unknown_table", "result_too_large", "cancelled", "internal")
		check(t, request, NotApplied, true, "server_busy")
	}
}

// These run other operations, or a function that does.
func TestOperationThatDoesNotApplyAsAWhole(t *testing.T) {
	loop := `{"over": [1, 2], "bind_row": "row", "for_each": ` + body("", insert) + `}`
	for _, entry := range []string{call, nested(body("", insert, insert)), loop} {
		check(t, batch(entry), Unknown, false, "validation")
		check(t, batch(entry), NotApplied, false, "permission_denied")
	}
	// The function gives them too, for a request of its own.
	check(t, batch(call), Unknown, false, "dictionary_mismatch", "unknown_db", "schema_migration_in_progress", "schema_migration_in_doubt")
}

// The writes only wait for the commit, so none is left. A refused operation can spoil the
// transaction, and then the same request is refused for good.
func TestBatchInAnOpenTransaction(t *testing.T) {
	check(t, inTransaction(insert, insert), NotApplied, false, "internal", "timeout", "wal_durability",
		"wal_requires_reopen", "server_busy", "validation", "result_too_large", "cancelled", "lock_timeout",
		"tx_conflict", "tx_rollback_only")
	check(t, inTransaction(insert), Unknown, false, "write_committed_visibility_pending")
	// A read stages nothing.
	check(t, inTransaction(read), NotApplied, false, "lock_timeout")
	check(t, inTransaction(read), NotApplied, true, "server_busy")
}

// A refused commit is never repeated: the transaction is over, or it is refused again.
func TestCommitThatIsRefused(t *testing.T) {
	check(t, commit, NotApplied, false, "tx_rollback_only", "read_only_replica", "visibility_wait_invalid")
	// An earlier commit, whose reply was lost, may have ended the transaction.
	check(t, commit, Unknown, false, "tx_not_found", "access_denied", "tx_wrong_db", "invalid_request", "server_busy", "internal")
	check(t, commit, Applied, false, "write_committed_visibility_pending")
}

// What people meet every day leaves nothing, and it has to stay said.
func TestRefusalsOfEveryDay(t *testing.T) {
	writes := []string{insert, update, upsert, remove, nested(body(transaction, insert, insert))}
	requests := []string{
		batch(read), batch(read, read), batch(subscribe), transactional(writes[:4]...), inTransaction(writes[:4]...),
	}
	for _, write := range writes {
		requests = append(requests, batch(write))
	}
	for _, request := range requests {
		check(t, request, NotApplied, false, "access_denied", "unknown_db", "unknown_table", "unknown_field_id",
			"invalid_request", "validation", "type_mismatch", "missing_required", "null_not_allowed", "out_of_range",
			"unique_violation", "fk_violation", "version_conflict", "unsupported_operation")
	}
}

// They change something, and twice no more than once.
func TestBatchThatCanBeRepeated(t *testing.T) {
	check(t, batch(cancel, read), Unknown, false, "unknown_table")
	check(t, batch(cancel, read), Unknown, true, "lock_timeout")
	check(t, batch(cancel), NotApplied, false, "permission_denied")
	check(t, batch(cancel), Unknown, false, "not_found")
}

// Administrative operations have more than one step, so only a code from before the first
// one says that nothing happened.
func TestAdministrativeOperations(t *testing.T) {
	const (
		dropDB    = `{"drop_db": "app", "hmac": "confirm"}`
		dropTable = `{"drop_table": "users", "hmac": "confirm"}`
		renameDB  = `{"rename_db": "app", "to": "shop"}`
		index     = `{"create_index": "by_name", "table": "users", "fields": [["name"]]}`
		schema    = `{"set_table_schema": "users", "schema": []}`
	)
	for _, operation := range []string{dropDB, dropTable, renameDB, index, schema, create} {
		check(t, batch(operation), Unknown, false, "internal", "invalid_request", "timeout", "cancelled",
			"result_too_large", "wal_durability", "write_committed_visibility_pending")
		check(t, batch(operation), NotApplied, false, "access_denied", "permission_denied", "hmac_required", "hmac_mismatch",
			"schema_migration_in_doubt", "repository_replaced", "read_only_replica")
		check(t, batch(operation), NotApplied, true, "server_busy", "schema_migration_in_progress")
	}
	check(t, batch(dropDB), NotApplied, false, "still_referenced")
	check(t, batch(renameDB), Unknown, false, "validation")
	check(t, batch(dropTable), NotApplied, false, "still_referenced", "replication_destination_bound")
	check(t, batch(dropTable), NotApplied, true, "table_rename_in_progress", "tx_conflict")
	check(t, batch(index), NotApplied, false, "exists", "replication_destination_bound")
	check(t, batch(schema), NotApplied, false, "validation", "not_found", "version_conflict")
	check(t, batch(create), NotApplied, false, "exists", "fk_requires_index")
	check(t, batch(create), Unknown, false, "not_found")
	// Beside another one it runs in its turn.
	check(t, batch(create, create), Unknown, false, "exists")
}

func TestEffectsOfNestedBodies(t *testing.T) {
	for _, test := range []struct {
		name        string
		entries     []string
		administers bool
		writes      bool
	}{
		{name: "administrative write", entries: []string{create, insert}, administers: true, writes: true},
		{name: "administrative read", entries: []string{read, create}, administers: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			effects := effects(t, batch(nested(body("", test.entries...))))
			if got := effects.Administers(); got != test.administers {
				t.Errorf("Administers() = %v, want %v", got, test.administers)
			}
			if got := effects.Writes(); got != test.writes {
				t.Errorf("Writes() = %v, want %v", got, test.writes)
			}
		})
	}
}

func TestAdministrativeRequests(t *testing.T) {
	const superuser = `{"op": "set_superuser", "user": "ann", "on": true}`
	check(t, superuser, NotApplied, false, "invalid_owner", "not_found", "hmac_mismatch")
	check(t, superuser, NotApplied, true, "server_busy")
	check(t, superuser, Unknown, false, "internal", "invalid_request")
}

// A migration gives most codes between its steps too.
func TestMigration(t *testing.T) {
	for word, want := range map[string]deed{
		"application_schema_plan": deedReads, "application_schema_status": deedReads,
		"apply_application_schema_migration": deedAdministers,
	} {
		if got := deedOf(named.Operation{Name: migration, Detail: word}); got != want {
			t.Errorf("%s: got %d", word, got)
		}
	}
	e := ofBatch([]named.Operation{{Name: migration, Detail: "apply_application_schema_migration"}}, false, false)
	for want, codes := range map[Outcome]string{
		Unknown: "access_denied exists schema_migration_in_progress schema_migration_gap schema_migration_in_doubt internal",
		NotApplied: `permission_denied hmac_required dictionary_mismatch schema_migration_follower_read_only
			schema_migration_predecessor_mismatch schema_migration_checksum_mismatch`,
	} {
		for code := range strings.FieldsSeq(codes) {
			if got := e.Refused(code, true, false); got != want {
				t.Errorf("%s: got %v, want %v", code, got, want)
			}
		}
	}
	// Behind a write the same refusal comes too late.
	e = ofBatch([]named.Operation{{Name: "insert_into"}, {Name: migration}}, false, false)
	if got := e.Refused("permission_denied", true, false); got != Unknown {
		t.Errorf("behind a write: got %v", got)
	}
}

// A code or an operation that is written wrong would prove nothing.
func TestWordsOfTheLists(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	codes := listOf()
	for _, variant := range tables.Type("WireFaultCode").Variants() {
		fault, ok := wire.InterpretFault(msgpack.Map{{Key: uint64(0), Value: variant.Number}}).(*wire.FaultError)
		if !ok {
			t.Fatalf("%s is no fault", variant.Name)
		}
		codes[fault.Label] = struct{}{}
	}
	operations := listOf()
	for _, name := range []string{"BatchOp", "DbRequest"} {
		for _, variant := range tables.Type(name).Variants() {
			operations[variant.Name] = struct{}{}
		}
	}
	wanted := []list{
		before, beforeWithoutMigration, beforeInTransaction, beforeCommit, everyOperation, inDoubt, after, activation, passing,
		listOf(codeVisibilityPending, codeUnknownScope),
	}
	named := []list{readingRequests, repeatableRequests, unstoredRequests, spentRequests, reads, repeatable, writes}
	for _, guard := range guards {
		wanted, named = append(wanted, guard.codes), append(named, guard.of)
	}
	for _, list := range wanted {
		for word := range list {
			if !codes.has(word) {
				t.Errorf("the server has no code %q", word)
			}
		}
	}
	for _, list := range named {
		for word := range list {
			if !operations.has(word) {
				t.Errorf("%q is no operation and no request", word)
			}
		}
	}
}

func TestWordsOfOutcomes(t *testing.T) {
	for outcome, want := range map[Outcome]string{Unknown: "unknown", NotApplied: "not_applied", Applied: "applied"} {
		if got := outcome.String(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
