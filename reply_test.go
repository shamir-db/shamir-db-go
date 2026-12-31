package shamir

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/value"
)

type object = map[string]any

func requestOf(t *testing.T, queries string) *named.Request {
	t.Helper()
	request, err := named.Parse([]byte(`{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": ` + queries + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func txRequestOf(t *testing.T, queries string) *named.Request {
	t.Helper()
	request, err := named.Parse([]byte(`{"op": "tx_execute", "query_version": 5, "db": "app", "tx_handle": 9, "batch": {"id": 1, "queries": ` + queries + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func batchReply(results object, more ...value.Member) *naming.Reply {
	response := object{"id": int64(1), "results": results, "execution_plan": []any{}, "execution_time_us": int64(1500)}
	for _, member := range more {
		response[member.Name] = member.Value
	}
	return &naming.Reply{Kind: "batch", Members: object{"response": response}, Passed: []string{"QueryResult 77"}}
}

func one(number uint64) *uint64 { return &number }

func TestResultsOfABatch(t *testing.T) {
	id := value.RecordID{15: 1}
	request := requestOf(t, `{
		"rows": {"from": "users"},
		"none": {"from": "users"},
		"table": {"describe_table": "users"},
		"pay": {"call": "pay", "params": []},
		"list": {"call": "list", "params": []},
		"no pay": {"call": "pay", "params": []},
		"nested": {"batch": {"id": 2, "queries": {"inner": {"from": "users"}}}},
		"loop": {"over": [1, 2], "bind_row": "row", "for_each": {"id": 1, "queries": {"add": {"insert_into": "users", "values": [{"n": 1}]}}}},
		"no loop": {"over": [], "bind_row": "row", "for_each": {"id": 1, "queries": {"get": {"from": "users"}}}},
		"left out": {"from": "users"}
	}`)
	reply := replyOf(batchReply(object{
		"rows": object{
			"records":         []naming.Record{{ID: id.String(), Fields: object{"name": "Ada"}}, {Fields: object{"count": int64(2)}}},
			"versions":        []any{int64(4), int64(5)},
			"pagination":      object{"total_count": int64(9), "current_page": int64(2), "has_next": true, "has_prev": false},
			"stats":           object{"index_used": "by_name", "records_scanned": int64(7), "records_returned": int64(2), "execution_time_us": int64(20)},
			"explain":         object{"plan_type": "IndexScan", "index_used": "by_name", "estimated_rows": int64(3)},
			"corrupt_records": []any{object{"table": "users", "id": id.String()}},
		},
		"none":    object{"records": []naming.Record{}, "skipped": true},
		"table":   object{"records": []naming.Record{{Fields: object{"describe_table": "users"}}}},
		"pay":     object{"records": []naming.Record{}, "value": int64(3)},
		"list":    object{"records": []naming.Record{}},
		"no pay":  object{"records": []naming.Record{}, "skipped": true},
		"no loop": object{"records": []naming.Record{}, "value": []any{}},
		"nested": object{"records": []naming.Record{}, "value": object{
			"inner": object{"records": []naming.Record{{Fields: object{"name": "Bo"}}}},
		}},
		"loop": object{"records": []naming.Record{}, "value": []any{
			object{"add": object{"records": []naming.Record{}, "receipt": object{"tx_id": int64(8), "status": "committed", "commit_version": int64(41)}}},
			object{},
		}},
	}, value.Member{Name: "transaction", Value: object{
		"tx_id": int64(9), "status": "committed", "snapshot_version": int64(40), "commit_version": int64(42), "error": "wal_durability",
		"visibility": object{"state": "pending", "reason": "timeout", "visible_through": int64(41)},
	}}), request, nil)

	if reply.Kind != "batch" || len(reply.Members) != 0 || !slices.Equal(reply.Unread, []string{"QueryResult 77"}) {
		t.Errorf("the reply is %+v", reply)
	}
	results := reply.Results
	if results.Duration != 1500*time.Microsecond || !slices.Equal(results.Unread, reply.Unread) {
		t.Errorf("the results are %+v", results)
	}
	if want := (&Transaction{
		ID: 9, Status: "committed", SnapshotVersion: 40, CommitVersion: 42, Pending: true, PendingReason: "timeout", VisibleThrough: 41,
		Warning: "wal_durability",
	}); !reflect.DeepEqual(results.Transaction, want) {
		t.Errorf("the transaction is %+v", results.Transaction)
	}
	var order []string
	for result := range results.All() {
		order = append(order, result.Alias)
	}
	if want := []string{"rows", "none", "table", "pay", "list", "no pay", "nested", "loop", "no loop"}; !slices.Equal(order, want) {
		t.Errorf("the order is %q, want %q", order, want)
	}
	if got, want := results.Get("rows"), (&Result{
		Alias:    "rows",
		Rows:     []Row{{ID: id, Fields: object{"name": "Ada"}}, {Fields: object{"count": int64(2)}}},
		Page:     &PageInfo{Total: one(9), Page: one(2), HasNext: true},
		Versions: []uint64{4, 5},
		Corrupt:  []CorruptRecord{{Table: "users", ID: id}},
		Stats:    &Stats{Index: "by_name", Scanned: 7, Returned: 2, Duration: 20 * time.Microsecond},
		Explain:  &Explain{Plan: "IndexScan", Index: "by_name", Rows: one(3)},
		Unread:   []string{"QueryResult 77"},
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("the rows are %+v", got)
	}
	if got := results.Get("@none"); got == nil || !got.Skipped || got.Rows == nil || len(got.Rows) != 0 {
		t.Errorf("a skipped operation is %+v", got)
	}
	if results.Get("left out") != nil || (*Results)(nil).Get("rows") != nil {
		t.Error("a result that is not there is nil")
	}
	for range (*Results)(nil).All() {
		t.Error("no results have one")
	}
	if got := results.Get("table"); got.Receipt["describe_table"] != "users" || got.Rows != nil {
		t.Errorf("the receipt is %+v", got)
	}
	if got := results.Get("pay"); got.Value != any(int64(3)) {
		t.Errorf("the value is %v", got.Value)
	}
	// A function that gives nothing gives null, and no records.
	if got, err := Decode[*int](results.Get("list")); err != nil || got != nil {
		t.Errorf("nothing is %v, %v", got, err)
	}
	if got, err := Decode[*int](results.Get("no pay")); !errors.Is(err, ErrDecode) {
		t.Errorf("a call that was skipped has given %v, %v", got, err)
	}
	for _, alias := range []string{"nested", "loop", "no loop"} {
		if rows, err := Decode[[]object](results.Get(alias)); !errors.Is(err, ErrDecode) {
			t.Errorf("%s: the results of other operations became the rows %v, %v", alias, rows, err)
		}
	}
	if got := results.Get("nested").Results.Get("inner"); got == nil || got.Rows[0].Fields["name"] != "Bo" {
		t.Errorf("the inner result is %+v", got)
	}
	turns := results.Get("loop").Turns
	if len(turns) != 2 || turns[0].Get("add").Transaction.CommitVersion != 41 || turns[1].Get("add") != nil {
		t.Errorf("the turns are %+v", turns)
	}
	if got := results.Get("nested").Results.Unread; !slices.Equal(got, reply.Unread) {
		t.Errorf("the inner results say that %q is unread", got)
	}
}

func TestPagesAndRecords(t *testing.T) {
	next, err := named.Parse([]byte(`{"op": "fetch_next", "cursor_id": 5}`))
	if err != nil {
		t.Fatal(err)
	}
	page := replyOf(&naming.Reply{Kind: "cursor_page", Members: object{
		"cursor_id": int64(5), "has_more": true, "page": object{"records": []naming.Record{{Fields: object{"name": "Ada"}}}},
	}}, next, nil)
	if page.Cursor != 5 || !page.More || len(page.Page.Rows) != 1 || len(page.Members) != 0 {
		t.Errorf("the page is %+v", page)
	}
	record := replyOf(&naming.Reply{Kind: "record", Members: object{"record": naming.Record{Fields: object{"name": "Ada"}}}}, next, nil)
	if record.Page == nil || record.Page.Rows[0].Fields["name"] != "Ada" || len(record.Members) != 0 {
		t.Errorf("the record is %+v", record)
	}
	status := replyOf(&naming.Reply{Kind: "ddl_op_status", Members: object{"status": nil}}, next, nil)
	if _, there := status.Members["status"]; !there || status.Page != nil || status.Results != nil {
		t.Errorf("another reply is %+v", status)
	}
}

func TestMissingDecodeInTransactionIsNotApplied(t *testing.T) {
	state := &transactionOutcome{}
	state.store(NotApplied)
	results := &Results{order: []*Result{{Alias: "missing", Rows: []Row{}, Unread: []string{"QueryResult 77"}, inTx: true, txOutcome: state}}}
	if _, err := Decode[int](results.Get("missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing record: %v", err)
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != NotApplied {
		t.Errorf("transactional missing record: %v", err)
	}
}

// Nobody follows a transaction that no Tx has, so nothing is known of its writes.
func TestTransactionsReadResultAndRowProvenance(t *testing.T) {
	request := requestOf(t, `{"read": {"from": "users"}}`)
	result := (reading{unread: []string{"QueryResult 77"}, inTx: true}).results(object{
		"read": object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}},
	}, request.Operations()).Get("read")

	if _, err := Decode[struct {
		Count int `shamir:"count"`
	}](result); err == nil {
		t.Fatal("a text decoded as an integer")
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != OutcomeUnknown {
		t.Errorf("transactional decode has %v", err)
	}
	if _, err := Decode[struct {
		Count int `shamir:"count"`
	}](result.Rows[0]); err == nil {
		t.Fatal("a copied row decoded a text as an integer")
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != OutcomeUnknown {
		t.Errorf("transactional row decode has %v", err)
	}
	if !slices.Equal(result.Unread, []string{"QueryResult 77"}) {
		t.Errorf("the unread names are %q", result.Unread)
	}
}

func TestDecodeNilResultIsUnknown(t *testing.T) {
	for name, from := range map[string]Answer{
		"result": (*Result)(nil),
		"reply":  (*Reply)(nil),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode[int](from); !errors.Is(err, ErrDecode) {
				t.Fatalf("nil %s: %v", name, err)
			} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != OutcomeUnknown {
				t.Errorf("nil %s outcome: %+v", name, failure)
			}
		})
	}
}

func TestForeignRestartIsLeftUntouched(t *testing.T) {
	foreign := &Error{Code: ErrTransactionConflict, Restart: true}
	transaction := &Tx{}
	if again, result := transaction.restartResult(foreign); again || result != foreign || !foreign.Restart {
		t.Fatalf("foreign restart changed: again=%v, result=%v", again, result)
	}
}

func TestPriorAdministrationDoesNotChangeOrdinaryBatchFailure(t *testing.T) {
	request := requestOf(t, `{"ordinary": {"from": "users"}}`)
	failure := &Error{Code: ErrTransactionConflict, Fault: &Fault{}, Outcome: NotApplied}
	tx := &Tx{state: txOpen, working: 1, administers: true, link: &link.Link{}}
	if tx.judgeBatch(failure, outcome.Of(request)) {
		t.Fatal("ordinary batch failure ended the transaction")
	}
	if failure.Restart || tx.conflict != nil || failure.Outcome != NotApplied {
		t.Errorf("ordinary conflict after prior administration: %+v", failure)
	}

	applied := &Error{Code: ErrProtocol, Outcome: Applied}
	tx = &Tx{state: txOpen, working: 1, administers: true, link: &link.Link{}}
	tx.judgeBatch(applied, outcome.Of(request))
	if applied.Outcome != NotApplied {
		t.Errorf("ordinary batch kept applied outcome after prior administration: %+v", applied)
	}
}

func TestSuccessfulAdministrationClearsRestartableConflict(t *testing.T) {
	ordinary := requestOf(t, `{"ordinary": {"from": "users"}}`)
	admin := requestOf(t, `{"admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`)
	conflict := &Error{Code: ErrTransactionConflict, Fault: &Fault{}, Outcome: NotApplied}
	tx := &Tx{state: txOpen, working: 1, link: &link.Link{}}
	tx.judgeBatch(conflict, outcome.Of(ordinary))
	if !conflict.Restart || tx.conflict != conflict {
		t.Fatalf("conflict was not recorded for restart: %+v", conflict)
	}

	tx.working = 1
	tx.succeeded(outcome.Of(admin))
	if retryable := conflict == tx.conflict; retryable {
		t.Errorf("the previous conflict still makes the callback retryable: %+v", conflict)
	}
}

func TestAdministrativeDecodeErrorIsApplied(t *testing.T) {
	request := requestOf(t, `{"ordinary": {"from": "users"}, "admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`)
	decoded := replyOf(batchReply(object{
		"ordinary": object{"records": []naming.Record{{Fields: object{"index": "wrong"}}}},
		"admin":    object{"records": []naming.Record{{Fields: object{"index": "wrong"}}}},
	}), request, nil).Results
	txRequest, err := named.Parse([]byte(`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":9,"batch":{"id":1,"queries":{"ordinary":{"from":"users"},"admin":{"create_index":"by_name","table":"users","fields":[["name"]]}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	txDecoded := replyOf(batchReply(object{
		"ordinary": object{"records": []naming.Record{{Fields: object{"index": "wrong"}}}},
		"admin":    object{"records": []naming.Record{{Fields: object{"index": "wrong"}}}},
	}), txRequest, nil).Results

	for _, test := range []struct {
		name   string
		result *Result
		want   Outcome
	}{
		{"ordinary outside transaction", decoded.Get("ordinary"), Applied},
		{"admin outside transaction", decoded.Get("admin"), Applied},
		{"ordinary transaction that nobody follows", txDecoded.Get("ordinary"), OutcomeUnknown},
		{"admin transaction", txDecoded.Get("admin"), Applied},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Decode[struct {
				Index int `shamir:"index"`
			}](test.result); err == nil {
				t.Fatal("a text decoded as an integer")
			} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != test.want {
				t.Errorf("decode error has %+v, want outcome %v", err, test.want)
			}
		})
	}
}

func TestStatesOfAnIndex(t *testing.T) {
	request := requestOf(t, `{"a": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`)
	for _, test := range []struct {
		status any
		state  string
		fault  object
	}{
		{"in_progress", "in_progress", nil},
		{object{"succeeded": object{"completed_at": int64(1)}}, "succeeded", nil},
		{object{"failed": object{"fault": object{"code": "internal"}}}, "failed", object{"code": "internal"}},
	} {
		got := replyOf(batchReply(object{"a": object{"records": []naming.Record{}, "op_id": "7", "ddl_status": test.status}}), request, nil).Results.Get("a")
		if got.OperationID != "7" || got.State != test.state || !reflect.DeepEqual(got.StateFault, test.fault) {
			t.Errorf("%v: got %+v", test.status, got)
		}
	}
}

func TestTransactionOutcomeIsLiveForResultsAndCopiedRows(t *testing.T) {
	for _, test := range []struct {
		name  string
		begin func(*Tx, outcome.Effects)
		end   Outcome
	}{
		{"open", func(tx *Tx, _ outcome.Effects) { tx.start(txOpen) }, NotApplied},
		{"broken", func(tx *Tx, effects outcome.Effects) {
			tx.start(txOpen)
			tx.succeeded(effects)
			tx.protocolFailure("unexpected reply", effects)
		}, NotApplied},
		{"committing", func(tx *Tx, _ outcome.Effects) { tx.start(txCommitting) }, OutcomeUnknown},
		{"committed", func(tx *Tx, _ outcome.Effects) {
			tx.start(txCommitting)
			tx.mu.Lock()
			tx.done()
			tx.finish(Applied, whyCommitted)
			tx.mu.Unlock()
		}, Applied},
		{"rolled back", func(tx *Tx, _ outcome.Effects) {
			tx.start(txOpen)
			tx.mu.Lock()
			tx.done()
			tx.finish(NotApplied, whyRolledBack)
			tx.mu.Unlock()
		}, NotApplied},
		{"unknown", func(tx *Tx, _ outcome.Effects) {
			tx.start(txCommitting)
			tx.mu.Lock()
			tx.done()
			tx.finish(OutcomeUnknown, whyUnknown)
			tx.mu.Unlock()
		}, OutcomeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			alias, request := "read", txRequestOf(t, `{"read": {"from": "users"}}`)
			if test.name == "broken" {
				alias, request = "write", txRequestOf(t, `{"write": {"insert_into": "users", "values": [{"count": 1}]}}`)
			}
			results := replyOf(batchReply(object{alias: object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}}}), request, nil).Results
			tx := &Tx{state: txOpen, outcome: &transactionOutcome{}, link: &link.Link{}}
			effects := outcome.Of(request)
			results.setTransactionOutcome(tx.outcome, effects)
			row := results.Get(alias).Rows[0]
			test.begin(tx, effects)
			if got := tx.outcome.load(); got != test.end {
				t.Fatalf("transaction outcome is %v, want %v", got, test.end)
			}
			for name, answer := range map[string]Answer{"result": results.Get(alias), "copied row": row} {
				if _, err := Decode[struct {
					Count int `shamir:"count"`
				}](answer); err == nil {
					t.Errorf("%s decoded a text as an integer", name)
				} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != test.end {
					t.Errorf("%s decode outcome is %+v, want %v", name, failure, test.end)
				}
			}
		})
	}
}

func TestAReceiptWithATimeInATransactionIsApplied(t *testing.T) {
	request := txRequestOf(t, `{"admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}, "read": {"from": "users"}}`)
	records := []naming.Record{{Fields: object{"created_at_ns": "wrong"}}}
	results := replyOf(batchReply(object{"admin": object{"records": []naming.Record{}}, "read": object{"records": records}}), request, nil).Results
	state := &transactionOutcome{}
	state.store(NotApplied)
	results.setTransactionOutcome(state, outcome.Of(request))
	receipt := results.Get("admin")
	receipt.Receipt = object{"created_at_ns": uint64(1_700_000_000_000_000_001)}
	if got, err := Decode[struct {
		At time.Time `shamir:"created_at_ns"`
	}](receipt); err != nil || got.At.UnixNano() != 1_700_000_000_000_000_001 {
		t.Errorf("the time of the receipt is %v, %v", got.At, err)
	}
	for alias, want := range map[string]Outcome{"admin": Applied, "read": NotApplied} {
		_, err := Decode[struct {
			At bool `shamir:"created_at_ns"`
		}](results.Get(alias))
		if failure := new(Error); !errors.As(err, &failure) || failure.Code != ErrDecode || failure.Outcome != want {
			t.Errorf("%s: got %+v, want %v", alias, err, want)
		}
	}
}

func TestNestedAndLoopResultsKeepIndividualOutcomes(t *testing.T) {
	write := `{"insert_into": "users", "values": [{"count": "wrong"}]}`
	admin := `{"create_index": "by_name", "table": "users", "fields": [["name"]]}`
	read := `{"from": "users"}`
	for _, test := range []struct {
		name, queries string
		response      object
		state         Outcome
		parent        Outcome
		children      map[string]Outcome
	}{
		{
			name:    "nested mixed write and administration",
			queries: `{"nested": {"batch": {"id": 2, "queries": {"write": ` + write + `, "admin": ` + admin + `}}}}`,
			response: object{"nested": object{"records": []naming.Record{}, "value": object{
				"write": object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}},
				"admin": object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}},
			}}},
			state: NotApplied, parent: OutcomeUnknown, children: map[string]Outcome{"write": NotApplied, "admin": Applied},
		},
		{
			name:    "for_each administration and read",
			queries: `{"loop": {"over": [1], "bind_row": "row", "for_each": {"id": 3, "queries": {"admin": ` + admin + `, "read": ` + read + `}}}}`,
			response: object{"loop": object{"records": []naming.Record{}, "value": []any{object{
				"admin": object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}},
				"read":  object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}},
			}}}},
			state: NotApplied, parent: Applied, children: map[string]Outcome{"admin": Applied, "read": NotApplied},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := txRequestOf(t, test.queries)
			results := replyOf(batchReply(test.response), request, nil).Results
			state := &transactionOutcome{}
			state.store(test.state)
			results.setTransactionOutcome(state, outcome.Of(request))
			parent := results.Get("nested")
			var children *Results
			if parent != nil {
				children = parent.Results
			} else {
				parent = results.Get("loop")
				children = parent.Turns[0]
			}
			if _, err := Decode[int](parent); err == nil {
				t.Errorf("parent decoded without an error")
			} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != test.parent {
				t.Errorf("parent decode outcome is %+v, want %v", failure, test.parent)
			}
			if got := state.load(); got != test.state {
				t.Errorf("transaction outcome is %v, want %v", got, test.state)
			}
			for alias, want := range test.children {
				child := children.Get(alias)
				if child == nil {
					t.Fatalf("missing child %q", alias)
				}
				if _, err := Decode[struct {
					Count int `shamir:"count"`
				}](child); err == nil {
					t.Errorf("%s decoded a text as an integer", alias)
				} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != want {
					t.Errorf("%s decode outcome is %+v, want %v", alias, failure, want)
				}
			}
		})
	}
}

func TestProtocolFailureOutcomeByBatchEffects(t *testing.T) {
	for _, test := range []struct {
		name, queries string
		want          Outcome
		state         txState
	}{
		{"read", `{"read": {"from": "users"}}`, NotApplied, txOpen},
		{"write", `{"write": {"insert_into": "users", "values": [{"n": 1}]}}`, NotApplied, txBroken},
		{"mixed", `{"write": {"insert_into": "users", "values": [{"n": 1}]}, "admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`, OutcomeUnknown, txBroken},
		{"admin", `{"admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`, Applied, txBroken},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := txRequestOf(t, test.queries)
			tx := &Tx{state: txOpen, outcome: &transactionOutcome{}}
			tx.outcome.store(NotApplied) // as start does
			failure := tx.protocolFailure("unexpected reply", outcome.Of(request))
			if failure.Outcome != test.want || tx.state != test.state || tx.outcome.load() != NotApplied {
				t.Errorf("failure=%+v state=%d shared=%v, want outcome %v and state %d", failure, tx.state, tx.outcome.load(), test.want, test.state)
			}
		})
	}
}

