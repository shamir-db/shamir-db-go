package shamir_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/receipt"
)

func requireNamedProtocolError(t *testing.T, request, reply string) {
	t.Helper()
	got, err := shamir.ParseNamedReply([]byte(reply), shamir.NamedJSON(request))
	if got != nil || !errors.Is(err, shamir.ErrProtocol) {
		t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", got, err)
	}
}

func requireNamedSuccess(t *testing.T, request, reply string) {
	t.Helper()
	got, err := shamir.ParseNamedReply([]byte(reply), shamir.NamedJSON(request))
	if got == nil || err != nil {
		t.Fatalf("ParseNamedReply = %+v, %v; want success", got, err)
	}
}

func sharedNamedRequest(t *testing.T, name string) string {
	t.Helper()
	for _, row := range readNamedReplyCorpus(t) {
		if row.Kind == "request" && row.Name == name {
			return string(row.Named)
		}
	}
	t.Fatalf("shared request vector %q is missing", name)
	return ""
}

func TestNamedReplyRootMembersAndReplyMatching(t *testing.T) {
	txBeginRequest := sharedNamedRequest(t, "tx_begin")
	createCursorRequest := sharedNamedRequest(t, "create_cursor")
	fetchNextRequest := sharedNamedRequest(t, "fetch_next")
	statusRequest := sharedNamedRequest(t, "status")
	pingRequest := sharedNamedRequest(t, "ping")
	readLogRequest := sharedNamedRequest(t, "read_log")
	readAuditRequest := sharedNamedRequest(t, "read_audit")
	cases := []struct {
		name, request, reply string
		valid                bool
	}{
		{"missing tx opened handle", txBeginRequest, `{"kind":"tx_opened","snapshot_version":7,"isolation":"snapshot"}`, false},
		{"bad tx opened handle type", txBeginRequest, `{"kind":"tx_opened","tx_handle":"7","snapshot_version":7,"isolation":"snapshot"}`, false},
		{"tx opened", txBeginRequest, `{"kind":"tx_opened","tx_handle":{"$u64":"18446744073709551615"},"snapshot_version":7,"isolation":"snapshot"}`, true},
		{"missing cursor page", createCursorRequest, `{"kind":"cursor_page","cursor_id":5,"has_more":false}`, false},
		{"invalid cursor page flag", createCursorRequest, `{"kind":"cursor_page","cursor_id":5,"page":{"records":[]},"has_more":"no"}`, false},
		{"cursor page", createCursorRequest, `{"kind":"cursor_page","cursor_id":5,"page":{"records":[]},"has_more":false}`, true},
		{"fetch cursor id mismatch", fetchNextRequest, `{"kind":"cursor_page","cursor_id":18,"page":{"records":[]},"has_more":false}`, false},
		{"fetch cursor id matches", fetchNextRequest, `{"kind":"cursor_page","cursor_id":17,"page":{"records":[]},"has_more":false}`, true},
		{"batch request id mismatch", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"id":2,"results":{"a":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`, false},
		{"batch request id matches", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`, true},
		{"batch missing required response members", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"results":{"a":{"records":[]}}}}`, false},
		{"execution plan alias is text", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[]}},"execution_plan":[[1]],"execution_time_us":0}}`, false},
		{"batch invalid result value matches schema request-directed result", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"value":{"unexpected":true}}},"execution_plan":[],"execution_time_us":0}}`, true},
		{"text batch id rejects numeric zero", `{"op":"execute","query_version":5,"db":"app","batch":{"id":"read-1","queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"id":0,"results":{"a":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`, false},
		{"text batch id matches exact text", `{"op":"execute","query_version":5,"db":"app","batch":{"id":"read-1","queries":{"a":{"from":"users"}}}}`, `{"kind":"batch","response":{"id":"read-1","results":{"a":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`, true},
		{"read log root uses schema vector shape", readLogRequest, `{"kind":"read_log","records":[{"offset":5000000000,"time_ns":{"$i64":"1700000000000000003"},"level":"info","target":"shamir_tx","message":"opened","truncated":false}],"lost":0,"restarted":false,"damaged_lines":1,"too_long_lines":2,"bytes_read":65537,"truncated":false}`, true},
		{"read audit permits packed details and damage metadata", readAuditRequest, `{"kind":"read_audit","records":[{"seq":7,"time_ns":{"$i64":"1700000000000000004"},"event":"alter_repo","transport":"tcp","user":"alice","ip_subnet":"192.0.2.0/24","session_id_prefix":{"$bin":"AQIDBAUGBwg"},"result":"ok","details":{"db":"app","repo":"main"}}],"damaged_lines":1,"too_long_lines":2,"damaged_files":["audit.log"],"unreadable_files":["audit.log.00000000000000000001"],"bytes_read":4096}`, true},
		{"status root uses status member", statusRequest, `{"kind":"status","status":{"server_version":"0.0.0-test","format_epoch":1,"stamp_outcome":"unchanged","uptime_ms":42,"role":"follower","node_id":"node-a","replication":[],"repositories":[]}}`, true},
		{"pong root has no payload", pingRequest, `{"kind":"pong"}`, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if test.valid {
				requireNamedSuccess(t, test.request, test.reply)
			} else {
				requireNamedProtocolError(t, test.request, test.reply)
			}
		})
	}
}

