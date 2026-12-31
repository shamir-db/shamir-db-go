package shamir

import (
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/receipt"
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
		"visibility":   object{"state": "pending", "reason": "timeout", "visible_through": int64(41), "blocking_version": int64(42)},
		"materialized": false,
	}}), request, nil)

	if reply.Kind != "batch" || len(reply.Members) != 0 || !slices.Equal(reply.Unread, []string{"QueryResult 77"}) {
		t.Errorf("the reply is %+v", reply)
	}
	results := reply.Results
	if results.Duration != 1500*time.Microsecond || !slices.Equal(results.Unread, reply.Unread) {
		t.Errorf("the results are %+v", results)
	}
	if results.ID != int64(1) || !reflect.DeepEqual(results.Plan, [][]string{}) || results.EdgeProvenance != nil {
		t.Errorf("batch metadata is id=%v plan=%v provenance=%v", results.ID, results.Plan, results.EdgeProvenance)
	}
	if want := (&Transaction{
		ID: 9, Status: "committed", SnapshotVersion: 40, CommitVersion: 42, Materialized: false, Pending: true, PendingReason: "timeout", VisibleThrough: 41, BlockingVersion: 42,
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
	if got := replyOf(batchReply(object{}, value.Member{Name: "edge_provenance", Value: object{"then": object{"first": "explicit", "base": "data_flow"}}}), request, nil).Results.EdgeProvenance; !reflect.DeepEqual(got, map[string]map[string]string{"then": {"first": "explicit", "base": "data_flow"}}) {
		t.Errorf("edge provenance is %v", got)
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
	const indexID = "1111111111111111"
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
	status := replyOf(&naming.Reply{Kind: "ddl_op_status", Members: object{"status": object{
		"op_id": indexID, "kind": object{"create_hash_index": object{"index_name": "by_name", "table_name": "users"}}, "state": object{"succeeded": object{"completed_at": int64(17), "completed_at_restart": int64(18)}},
	}}}, next, nil)
	work, err := Decode[receipt.IndexWork](&Reply{Kind: status.Kind, Members: status.Members})
	if err != nil || work.Status == nil || work.Status.ID.String() != indexID || work.Status.Kind.Kind != "create_hash_index" || work.Status.Kind.IndexName != "by_name" || work.Status.Kind.TableName != "users" || work.Status.State.State != "succeeded" || work.Status.State.CompletedAt == nil || *work.Status.State.CompletedAt != 17 || work.Status.State.CompletedAtRestart == nil || *work.Status.State.CompletedAtRestart != 18 {
		t.Errorf("typed index status = %+v, %v", work, err)
	}
	missing, err := Decode[receipt.IndexWork](&Reply{Kind: "ddl_op_status", Members: object{"status": nil}})
	if err != nil || missing.Status != nil {
		t.Errorf("missing index status = %+v, %v", missing, err)
	}
	failed, err := Decode[receipt.IndexWork](&Reply{Kind: "ddl_op_status", Members: object{"status": object{
		"op_id": indexID, "kind": "other", "state": object{"failed": object{"fault": object{"code": "internal"}}},
	}}})
	if err != nil || failed.Status == nil || failed.Status.Kind.Kind != "other" || failed.Status.State.State != "failed" || failed.Status.State.Fault["code"] != "internal" {
		t.Errorf("typed failed status = %+v, %v", failed, err)
	}
	inProgress, err := Decode[receipt.IndexWork](&Reply{Kind: "ddl_op_status", Members: object{"status": object{
		"op_id": indexID, "kind": "other", "state": "in_progress",
	}}})
	if err != nil || inProgress.Status == nil || inProgress.Status.Kind.Kind != "other" || inProgress.Status.State.State != "in_progress" {
		t.Errorf("typed in-progress status = %+v, %v", inProgress, err)
	}
	for _, test := range []struct {
		name   string
		status object
	}{
		{"multiple kind variants", object{"kind": object{"other": object{}, "create_hash_index": object{}}, "state": "in_progress"}},
		{"multiple state variants", object{"kind": "other", "state": object{"in_progress": object{}, "succeeded": object{}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			members := object{"op_id": indexID}
			for name, value := range test.status {
				members[name] = value
			}
			_, err := Decode[receipt.IndexWork](&Reply{Kind: "ddl_op_status", Members: object{"status": members}})
			if !errors.Is(err, ErrDecode) {
				t.Errorf("multiple union variants error = %v, want ErrDecode", err)
			}
		})
	}
	if _, there := status.Members["status"]; !there || status.Page != nil || status.Results != nil {
		t.Errorf("another reply is %+v", status)
	}
}

func TestVisibilityTimeoutKeepsAllThreePositions(t *testing.T) {
	request, err := named.Parse([]byte(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	plan := naming.NewPlan(request, nil)
	body, err := hex.DecodeString("8102840081000a012b02280329")
	if err != nil {
		t.Fatal(err)
	}
	opened, err := plan.Open(body)
	if err != nil {
		t.Fatal(err)
	}
	got := refusalOf(opened.Refusal())
	if got == nil || got.Code != "internal" || got.Requested != 43 || got.VisibleThrough != 40 || got.BlockingVersion != 41 {
		t.Fatalf("public visibility timeout error is %+v", got)
	}
}

func TestMaterializedAndPendingVisibility(t *testing.T) {
	for _, test := range []struct {
		name    string
		members object
		want    bool
	}{
		{"pending", object{"tx_id": int64(1), "status": "committed", "materialized": false, "visibility": object{"state": "pending", "visible_through": int64(7), "blocking_version": int64(8), "reason": "timeout"}}, false},
		{"missing materialized defaults true", object{"tx_id": int64(1), "status": "committed"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			transaction := transactionOf(test.members)
			if transaction.Materialized != test.want {
				t.Errorf("materialized=%v, want %v", transaction.Materialized, test.want)
			}
			if test.name == "pending" && (!transaction.Pending || transaction.VisibleThrough != 7 || transaction.BlockingVersion != 8) {
				t.Errorf("pending visibility was lost: %+v", transaction)
			}
		})
	}
}

func TestRepliesPreserveBatchIDAndEdgeProvenance(t *testing.T) {
	request := requestOf(t, `{"a": {"from": "users"}, "b": {"from": "users", "after": ["a"]}}`)
	response := object{"id": "batch-x", "results": object{}, "execution_plan": []any{[]any{"a"}, []any{"b"}}, "edge_provenance": object{"b": object{"a": "explicit"}}, "execution_time_us": int64(5)}
	got := replyOf(&naming.Reply{Kind: "batch", Members: object{"response": response}}, request, nil).Results
	if got.ID != "batch-x" || !reflect.DeepEqual(got.Plan, [][]string{{"a"}, {"b"}}) || !reflect.DeepEqual(got.EdgeProvenance, map[string]map[string]string{"b": {"a": "explicit"}}) {
		t.Errorf("got id=%v plan=%v provenance=%v", got.ID, got.Plan, got.EdgeProvenance)
	}
}

func TestStatesOfAnIndex(t *testing.T) {
	request := requestOf(t, `{"a": {"create_index": "by_name", "table": "users", "fields": [["name"]]}}`)
	for _, test := range []struct {
		status             any
		state              string
		fault              object
		completedAt        *uint64
		completedAtRestart *uint64
	}{
		{"in_progress", "in_progress", nil, nil, nil},
		{object{"succeeded": object{"completed_at": int64(1), "completed_at_restart": int64(2)}}, "succeeded", nil, one(1), one(2)},
		{object{"failed": object{"fault": object{"code": "internal"}}}, "failed", object{"code": "internal"}, nil, nil},
	} {
		got := replyOf(batchReply(object{"a": object{"records": []naming.Record{}, "op_id": "7", "ddl_status": test.status}}), request, nil).Results.Get("a")
		if got.OperationID != "7" || got.State != test.state || !reflect.DeepEqual(got.StateFault, test.fault) || !reflect.DeepEqual(got.CompletedAt, test.completedAt) || !reflect.DeepEqual(got.CompletedAtRestart, test.completedAtRestart) {
			t.Errorf("%v: got %+v", test.status, got)
		}
	}
	namedRequest := NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"create_index":"by_name","table":"users","fields":[["name"]]}}}}`)
	namedReply, err := ParseNamedReply([]byte(`{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"op_id":"7","ddl_status":{"succeeded":{"completed_at":1,"completed_at_restart":2}}}},"execution_plan":[],"execution_time_us":0}}`), namedRequest)
	if err != nil {
		t.Fatal(err)
	}
	got := namedReply.Results.Get("a")
	if got.State != "succeeded" || got.CompletedAt == nil || *got.CompletedAt != 1 || got.CompletedAtRestart == nil || *got.CompletedAtRestart != 2 {
		t.Errorf("named index completion is %+v", got)
	}
}

func TestParseNamedReplyIndexFaultShapes(t *testing.T) {
	const opID = "8C2kCzsB2fJy9MiZos1mS"
	rootRequest := NamedJSON(`{"op":"get_ddl_op_status","db":"app","repo":"main","table":"users","op_id":"` + opID + `"}`)
	batchRequest := NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"create_index":"by_name","table":"users","fields":[["name"]]}}}}`)
	fault := `{"code":"rename_index_failed","repo":"main","path":["users","name"],"op_trace":["a"],"row_index":2}`
	for _, test := range []struct {
		name      string
		request   Request
		reply     string
		wantBatch bool
		wantValid bool
	}{
		{
			name:      "root status decodes named fault",
			request:   rootRequest,
			reply:     `{"kind":"ddl_op_status","status":{"op_id":"` + opID + `","kind":{"rename_index2":{"old_name":"a","new_name":"b"}},"state":{"failed":{"fault":` + fault + `}}}}`,
			wantValid: true,
		},
		{
			name:    "root status rejects numeric code",
			request: rootRequest,
			reply:   `{"kind":"ddl_op_status","status":{"op_id":"` + opID + `","kind":{"rename_index2":{"old_name":"a","new_name":"b"}},"state":{"failed":{"fault":{"code":98}}}}}`,
		},
		{
			name:      "batch status decodes named fault",
			request:   batchRequest,
			reply:     `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"ddl_status":{"failed":{"fault":` + fault + `}}}},"execution_plan":[],"execution_time_us":0}}`,
			wantBatch: true,
			wantValid: true,
		},
		{
			name:      "batch status rejects numeric code",
			request:   batchRequest,
			reply:     `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"ddl_status":{"failed":{"fault":{"code":98}}}}},"execution_plan":[],"execution_time_us":0}}`,
			wantBatch: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := ParseNamedReply([]byte(test.reply), test.request)
			if !test.wantValid {
				if parsed != nil || !errors.Is(err, ErrProtocol) {
					t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", parsed, err)
				}
				return
			}
			if err != nil || parsed == nil {
				t.Fatalf("ParseNamedReply = %+v, %v; want valid reply", parsed, err)
			}
			var got object
			if test.wantBatch {
				result := parsed.Results.Get("a")
				if result == nil || result.State != "failed" {
					t.Fatalf("batch failed index status = %+v", result)
				}
				got = result.StateFault
			} else {
				decoded, err := Decode[receipt.IndexWork](parsed)
				if err != nil || decoded.Status == nil || decoded.Status.State.State != "failed" {
					t.Fatalf("root failed index status = %+v, %v", decoded, err)
				}
				got = decoded.Status.State.Fault
			}
			if got["code"] != "rename_index_failed" || got["repo"] != "main" || !reflect.DeepEqual(got["path"], []any{"users", "name"}) || !reflect.DeepEqual(got["op_trace"], []any{"a"}) || got["row_index"] != int64(2) {
				t.Errorf("decoded failed index fault = %#v", got)
			}
		})
	}
}