func TestAppliedCanceledWriteMakesCommitRollbackOnly(t *testing.T) {
	request := txRequestOf(t, `{"write": {"insert_into": "users", "values": [{"n": 1}]}}`)
	tx := &Tx{db: "app", id: 1, state: txOpen, working: 1, turn: make(chan struct{}, 1), link: &link.Link{}}
	failure := &Error{Code: ErrCanceled, Outcome: Applied}
	tx.judgeBatch(failure, outcome.Of(request))
	if failure.Outcome != NotApplied || tx.state != txBroken {
		t.Fatalf("canceled write left %+v and transaction state %d", failure, tx.state)
	}
	if _, err := tx.Commit(context.Background()); !errors.Is(err, ErrTransactionRollbackOnly) {
		t.Errorf("commit of rollback-only transaction: %v", err)
	}
}

func TestCanceledConcurrentCommitKeepsCommittingTurn(t *testing.T) {
	tx := &Tx{db: "app", id: 1, state: txCommitting, turn: make(chan struct{}, 1)}
	tx.turn <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tx.Commit(ctx); !errors.Is(err, ErrCanceled) {
		t.Fatalf("commit waiting for the turn: %v", err)
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != OutcomeUnknown {
		t.Errorf("canceled waiting commit outcome: %+v, want %v", failure, OutcomeUnknown)
	}
	if tx.state != txCommitting || len(tx.turn) != 1 {
		t.Errorf("canceled waiter changed in-flight commit: state=%d held turns=%d", tx.state, len(tx.turn))
	}
}

func TestStaleRestartIsCopiedAfterAdministrationOrCommit(t *testing.T) {
	ordinary := txRequestOf(t, `{"ordinary": {"from": "users"}}`)
	admin := txRequestOf(t, `{"admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`)
	for _, test := range []struct {
		name string
		act  func(*Tx)
	}{
		{"successful administration", func(tx *Tx) {
			tx.mu.Lock()
			tx.working = 1
			tx.mu.Unlock()
			tx.succeeded(outcome.Of(admin))
		}},
		{"commit unknown", func(tx *Tx) {
			tx.start(txCommitting)
			tx.judgeCommit(&Error{Code: ErrConnection, Outcome: OutcomeUnknown})
		}},
		{"commit applied", func(tx *Tx) {
			tx.start(txCommitting)
			tx.judgeCommit(&Error{Code: ErrProtocol, Outcome: Applied})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := &Tx{state: txOpen, working: 1, link: &link.Link{}}
			conflict := &Error{Code: ErrTransactionConflict, Fault: &Fault{}, Outcome: NotApplied}
			tx.judgeBatch(conflict, outcome.Of(ordinary))
			if !conflict.Restart || tx.conflict != conflict {
				t.Fatalf("initial conflict was not restartable: %+v", conflict)
			}
			test.act(tx)
			again, result := tx.restartResult(conflict)
			copy, ok := result.(*Error)
			if again || !ok || copy == conflict || copy.Restart || !conflict.Restart {
				t.Errorf("stale restart result: again=%v result=%+v original=%+v", again, result, conflict)
			}
		})
	}
}

// A wrapper keeps its words and its errors around a conflict that no longer allows a repetition.
func TestAStaleRestartKeepsItsWrapper(t *testing.T) {
	busy := errors.New("the order is busy")
	tx := &Tx{state: txOpen}
	conflict := &Error{Code: ErrTransactionConflict, Fault: &Fault{}, Outcome: NotApplied, Restart: true, restartTx: tx}
	again, result := tx.restartResult(fmt.Errorf("order 7: %w: %w", busy, conflict))
	var failure *Error
	if again || !errors.Is(result, busy) || !errors.Is(result, ErrTransactionConflict) || !strings.HasPrefix(result.Error(), "order 7: ") ||
		!errors.As(result, &failure) || failure.Restart || failure == conflict || !conflict.Restart {
		t.Errorf("again=%v result=%v failure=%+v", again, result, failure)
	}
}

// The first of two conflicts of one transaction still allows its repetition.
func TestTheFirstOfTwoConflictsRestarts(t *testing.T) {
	ordinary := outcome.Of(txRequestOf(t, `{"ordinary": {"from": "users"}}`))
	tx := &Tx{state: txOpen, working: 2, link: &link.Link{}}
	first := &Error{Code: ErrLockTimeout, Fault: &Fault{}, Outcome: NotApplied}
	tx.judgeBatch(first, ordinary)
	tx.judgeBatch(&Error{Code: ErrLockTimeout, Fault: &Fault{}, Outcome: NotApplied}, ordinary)
	if again, result := tx.restartResult(first); !again || result != error(first) || !first.Restart {
		t.Errorf("again=%v result=%+v", again, result)
	}
}

// Why only a rollback is left is told as it is, and what was never sent breaks nothing.
func TestWhyATransactionIsBroken(t *testing.T) {
	write := outcome.Of(txRequestOf(t, `{"write": {"insert_into": "users", "values": [{"n": 1}]}}`))
	mixed := outcome.Of(txRequestOf(t, `{"write": {"insert_into": "users", "values": [{"n": 1}]}, "admin": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`))
	for name, test := range map[string]struct {
		failure *Error
		effects outcome.Effects
		state   txState
		why     string
	}{
		"no answer":           {&Error{Code: ErrConnection, Outcome: OutcomeUnknown}, write, txBroken, whyUnanswered},
		"an unreadable reply": {&Error{Code: ErrProtocol, Outcome: Applied}, write, txBroken, whyUnreadable},
		"a refused mixed one": {&Error{Code: ErrValidation, Fault: &Fault{}, Outcome: OutcomeUnknown}, mixed, txBroken, whyUnreadable},
		"nothing was sent":    {&Error{Code: ErrProtocol, Outcome: NotApplied}, write, txOpen, ""},
	} {
		tx := &Tx{state: txOpen, working: 1, link: &link.Link{}}
		tx.judgeBatch(test.failure, test.effects)
		if tx.state != test.state || tx.why != test.why {
			t.Errorf("%s: state %d, %q", name, tx.state, tx.why)
		}
	}
}

// A Commit that gives up beside another one that waits can not say what that one will do.
func TestACommitBesideAWaitingCommit(t *testing.T) {
	tx := &Tx{db: "app", id: 1, state: txOpen, turn: make(chan struct{}, 1), link: &link.Link{}}
	tx.turn <- struct{}{} // a batch is at work
	waiting, stop := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := tx.Commit(waiting)
		first <- err
	}()
	for counted := 0; counted == 0; runtime.Gosched() {
		tx.mu.Lock()
		counted = tx.commits
		tx.mu.Unlock()
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	var failure *Error
	if _, err := tx.Commit(ended); !errors.As(err, &failure) || failure.Outcome != OutcomeUnknown {
		t.Errorf("beside a waiting commit: %v", err)
	}
	stop()
	if err := <-first; !errors.As(err, &failure) || failure.Outcome != NotApplied {
		t.Errorf("the only commit left: %v", err)
	}
}