func TestNamedBatchReplyChecksCorrelationAndAliases(t *testing.T) {
	twoRepos := sharedNamedRequest(t, "read two repositories")
	textID := sharedNamedRequest(t, "batch with a name and an id of text")
	txBatch := sharedNamedRequest(t, "tx_execute")
	cases := []struct {
		name, request, kind, id, results, plan, provenance string
		valid                                              bool
	}{
		{"two repository text id echoed", twoRepos, "batch", `"two-repositories"`, `{"here":{"records":[]}}`, `[["here","there"]]`, "", true},
		{"text id rejects numeric zero", textID, "batch", "0", `{}`, `[]`, "", false},
		{"text id rejects different text", textID, "batch", `"read-2"`, `{}`, `[]`, "", false},
		{"numeric id rejects mismatch", sharedNamedRequest(t, "execute"), "batch", "0", `{}`, `[]`, "", false},
		{"execution plan validates every alias", twoRepos, "batch", `"two-repositories"`, `{}`, `[["here"],["there"]]`, "", true},
		{"execution plan rejects later unknown alias", twoRepos, "batch", `"two-repositories"`, `{}`, `[["here"],["there","missing"]]`, "", false},
		{"provenance validates both alias levels", twoRepos, "batch", `"two-repositories"`, `{}`, `[]`, `,"edge_provenance":{"here":{"there":"explicit"}}`, true},
		{"provenance rejects unknown outer alias", twoRepos, "batch", `"two-repositories"`, `{}`, `[]`, `,"edge_provenance":{"missing":{"there":"explicit"}}`, false},
		{"provenance rejects unknown dependency alias", twoRepos, "batch", `"two-repositories"`, `{}`, `[]`, `,"edge_provenance":{"here":{"missing":"explicit"}}`, false},
		{"filtered batch results are valid", twoRepos, "batch", `"two-repositories"`, `{}`, `[["here","there"]]`, "", true},
		{"filtered tx batch results are valid", txBatch, "tx_batch", "1", `{}`, `[["a"]]`, "", true},
		{"tx batch id mismatch", txBatch, "tx_batch", "2", `{}`, `[]`, "", false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			reply := `{"kind":"` + test.kind + `","response":{"id":` + test.id + `,"results":` + test.results + `,"execution_plan":` + test.plan + test.provenance + `,"execution_time_us":0}}`
			if test.valid {
				requireNamedSuccess(t, test.request, reply)
			} else {
				requireNamedProtocolError(t, test.request, reply)
			}
		})
	}
}

