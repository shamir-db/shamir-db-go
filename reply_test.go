package shamir

import (
	"errors"
	"reflect"
	"slices"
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
	results := &Results{order: []*Result{{Alias: "missing", Rows: []Row{}, Unread: []string{"QueryResult 77"}, inTx: true}}}
	if _, err := Decode[int](results.Get("missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing record: %v", err)
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != NotApplied {
		t.Errorf("transactional missing record: %v", err)
	}
}

func TestTransactionsReadResultAndRowProvenance(t *testing.T) {
	request := requestOf(t, `{"read": {"from": "users"}}`)
	result := (reading{unread: []string{"QueryResult 77"}, inTx: true}).results(object{
		"read": object{"records": []naming.Record{{Fields: object{"count": "wrong"}}}},
	}, request.Operations()).Get("read")

	if _, err := Decode[struct {
		Count int `shamir:"count"`
	}](result); err == nil {
		t.Fatal("a text decoded as an integer")
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != NotApplied {
		t.Errorf("transactional decode has %v", err)
	}
	if _, err := Decode[struct {
		Count int `shamir:"count"`
	}](result.Rows[0]); err == nil {
		t.Fatal("a copied row decoded a text as an integer")
	} else if failure := new(Error); !errors.As(err, &failure) || failure.Outcome != NotApplied {
		t.Errorf("transactional row decode has %v", err)
	}
	if !slices.Equal(result.Unread, []string{"QueryResult 77"}) {
		t.Errorf("the unread names are %q", result.Unread)
	}
}

func TestAfterRollbackCopiesAppliedCallbackError(t *testing.T) {
	original := &Error{Code: ErrDecode, Message: "misfit", Outcome: Applied}
	transaction := &Tx{state: txOpen, left: NotApplied}
	copy := transaction.afterRollback(original)
	var returned *Error
	if !errors.As(copy, &returned) || returned == original || returned.Outcome != NotApplied || returned.Err != original {
		t.Errorf("returned error is %p (%+v), original is %p", returned, returned, original)
	}
	if original.Outcome != Applied {
		t.Errorf("callback error changed to %v", original.Outcome)
	}

	administered := &Tx{state: txOpen, left: NotApplied, administers: true}
	if got := administered.afterRollback(original); got == original || !errors.As(got, &returned) || returned.Outcome != NotApplied {
		t.Errorf("ordinary callback error after administration was not copied: %v", got)
	}

	immediate := &Error{Code: ErrDecode, Outcome: Applied, Err: &immediateEffectError{}}
	if got := administered.afterRollback(immediate); got != immediate {
		t.Errorf("immediate administrative error was copied: %v", got)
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
		{"ordinary transaction", txDecoded.Get("ordinary"), NotApplied},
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

	callback := &Error{Code: ErrDecode, Message: "misfit", Outcome: Applied}
	transaction := &Tx{state: txOpen, left: NotApplied, administers: true}
	if got := transaction.afterRollback(callback); got == callback {
		t.Fatal("ordinary callback error was not copied after rollback")
	} else if failure := new(Error); !errors.As(got, &failure) || failure.Outcome != NotApplied {
		t.Errorf("ordinary callback error after rollback has %+v", failure)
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
