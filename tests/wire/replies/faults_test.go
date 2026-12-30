package replies_test

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

const (
	insert = `{"insert_into": "users", "values": [{"name": "ann"}]}`
	commit = `{"op": "tx_commit", "query_version": 5, "db": "app", "tx_handle": 9}`
	ping   = `{"op": "ping"}`
)

// nested has two operations; its scope table has `main` at 0 and `second` at 1.
var nested = batchOf(`{
	"people": ` + insert + `,
	"inner": {
		"batch": {
			"id": 2,
			"return_all": true,
			"queries": {
				"far": {"insert_into": ["second", "users"], "values": [{"age": 1}]},
				"sums": {
					"from": "users",
					"select": {"items": [{"type": "count_all"}, {"type": "field", "path": ["name"], "alias": "who"}]}
				}
			}
		}
	}
}`)

func transactional(queries string) string {
	return `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "transactional": true, "queries": ` + queries + `}}`
}

func TestNamesOfAFault(t *testing.T) {
	for _, test := range []struct {
		name  string
		reply any
		want  string
	}{
		{"a field and its repository", refusal(0, 86, 2, 1, 3, list(2, 3), 5, 4), `{
			"kind": "error", "code": "missing_required", "message": "Required field missing",
			"outcome": "unknown", "retryable": false,
			"details": [{"code": "missing_required", "repo": "second", "path": ["address", "city"]}],
			"fault": {"code": "missing_required", "repo": "second", "path": ["address", "city"], "row_index": 4}
		}`},
		{"every refused field of a row", refusal(0, 6, 10, list(m(0, 87, 2, 0, 3, list(3)), m(0, 92, 2, 0, 3, list(2)), m(0, 89))), `{
			"kind": "error", "code": "validation", "message": "Validation failed",
			"outcome": "unknown", "retryable": false,
			"details": [
				{"code": "type_mismatch", "repo": "main", "path": ["age"]},
				{"code": "too_long", "repo": "main", "path": ["name"]},
				{"code": "not_in_enum"}
			],
			"fault": {"code": "validation", "faults": [
				{"code": "type_mismatch", "repo": "main", "path": ["age"]},
				{"code": "too_long", "repo": "main", "path": ["name"]},
				{"code": "not_in_enum"}
			]}
		}`},
		{"an operation and its column", refusal(0, 13, 4, list(1, 1), 6, 1), `{
			"kind": "error", "code": "ambiguous_output", "message": "Ambiguous output",
			"outcome": "unknown", "retryable": false,
			"fault": {"code": "ambiguous_output", "op_trace": ["inner", "sums"], "column": "who"}
		}`},
		{"a limit stands in the message", refusal(0, 85, 9, 128), `{
			"kind": "error", "code": "nesting_too_deep",
			"message": "The request is nested past a server limit; simplify it (limit 128)",
			"outcome": "unknown", "retryable": false,
			"fault": {"code": "nesting_too_deep", "numeric_limit": 128}
		}`},
		{"the rest of the members", refusal(0, 0, 7, 3, 8, 9), `{
			"kind": "error", "code": "invalid_request", "message": "Invalid request",
			"outcome": "unknown", "retryable": false,
			"fault": {"code": "invalid_request", "iteration_index": 3, "grammar_member": 9}
		}`},
		// A refusal is told even if nothing in it can be named.
		{"numbers without a name", refusal(0, 13, 2, 7, 3, list(2), 4, list(1, 9), 6, 5), `{
			"kind": "error", "code": "ambiguous_output", "message": "Ambiguous output",
			"outcome": "unknown", "retryable": false,
			"details": [{"code": "ambiguous_output", "repo_slot": 7, "path_ids": [2]}],
			"fault": {"code": "ambiguous_output", "repo_slot": 7, "path_ids": [2], "op_slots": [1, 9], "column_slot": 5}
		}`},
		{"a path that is known in part", refusal(0, 1, 2, 0, 3, list(2, 77)), `{
			"kind": "error", "code": "unknown_field_id", "message": "Unknown field id",
			"outcome": "unknown", "retryable": false,
			"details": [{"code": "unknown_field_id", "repo": "main", "path": ["name", null], "path_ids": [2, 77]}],
			"fault": {"code": "unknown_field_id", "repo": "main", "path": ["name", null], "path_ids": [2, 77]}
		}`},
	} {
		t.Run(test.name, func(t *testing.T) { same(t, told(t, nested, test.reply), test.want) })
	}
}