func TestNamedReplySharedRequiredMembers(t *testing.T) {
	vectors := readNamedReplyCorpus(t)
	requests := make(map[string]namedReplyVector)
	for _, row := range vectors {
		if row.Kind == "request" {
			requests[row.Name] = row
		}
	}
	replies := make(map[string]namedReplyVector)
	for _, row := range vectors {
		if row.Kind == "reply" {
			replies[row.Name] = row
		}
	}
	cases := []struct {
		name, reply, missing string
	}{
		{"tx opened handle", "dbresponse-tx-opened", "tx_handle"},
		{"cursor page", "cursor-page-root", "page"},
		{"operator status", "dbresponse-status-sample", "status"},
		{"read log records", "dbresponse-read-log-file", "records"},
		{"read audit records", "dbresponse-read-audit", "records"},
		{"batch response id", "dbresponse-batch-result-members", "response.id"},
		{"batch execution plan", "dbresponse-batch-result-members", "response.execution_plan"},
		{"batch execution time", "dbresponse-batch-result-members", "response.execution_time_us"},
		{"batch result records", "dbresponse-batch-result-members", "response.results.a.records"},
		{"replication numeric fault code", "dbresponse-repl-error", "fault_code"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			row, ok := replies[test.reply]
			if !ok {
				t.Fatalf("shared reply vector %q is missing", test.reply)
			}
			requestRow, ok := requests[row.Request]
			if !ok {
				t.Fatalf("shared request vector %q for reply %q is missing", row.Request, test.reply)
			}
			requestText := string(requestRow.Named)
			requireNamedSuccess(t, requestText, string(row.Named))
			var reply map[string]any
			if err := json.Unmarshal(row.Named, &reply); err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(test.missing, ".")
			container := reply
			for _, part := range parts[:len(parts)-1] {
				next, ok := container[part].(map[string]any)
				if !ok {
					t.Fatalf("shared reply has no object at %q", part)
				}
				container = next
			}
			delete(container, parts[len(parts)-1])
			broken, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			request := shamir.NamedJSON(requestText)
			got, err := shamir.ParseNamedReply(broken, request)
			if got != nil || !errors.Is(err, shamir.ErrProtocol) {
				t.Fatalf("reply without %q = %+v, %v; want protocol error", test.missing, got, err)
			}
		})
	}
}

func TestNamedReplyReplicationVariantMustMatchRequest(t *testing.T) {
	hello := `{"op":"repl","variant":"hello","proto_ver":1,"node_id":"node-a"}`
	pull := `{"op":"repl","variant":"pull","db":"app","repo":"main","from_version":1,"limit":5}`
	requireNamedSuccess(t, hello, `{"kind":"repl","variant":"hello","leader_epoch":1,"repos":[]}`)
	requireNamedSuccess(t, pull, `{"kind":"repl","variant":"pull","leader_epoch":1,"events":{"$bin":""},"current_version":0}`)
	requireNamedSuccess(t, hello, `{"kind":"repl","variant":"error","leader_epoch":1,"fault_code":10}`)
	requireNamedProtocolError(t, hello, `{"kind":"repl","variant":"pull","leader_epoch":1,"events":{"$bin":""},"current_version":0}`)
	requireNamedProtocolError(t, pull, `{"kind":"repl","variant":"hello","leader_epoch":1,"repos":[]}`)
	requireNamedProtocolError(t, hello, `{"kind":"repl","variant":"error","leader_epoch":1,"fault_code":"internal"}`)
}