// The same for a Go program: what has no name keeps its number.
func TestFaultOfAGoProgram(t *testing.T) {
	refused := values(t, nested, refusal(0, 13, 2, 1, 3, list(3, 77), 4, list(1, 1), 5, 4, 6, 1)).Refusal
	row := uint64(4)
	want := &naming.Refusal{
		Fault: &naming.Fault{
			Code: "ambiguous_output", Known: true, Repo: "second", Path: []string{"city", ""}, PathIDs: []uint64{3, 77},
			Operations: []string{"inner", "sums"}, Column: "who", Row: &row,
		},
		Message: "Ambiguous output",
	}
	if !reflect.DeepEqual(refused, want) {
		t.Errorf("got %+v, %+v", refused, refused.Fault)
	}

	// Before the last try the ids are asked for: they may be younger than the dictionary.
	_, err := open(t, nested, refusal(0, 1, 2, 0, 3, list(2, 77))).Named(known, naming.Values, false)
	wantUnnamed(t, err, map[string][]uint64{"main": {77}})
}

func wantUnnamed(t *testing.T, err error, want map[string][]uint64) {
	t.Helper()
	var unnamed *naming.Unnamed
	if !errors.As(err, &unnamed) || !reflect.DeepEqual(unnamed.IDs, want) {
		t.Errorf("got %v, want the ids %v", err, want)
	}
}

// A code of a newer server has only its number, and a leaf like that says nothing among the
// others. Of an unknown code no member is read, for it may have another type.
func TestFaultsOfANewerServer(t *testing.T) {
	content, err := os.ReadFile(contract + "docs/guide-docs/client-server-protocol-spec/future-replies.txt")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for line := range strings.Lines(string(content)) {
		columns := strings.Fields(line)
		if len(columns) == 0 || strings.HasPrefix(line, "#") {
			continue
		}
		if len(columns) != 3 {
			t.Fatalf("another shape: %s", line)
		}
		checked++
		reply := values(t, ping, unhex(t, columns[1]))
		if reply.Kind != "error" || reply.Refusal == nil || reply.Refusal.Fault.Code != columns[2] {
			t.Errorf("%s: got %+v", columns[0], reply)
		}
	}
	if checked < 3 {
		t.Errorf("only %d replies were checked", checked)
	}
	same(t, told(t, nested, refusal(0, 114, 3, "x")), `{
		"kind": "error", "code": "unknown_fault(114)", "message": "unknown_fault(114)",
		"outcome": "unknown", "retryable": false, "fault": {"code": "unknown_fault(114)"}
	}`)
	same(t, told(t, nested, refusal(0, 6, 10, list(m(3, "x", 0, 114)))), `{
		"kind": "error", "code": "validation", "message": "Validation failed",
		"outcome": "unknown", "retryable": false, "fault": {"code": "validation"}
	}`)
}

// rolledBack is what the server answers when a transactional batch leaves nothing: the reply
// of a success with nothing but the transaction in it.
func rolledBack(transaction ...any) msgpack.Map {
	return m(3, m(0, m(0, 1, 1, m(), 2, list(), 4, 5, 5, m(transaction...))))
}

func ended(transaction ...any) msgpack.Map { return m(17, m(0, m(transaction...))) }