func TestNamedReplyBatchResultMembersAndEmptyResultSemantics(t *testing.T) {
	request := `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`
	requireNamedSuccess(t, request, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`)
	requireNamedProtocolError(t, request, `{"kind":"batch","response":{"id":1,"results":{"a":{}},"execution_plan":[],"execution_time_us":0}}`)
	requireNamedProtocolError(t, request, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":"not-an-array"}},"execution_plan":[],"execution_time_us":0}}`)
	requireNamedProtocolError(t, request, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"corrupt_records":[{"table":"users","id":"not-a-record-id"}]}},"execution_plan":[],"execution_time_us":0}}`)
	requireNamedProtocolError(t, request, `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"receipt":{"tx_id":4,"status":"aborted"}}},"execution_plan":[],"execution_time_us":0}}`)
}

func TestNamedReplyExpressionAndNestedMapPreservation(t *testing.T) {
	request := `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"get_table_schema":"users"}}}}`
	reply := `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[{"schema":[{"path":["x"],"type":"any","default":{"$fn":"NOW"}},{"path":["y"],"type":"any","default":{"$ref":["age"]}},{"path":["z"],"type":"any","default":{"$expr":{"op":"add","args":[1,2]}}},{"path":["w"],"type":"any","default":{"$cond":{"if":{"op":"eq","field":["age"],"value":1},"then":true,"else":false}}}]}]}},"execution_plan":[],"execution_time_us":0}}`
	requireNamedSuccess(t, request, reply)
}

func requireNamedProtocolPlace(t *testing.T, request, reply, wantPlace string) {
	t.Helper()
	got, err := shamir.ParseNamedReply([]byte(reply), shamir.NamedJSON(request))
	var failure *shamir.Error
	if got != nil || !errors.As(err, &failure) || !errors.Is(err, shamir.ErrProtocol) {
		t.Fatalf("ParseNamedReply = %+v, %v; want protocol error at %s", got, err, wantPlace)
	}
	if failure.Place != wantPlace {
		t.Fatalf("protocol error place = %q, want %q", failure.Place, wantPlace)
	}
}

func TestNamedReplyBatchAndTxBatchResponseValidation(t *testing.T) {
	requests := []struct{ kind, request string }{
		{"batch", sharedNamedRequest(t, "execute")},
		{"tx_batch", sharedNamedRequest(t, "tx_execute")},
	}
	for _, test := range requests {
		t.Run(test.kind, func(t *testing.T) {
			requireNamedProtocolPlace(t, test.request, `{"kind":"`+test.kind+`"}`, "$.response")
			requireNamedProtocolPlace(t, test.request, `{"kind":"`+test.kind+`","response":{"id":2,"results":{},"execution_plan":[],"execution_time_us":0}}`, "$.response.id")
			reply, err := shamir.ParseNamedReply([]byte(`{"kind":"`+test.kind+`","response":{"id":1,"results":{},"execution_plan":[],"execution_time_us":0}}`), shamir.NamedJSON(test.request))
			if err != nil || reply == nil || reply.Results == nil || reply.Results.Get("a") != nil {
				t.Fatalf("ParseNamedReply = %+v, %v; want valid empty results", reply, err)
			}
		})
	}
}

func TestNamedReplyValidatesTransactionReceiptIntegers(t *testing.T) {
	request := sharedNamedRequest(t, "tx_commit")
	for _, test := range []struct {
		name, txID, snapshotVersion, commitVersion, abortCode string
		valid                                                 bool
	}{
		{"ordinary integers", `41`, `40`, `42`, `16`, true},
		{"u64 tags", `{"$u64":"18446744073709551615"}`, `{"$u64":"18446744073709551615"}`, `{"$u64":"18446744073709551615"}`, `{"$u64":"18446744073709551615"}`, true},
		{"big transaction id", `{"$big":"41"}`, `40`, `42`, `16`, false},
		{"big snapshot version", `41`, `{"$big":"40"}`, `42`, `16`, false},
		{"big commit version", `41`, `40`, `{"$big":"42"}`, `16`, false},
		{"big abort code", `41`, `40`, `42`, `{"$big":"16"}`, false},
		{"zero ordinary values", `0`, `0`, `0`, `0`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := `{"kind":"tx_committed","transaction":{"tx_id":` + test.txID + `,"status":"committed","snapshot_version":` + test.snapshotVersion + `,"commit_version":` + test.commitVersion + `,"abort_code":` + test.abortCode + `}}`
			if test.valid {
				requireNamedSuccess(t, request, reply)
			} else {
				requireNamedProtocolError(t, request, reply)
			}
		})
	}
	read := sharedNamedRequest(t, "execute")
	userField := `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[{"counter":{"$big":"41"}}]}},"execution_plan":[],"execution_time_us":0}}`
	requireNamedSuccess(t, read, userField)
}

func TestNamedReplyPendingVisibilityInvariant(t *testing.T) {
	commit := sharedNamedRequest(t, "tx_commit")
	for _, test := range []struct {
		name, visibility string
		valid            bool
	}{
		{"consecutive pending", `{"state":"pending","visible_through":7,"blocking_version":8,"reason":"timeout"}`, true},
		{"nonconsecutive pending", `{"state":"pending","visible_through":7,"blocking_version":9,"reason":"timeout"}`, false},
		{"zero blocking pending", `{"state":"pending","visible_through":0,"blocking_version":0,"reason":"timeout"}`, false},
		{"overflow pending", `{"state":"pending","visible_through":{"$u64":"18446744073709551615"},"blocking_version":0,"reason":"timeout"}`, false},
		{"big pending visible through", `{"state":"pending","visible_through":{"$big":"7"},"blocking_version":8,"reason":"timeout"}`, false},
		{"visible is unaffected", `{"state":"visible"}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"committed","visibility":` + test.visibility + `}}`
			if test.valid {
				requireNamedSuccess(t, commit, reply)
			} else {
				requireNamedProtocolError(t, commit, reply)
			}
		})
	}

	read := sharedNamedRequest(t, "loop in another repository")
	pending := `{"kind":"batch","response":{"id":1,"results":{"loop":{"records":[],"value":[{"add":{"records":[],"receipt":{"tx_id":41,"status":"committed","visibility":{"state":"pending","visible_through":7,"blocking_version":8,"reason":"timeout"}}}}]}},"execution_plan":[],"execution_time_us":0}}`
	requireNamedSuccess(t, read, pending)
	badRoot := `{"kind":"as_of_visibility_timeout","code":"internal","requested":9,"visible_through":7,"blocking_version":9}`
	requireNamedProtocolError(t, sharedNamedRequest(t, "read as of a version"), badRoot)
	badRootOverflow := `{"kind":"as_of_visibility_timeout","code":"internal","requested":9,"visible_through":{"$u64":"18446744073709551615"},"blocking_version":0}`
	requireNamedProtocolError(t, sharedNamedRequest(t, "read as of a version"), badRootOverflow)
	goodRoot := `{"kind":"as_of_visibility_timeout","code":"internal","requested":9,"visible_through":7,"blocking_version":8}`
	if reply, err := shamir.ParseNamedReply([]byte(goodRoot), shamir.NamedJSON(sharedNamedRequest(t, "read as of a version"))); reply != nil || err == nil || errors.Is(err, shamir.ErrProtocol) {
		t.Fatalf("valid visibility timeout = %+v, %v; want non-protocol refusal", reply, err)
	}
}

func TestNamedReplyValidatesReceiptMembersAtEveryResultPath(t *testing.T) {
	type receiptContext struct {
		name, request, prefix, suffix, receiptPath string
	}
	contexts := []receiptContext{
		{"batch", sharedNamedRequest(t, "execute"), `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"receipt":`, `}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["a"].receipt`},
		{"tx_batch", sharedNamedRequest(t, "tx_execute"), `{"kind":"tx_batch","response":{"id":1,"results":{"a":{"records":[],"receipt":`, `}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["a"].receipt`},
		{"nested batch", sharedNamedRequest(t, "batch in a batch"), `{"kind":"batch","response":{"id":1,"results":{"nested":{"records":[],"value":{"add":{"records":[],"receipt":`, `}}}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["nested"].value["add"].receipt`},
		{"for_each", sharedNamedRequest(t, "loop in another repository"), `{"kind":"batch","response":{"id":1,"results":{"loop":{"records":[],"value":[{"add":{"records":[],"receipt":`, `}}]}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["loop"].value[0]["add"].receipt`},
		{"cursor", sharedNamedRequest(t, "create_cursor"), `{"kind":"cursor_page","cursor_id":5,"page":{"records":[],"receipt":`, `},"has_more":false}`, `$.page.receipt`},
	}
	validReceipt := `{"tx_id":41,"status":"committed","materialized":true,"abort_code":16}`
	badMaterialized := `{"tx_id":41,"status":"committed","materialized":"broken","abort_code":16}`
	badPendingVisibility := `{"tx_id":41,"status":"committed","materialized":true,"visibility":{"state":"pending","visible_through":7,"blocking_version":9,"reason":"timeout"}}`
	badAbortCode := `{"tx_id":41,"status":"committed","materialized":true,"abort_code":"invalid"}`
	badNumbers := []struct{ member, receipt string }{
		{"tx_id", `{"tx_id":{"$big":"41"},"status":"committed"}`},
		{"snapshot_version", `{"tx_id":41,"status":"committed","snapshot_version":{"$big":"40"}}`},
		{"commit_version", `{"tx_id":41,"status":"committed","commit_version":{"$big":"42"}}`},
		{"abort_code", `{"tx_id":41,"status":"committed","abort_code":{"$big":"16"}}`},
	}
	for _, context := range contexts {
		t.Run(context.name, func(t *testing.T) {
			build := func(receipt string) string { return context.prefix + receipt + context.suffix }
			requireNamedSuccess(t, context.request, build(validReceipt))
			for _, bad := range badNumbers {
				requireNamedProtocolPlace(t, context.request, build(bad.receipt), context.receiptPath+"."+bad.member)
			}
			requireNamedProtocolPlace(t, context.request, build(badMaterialized), context.receiptPath+".materialized")
			requireNamedProtocolPlace(t, context.request, build(badPendingVisibility), context.receiptPath+".visibility.blocking_version")
			requireNamedProtocolPlace(t, context.request, build(badAbortCode), context.receiptPath+".abort_code")
		})
	}
}

func TestNamedReplyCursorRejectsInvalidCorruptRecordID(t *testing.T) {
	request := sharedNamedRequest(t, "create_cursor")
	valid := `{"kind":"cursor_page","cursor_id":5,"page":{"records":[],"corrupt_records":[{"table":"users","id":"8C2kCzsB2fJy9MiZos1mS"}]},"has_more":false}`
	invalid := `{"kind":"cursor_page","cursor_id":5,"page":{"records":[],"corrupt_records":[{"table":"users","id":"not-a-record-id"}]},"has_more":false}`
	requireNamedSuccess(t, request, valid)
	requireNamedProtocolPlace(t, request, invalid, "$.page.corrupt_records[0].id")
}

func TestNamedReplyCursorRequiresCommittedNonNullReceipt(t *testing.T) {
	request := sharedNamedRequest(t, "create_cursor")
	valid := `{"kind":"cursor_page","cursor_id":5,"page":{"records":[],"receipt":{"tx_id":41,"status":"committed"}},"has_more":false}`
	requireNamedSuccess(t, request, valid)

	for _, status := range []string{"aborted", "indeterminate"} {
		reply := `{"kind":"cursor_page","cursor_id":5,"page":{"records":[],"receipt":{"tx_id":41,"status":"` + status + `"}},"has_more":false}`
		requireNamedProtocolPlace(t, request, reply, "$.page.receipt.status")
	}
	requireNamedProtocolPlace(t, request, `{"kind":"cursor_page","cursor_id":5,"page":{"records":[],"receipt":null},"has_more":false}`, "$.page.receipt")
}

func TestNamedReplyCanonicalVisibilityAndCommittedWarnings(t *testing.T) {
	commit := sharedNamedRequest(t, "tx_commit")
	read := sharedNamedRequest(t, "execute")
	contexts := []struct {
		name  string
		build func(string, bool, string, string) string
	}{
		{
			name: "transaction root",
			build: func(visibility string, includeVisibility bool, reason, warning string) string {
				members := `"tx_id":41,"status":"committed"`
				if includeVisibility {
					members += `,"visibility":` + visibility
				}
				if reason != "" {
					members += `,"reason":` + reason
				}
				if warning != "" {
					members += `,"error":` + warning + `,"fault":{"code":"wal_durability"}`
				}
				return `{"kind":"tx_committed","transaction":{` + members + `}}`
			},
		},
		{
			name: "receipt",
			build: func(visibility string, includeVisibility bool, reason, warning string) string {
				members := `"tx_id":41,"status":"committed"`
				if includeVisibility {
					members += `,"visibility":` + visibility
				}
				if reason != "" {
					members += `,"reason":` + reason
				}
				if warning != "" {
					members += `,"error":` + warning + `,"fault":{"code":"wal_durability"}`
				}
				return `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"receipt":{` + members + `}}},"execution_plan":[],"execution_time_us":0}}`
			},
		},
	}
	cases := []struct {
		name, visibility, reason, warning string
		includeVisibility, valid          bool
	}{
		{name: "visibility omitted", valid: true},
		{name: "visible", visibility: `{"state":"visible"}`, includeVisibility: true, valid: true},
		{name: "pending timeout", visibility: `{"state":"pending","visible_through":7,"blocking_version":8,"reason":"timeout"}`, includeVisibility: true, valid: true},
		{name: "pending reopen required", visibility: `{"state":"pending","visible_through":7,"blocking_version":8,"reason":"reopen_required"}`, includeVisibility: true, valid: true},
		{name: "null visibility", visibility: `null`, includeVisibility: true},
		{name: "malformed visibility", visibility: `"visible"`, includeVisibility: true},
		{name: "noncanonical visible state", visibility: `{"state":"VISIBLE"}`, includeVisibility: true},
		{name: "noncanonical pending state", visibility: `{"state":"PENDING"}`, includeVisibility: true},
		{name: "malformed pending state", visibility: `{"state":"pend_ing","visible_through":7,"blocking_version":8,"reason":"timeout"}`, includeVisibility: true},
		{name: "invalid pending reason", visibility: `{"state":"pending","visible_through":7,"blocking_version":8,"reason":"invalid"}`, includeVisibility: true},
		{name: "pending reason is not text", visibility: `{"state":"pending","visible_through":7,"blocking_version":8,"reason":1}`, includeVisibility: true},
		{name: "pending invariant checked after variant", visibility: `{"state":"pending","reason":"timeout"}`, includeVisibility: true},
		{name: "committed abort reason", reason: `"aborted"`},
		{name: "committed warning error", visibility: `{"state":"visible"}`, includeVisibility: true, warning: `"wal_durability"`, valid: true},
	}
	for _, context := range contexts {
		t.Run(context.name, func(t *testing.T) {
			request := commit
			if context.name == "receipt" {
				request = read
			}
			for _, test := range cases {
				t.Run(test.name, func(t *testing.T) {
					reply := context.build(test.visibility, test.includeVisibility, test.reason, test.warning)
					if test.valid {
						requireNamedSuccess(t, request, reply)
					} else {
						requireNamedProtocolError(t, request, reply)
					}
				})
			}
		})
	}
}

func TestNamedReplyDdlOpStateVariantsAreCanonical(t *testing.T) {
	const opID = "8C2kCzsB2fJy9MiZos1mS"
	rootRequest := shamir.NamedJSON(`{"op":"get_ddl_op_status","db":"app","repo":"main","table":"users","op_id":"` + opID + `"}`)
	batchRequest := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"create_index":"by_name","table":"users","fields":[["name"]]}}}}`)
	contexts := []struct {
		name        string
		request     shamir.Request
		requestJSON string
		path        string
		buildReply  func(string) string
	}{
		{
			name:        "root ddl_op_status",
			request:     rootRequest,
			requestJSON: `{"op":"get_ddl_op_status","db":"app","repo":"main","table":"users","op_id":"` + opID + `"}`,
			path:        "$.status.state",
			buildReply: func(state string) string {
				return `{"kind":"ddl_op_status","status":{"op_id":"` + opID + `","kind":{"rename_index2":{"old_name":"old","new_name":"new"}},"state":` + state + `}}`
			},
		},
		{
			name:        "batch result",
			request:     batchRequest,
			requestJSON: `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"create_index":"by_name","table":"users","fields":[["name"]]}}}}`,
			path:        `$.response.results["a"].ddl_status`,
			buildReply: func(state string) string {
				return `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"op_id":"` + opID + `","ddl_status":` + state + `}},"execution_plan":[],"execution_time_us":0}}`
			},
		},
	}
	for _, context := range contexts {
		t.Run(context.name, func(t *testing.T) {
			for _, test := range []struct {
				name  string
				state string
			}{
				{"uppercase succeeded", `{"SUCCEEDED":{"completed_at":1700000000123}}`},
				{"malformed failed", `{"f_ailed":{"fault":{"code":"internal"}}}`},
				{"noncanonical unit", `{"IN_PROGRESS":null}`},
			} {
				t.Run(test.name, func(t *testing.T) {
					requireNamedProtocolPlace(t, context.requestJSON, context.buildReply(test.state), context.path)
				})
			}

			succeeded, err := shamir.ParseNamedReply([]byte(context.buildReply(`{"succeeded":{"completed_at":1700000000123}}`)), context.request)
			if err != nil || succeeded == nil {
				t.Fatalf("canonical succeeded = %+v, %v; want success", succeeded, err)
			}
			wantTime := time.UnixMilli(1_700_000_000_123).UTC()
			if context.name == "batch result" {
				result := succeeded.Results.Get("a")
				if result == nil || result.State != "succeeded" || result.CompletedAt == nil || !result.CompletedAt.Equal(wantTime) {
					t.Fatalf("canonical batch succeeded = %+v; want completion %v", result, wantTime)
				}
			} else {
				decoded, err := shamir.Decode[receipt.IndexWork](succeeded)
				if err != nil || decoded.Status == nil || decoded.Status.State.State != "succeeded" || decoded.Status.State.CompletedAt == nil || !decoded.Status.State.CompletedAt.Equal(wantTime) {
					t.Fatalf("canonical root succeeded = %+v, %v; want completion %v", decoded.Status, err, wantTime)
				}
			}

			failed, err := shamir.ParseNamedReply([]byte(context.buildReply(`{"failed":{"fault":{"code":"internal"}}}`)), context.request)
			if err != nil || failed == nil {
				t.Fatalf("canonical failed = %+v, %v; want success", failed, err)
			}
			if context.name == "batch result" {
				result := failed.Results.Get("a")
				if result == nil || result.State != "failed" || result.StateFault["code"] != "internal" {
					t.Fatalf("canonical batch failed = %+v; want internal fault", result)
				}
			} else {
				decoded, err := shamir.Decode[receipt.IndexWork](failed)
				if err != nil || decoded.Status == nil || decoded.Status.State.State != "failed" || decoded.Status.State.Fault["code"] != "internal" {
					t.Fatalf("canonical root failed = %+v, %v; want internal fault", decoded.Status, err)
				}
			}
		})
	}
}

func TestNamedReplyValidatesRecordIDOperationIDs(t *testing.T) {
	const validID = "8C2kCzsB2fJy9MiZos1mS"
	ddlRequest := `{"op":"get_ddl_op_status","db":"app","repo":"main","table":"users","op_id":"` + validID + `"}`
	ddlReply := func(opID string) string {
		return `{"kind":"ddl_op_status","status":{"op_id":` + opID + `,"kind":{"rename_index2":{"old_name":"old","new_name":"new"}},"state":{"succeeded":{"completed_at":7}}}}`
	}
	for _, test := range []struct {
		name, opID string
		valid      bool
	}{
		{"numeric DDL status op_id", `41`, false},
		{"invalid DDL status string op_id", `"not-a-record-id"`, false},
		{"valid DDL status op_id", `"` + validID + `"`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := ddlReply(test.opID)
			if test.valid {
				requireNamedSuccess(t, ddlRequest, reply)
			} else {
				requireNamedProtocolPlace(t, ddlRequest, reply, "$.status.op_id")
			}
		})
	}

	read := sharedNamedRequest(t, "execute")
	resultReply := func(opID string) string {
		return `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"op_id":` + opID + `}},"execution_plan":[],"execution_time_us":0}}`
	}
	for _, test := range []struct {
		name, opID string
		valid      bool
	}{
		{"numeric query result op_id", `41`, false},
		{"invalid query result string op_id", `"not-a-record-id"`, false},
		{"valid query result op_id", `"` + validID + `"`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := resultReply(test.opID)
			if test.valid {
				requireNamedSuccess(t, read, reply)
			} else {
				requireNamedProtocolPlace(t, read, reply, `$.response.results["a"].op_id`)
			}
		})
	}
}