func TestTransactionsThatWereNotCommitted(t *testing.T) {
	writes := transactional(`{"a": ` + insert + `}`)
	creates := transactional(`{"a": {"create_table": "notes"}, "b": ` + insert + `}`)
	for _, test := range []struct {
		name, request string
		reply         any
		want          string
	}{
		{"a batch that was rolled back", writes, rolledBack(0, 2, 1, 1, 2, m(0, 85, 9, 64), 3, 85, 7, false), `{
			"kind": "error", "code": "nesting_too_deep",
			"message": "The request is nested past a server limit; simplify it (limit 64)",
			"outcome": "not_applied", "retryable": false,
			"fault": {"code": "nesting_too_deep", "numeric_limit": 64},
			"transaction": {"tx_id": 2, "status": "aborted", "reason": "nesting_too_deep", "abort_code": 85}
		}`},
		{"for a field", writes, rolledBack(0, 2, 1, 1, 2, m(0, 87, 2, 0, 3, list(3), 5, 3), 3, 87, 7, false), `{
			"kind": "error", "code": "type_mismatch", "message": "Field type mismatch",
			"outcome": "not_applied", "retryable": false,
			"details": [{"code": "type_mismatch", "repo": "main", "path": ["age"]}],
			"fault": {"code": "type_mismatch", "repo": "main", "path": ["age"], "row_index": 3},
			"transaction": {"tx_id": 2, "status": "aborted", "reason": "type_mismatch", "abort_code": 87}
		}`},
		// A batch is the whole transaction and can be sent again.
		{"for a conflict", writes, rolledBack(0, 2, 1, 1, 2, m(0, 15), 7, false), `{
			"kind": "error", "code": "tx_conflict", "message": "Transaction conflict",
			"outcome": "not_applied", "retryable": true,
			"fault": {"code": "tx_conflict"},
			"transaction": {"tx_id": 2, "status": "aborted", "reason": "tx_conflict"}
		}`},
		// The table is not undone.
		{"in part", creates, rolledBack(0, 2, 1, 1, 2, m(0, 15), 7, false), `{
			"kind": "error", "code": "tx_conflict", "message": "Transaction conflict",
			"outcome": "unknown", "retryable": false,
			"fault": {"code": "tx_conflict"},
			"transaction": {"tx_id": 2, "status": "aborted", "reason": "tx_conflict"}
		}`},
		{"a commit that may have happened", writes, rolledBack(0, 2, 1, 2, 5, 3, 6, 4, 7, false), `{
			"kind": "error", "code": "wal_outcome_unknown", "message": "WAL outcome unknown",
			"outcome": "unknown", "retryable": false,
			"fault": {"code": "wal_outcome_unknown"},
			"transaction": {"tx_id": 2, "status": "indeterminate", "snapshot_version": 3, "commit_version": 4}
		}`},
		// A commit is only the end of a transaction, and that is over.
		{"a commit for a conflict", commit, ended(0, 2, 1, 1, 2, m(0, 15), 7, false), `{
			"kind": "error", "code": "tx_conflict", "message": "Transaction conflict",
			"outcome": "not_applied", "retryable": false,
			"fault": {"code": "tx_conflict"},
			"transaction": {"tx_id": 2, "status": "aborted", "reason": "tx_conflict"}
		}`},
		// The server may leave out the reason, and then the code as well.
		{"a commit without its reason", commit, ended(0, 2, 1, 1, 3, 16, 7, false), `{
			"kind": "error", "code": "version_conflict", "message": "Version conflict",
			"outcome": "not_applied", "retryable": false,
			"fault": {"code": "version_conflict"},
			"transaction": {"tx_id": 2, "status": "aborted", "abort_code": 16}
		}`},
		{"a commit without a word", commit, ended(0, 2, 1, 1, 7, false), `{
			"kind": "error", "code": "transaction_aborted", "message": "Transaction aborted",
			"outcome": "not_applied", "retryable": false,
			"fault": {"code": "transaction_aborted"},
			"transaction": {"tx_id": 2, "status": "aborted"}
		}`},
	} {
		t.Run(test.name, func(t *testing.T) { same(t, told(t, test.request, test.reply), test.want) })
	}
}

// A warning is no failure: the transaction is committed.
func TestCommitWithAWarning(t *testing.T) {
	transaction := []any{0, 2, 1, 0, 4, m(0, 14), 5, 3, 6, 4, 7, false, 8, 0}
	const committed = `{
		"tx_id": 2, "status": "committed", "error": "wal_durability", "fault": {"code": "wal_durability"},
		"snapshot_version": 3, "commit_version": 4, "materialized": false, "visibility": {"state": "visible"}
	}`
	opened := open(t, commit, ended(transaction...))
	if opened.Outcome != outcome.Applied {
		t.Errorf("the outcome is %v", opened.Outcome)
	}
	text, err := textOf(opened, known)
	if err != nil {
		t.Fatal(err)
	}
	same(t, text, `{"kind": "tx_committed", "transaction": `+committed+`}`)

	// The same in the receipt of one operation.
	same(t, told(t, one(insert), batchWith(0, m(transaction...), 1, list())), `{
		"kind": "batch",
		"response": {
			"id": 1, "execution_plan": [["a"]], "execution_time_us": 5,
			"results": {"a": {"records": [], "receipt": `+committed+`}}
		}
	}`)
}

// Whatever the reply is, its outcome is known as soon as it is there.
func TestOutcomeOfAReply(t *testing.T) {
	for _, test := range []struct {
		name, request string
		reply         any
		want          outcome.Outcome
		readable      bool
	}{
		{"a success", one(insert), recordsOf(), outcome.Applied, true},
		{"a refusal of a read", one(people), refusal(0, 10), outcome.NotApplied, true},
		{"a refusal of a write", one(insert), refusal(0, 10), outcome.Unknown, true},
		{"a proof", one(insert), refusal(0, 7), outcome.NotApplied, true},
		{"an unknown code", one(insert), refusal(0, 114), outcome.Unknown, true},
		{"no reply at all", one(insert), []byte{0xc1}, outcome.Unknown, false},
		{"a root of a newer server", one(insert), m(200, m()), outcome.Unknown, false},
		{"no reply to a read", one(people), []byte{0xc1}, outcome.NotApplied, false},
		{"a success that cannot be read", one(insert), m(3, m(0, m(0, 1, 1, "x"))), outcome.Applied, false},
		{"a refusal that cannot be read", one(insert), refusal(0, "x"), outcome.Unknown, false},
	} {
		opened, err := plan(t, test.request).Open(encode(t, test.reply))
		if (err == nil) != test.readable || opened == nil || opened.Outcome != test.want {
			t.Errorf("%s: got %+v, %v", test.name, opened, err)
		}
	}
}
