package ddl_test

import (
	"bytes"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/ddl/usage"
)

const (
	ofQuery    = "package query builds it"
	ofSession  = "the client makes it of the secrets or the state of its session"
	noDatabase = "db: the database has no name"
	ofAuthKeys = "the client makes it of its session; production coverage is in keys_request_test.go"
)

// elsewhere are the operations and the requests that are not built here, and why. Every
// other one needs a case.
var elsewhere = map[string]string{
	"BatchOp::from":        ofQuery,
	"BatchOp::insert_into": ofQuery,
	"BatchOp::update":      ofQuery,
	"BatchOp::set":         ofQuery,
	"BatchOp::delete_from": ofQuery,
	"BatchOp::call":        ofQuery,
	"BatchOp::batch":       ofQuery,
	"BatchOp::for_each":    ofQuery,
	"BatchOp::subscribe":   ofQuery,
	"BatchOp::unsubscribe": ofQuery,

	"DbRequest::execute":       ofQuery,
	"DbRequest::get_record":    ofQuery,
	"DbRequest::create_cursor": ofQuery,
	"DbRequest::fetch_next":    ofQuery,
	"DbRequest::cancel_cursor": ofQuery,

	"DbRequest::change_password_challenge": ofSession,
	"DbRequest::change_password_verify":    ofSession,
	"DbRequest::open_rest_session":         ofSession,
	"DbRequest::issue_rest_nonces":         ofSession,

	// These BatchRequest members have exact cases in tests/query/batches_test.go.
	"BatchRequest.transactional":    ofQuery,
	"BatchRequest.isolation":        ofQuery,
	"BatchRequest.durability":       ofQuery,
	"BatchRequest.index_visibility": ofQuery,
	"BatchRequest.visibility_wait":  ofQuery,
	"BatchRequest.return_all":       ofQuery,
	"BatchRequest.return_only":      ofQuery,
	"BatchRequest.limits":           ofQuery,
	"QueryEntry.return_result":      ofQuery,
	"QueryEntry.after":              ofQuery,
	"QueryEntry.when":               ofQuery,
	"QueryEntry.abort_on_skip":      ofQuery,

	"DbRequest::begin_auth_key_enrollment":            ofAuthKeys,
	"DbRequest::begin_auth_key_enrollment.for_user":   ofAuthKeys,
	"DbRequest::begin_auth_key_enrollment.algorithm":  ofAuthKeys,
	"DbRequest::begin_auth_key_enrollment.public_key": ofAuthKeys,
	"DbRequest::begin_auth_key_enrollment.label":      ofAuthKeys,
	"DbRequest::add_auth_key":                         ofAuthKeys,
	"DbRequest::add_auth_key.for_user":                ofAuthKeys,
	"DbRequest::add_auth_key.challenge_id":            ofAuthKeys,
	"DbRequest::add_auth_key.public_key":              ofAuthKeys,
	"DbRequest::add_auth_key.signature":               ofAuthKeys,
	"AuthKeyAlgorithm::ed25519":                       ofAuthKeys,

	// A default is a value of package query.
	"FilterValue": ofQuery,
}

// without are the parts that no request here has, and why.
var without = map[string]string{
	"CreateRepoOp.path":                 "the server refuses every path: it chooses the directory itself",
	"CreateIndexOp.functional_args":     "the server never reads it",
	"DescribeRepoOp.repo":               "the server never reads it: the repository is in describe_repo",
	"FieldRuleDto.keyset_safe":          "the server overwrites it with what it finds itself",
	"FkAction::no_action":               "it is the default, which the bytes leave out",
	"CreateIndexOp.fts_language":        "the server does nothing with it",
	"ReplStream.direction":              "it is always the default: the server only pulls",
	"ReplDirection::push":               "the server does nothing with it",
	"ReplDirection::both":               "the server does nothing with it",
	"StartExportOp.include_artifacts":   "the server cannot do it",
	"SchemaMigrationOp::drop_table":     neverApplied,
	"SchemaMigrationOp::drop_index":     neverApplied,
	"SchemaMigrationOp::drop_function":  neverApplied,
	"SchemaMigrationOp::drop_validator": neverApplied,
	"SchemaMigrationOp::bind_validator": neverApplied,
}

const neverApplied = "the server applies no migration with it"

// Every operation, request, variant and member of the tables that package query does not
// build stands in a case, or is excused by its name.
func TestEveryPartHasACase(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	wanted := usage.Labels{}
	skipped := map[string]bool{}
	skip := func(label string) bool {
		_, isElsewhere := elsewhere[label]
		if reason, exists := elsewhere[label]; exists && reason == ofAuthKeys {
			isElsewhere = false
		}
		skipped[label] = skipped[label] || isElsewhere
		return isElsewhere
	}
	for _, name := range []string{"DbRequest", "BatchOp"} {
		root, err := tables.Ref(name)
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(wanted, usage.Of(root, skip))
	}
	for label, reason := range elsewhere {
		if reason != ofAuthKeys {
			continue
		}
		if !wanted[label] {
			t.Errorf("the tables have no %s, which is built elsewhere", label)
			continue
		}
		skipped[label] = true
		delete(wanted, label)
	}
	for label := range elsewhere {
		if !skipped[label] {
			t.Errorf("the tables have no %s, which is built elsewhere", label)
		}
	}
	used := usage.Labels{}
	root, err := tables.Ref("DbRequest")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range allCases() {
		decoded, err := msgpack.Decode(encode(t, lower(t, c.request)))
		if err != nil {
			t.Fatal(err)
		}
		if err := used.Add(root, decoded); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	for _, label := range slices.Sorted(maps.Keys(wanted)) {
		if reason, excused := without[label]; excused == used[label] {
			if excused {
				t.Errorf("%s has a case and needs no excuse: %s", label, reason)
			} else {
				t.Errorf("no case has %s", label)
			}
		}
	}
	for label := range without {
		if !wanted[label] {
			t.Errorf("the tables have no %s, which is excused", label)
		}
	}
}

func transactionCases() []testCase {
	return []testCase{
		whole("tx_begin", query.BeginRequest("app", "main"), `{"op": "tx_begin", "query_version": 5, "db": "app", "repo": "main"}`),
		whole("tx_begin snapshot", query.BeginRequest("app", "main", query.Snapshot), `{"op": "tx_begin", "query_version": 5, "db": "app", "repo": "main", "isolation": "snapshot"}`),
		whole("tx_begin serializable", query.BeginRequest("app", "main", query.Serializable), `{"op": "tx_begin", "query_version": 5, "db": "app", "repo": "main", "isolation": "serializable"}`),
		whole("tx_begin pessimistic", query.BeginRequest("app", "main", query.Pessimistic), `{"op": "tx_begin", "query_version": 5, "db": "app", "repo": "main", "isolation": "pessimistic"}`),
		whole("tx_execute", query.ExecuteInRequest("app", ^uint64(0), query.NewBatch().Add("a", query.Insert("users", map[string]any{"age": int64(37)}))), `{"op": "tx_execute", "query_version": 5, "db": "app", "tx_handle": {"$u64": "18446744073709551615"}, "batch": {"id": 1, "queries": {"a": {"insert_into": "users", "values": [{"age": 37}]}}}}`),
		whole("tx_commit", query.CommitRequest("app", 41), `{"op": "tx_commit", "query_version": 5, "db": "app", "tx_handle": 41}`),
		whole("tx_commit strict", query.CommitRequest("app", 41, query.StrictVisibility()), `{"op": "tx_commit", "query_version": 5, "db": "app", "tx_handle": 41, "visibility_wait": {"mode": "strict"}}`),
		whole("tx_commit bounded", query.CommitRequest("app", 41, query.BoundedVisibility(250*time.Millisecond)), `{"op": "tx_commit", "query_version": 5, "db": "app", "tx_handle": 41, "visibility_wait": {"mode": "bounded", "timeout_ms": 250}}`),
		whole("go: tx_commit bounded zero", query.CommitRequest("app", 41, query.BoundedVisibility(0)), `{"op": "tx_commit", "query_version": 5, "db": "app", "tx_handle": 41, "visibility_wait": {"mode": "bounded", "timeout_ms": 0}}`),
		whole("tx_rollback", query.RollbackRequest("app", 41), `{"op": "tx_rollback", "db": "app", "tx_handle": 41}`),
		whole("wait_for_visibility", query.WaitVisibleRequest("app", "main", 1<<53+1, query.BoundedVisibility(250*time.Millisecond)), `{"op": "wait_for_visibility", "query_version": 5, "db": "app", "repo": "main", "version": {"$i64": "9007199254740993"}, "visibility_wait": {"mode": "bounded", "timeout_ms": 250}}`),
		whole("go: wait_for_visibility strict", query.WaitVisibleRequest("app", "main", 9, query.StrictVisibility()), `{"op": "wait_for_visibility", "query_version": 5, "db": "app", "repo": "main", "version": 9, "visibility_wait": {"mode": "strict"}}`),
		whole("ping", query.PingRequest(), `{"op": "ping"}`),
	}
}

// Every batch member covered by query's batch cases is registered individually, not by
// excluding the request or its transaction operation; other members remain checked.
func TestBatchAndEntryMembersCoveredByQueryBatchCases(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	root, err := tables.Ref("BatchRequest")
	if err != nil {
		t.Fatal(err)
	}
	labels := usage.Of(root, func(label string) bool { return elsewhere[label] == ofQuery })
	for _, name := range []string{
		"transactional", "isolation", "durability", "index_visibility", "visibility_wait", "return_all", "return_only", "limits",
	} {
		label := "BatchRequest." + name
		if root.Type.Members.Named(name) == nil {
			t.Errorf("the wire has no %s", label)
		}
		if elsewhere[label] != ofQuery {
			t.Errorf("%s is not registered as covered by query batch cases", label)
		}
		if labels[label] {
			t.Errorf("%s was not skipped as covered by query batch cases", label)
		}
	}
	for _, name := range []string{"return_result", "after", "when", "abort_on_skip"} {
		label := "QueryEntry." + name
		if tables.Type("QueryEntry").Members.Named(name) == nil {
			t.Errorf("the wire has no %s", label)
		}
		if elsewhere[label] != ofQuery {
			t.Errorf("%s is not registered as covered by query batch cases", label)
		}
		if labels[label] {
			t.Errorf("%s was not skipped as covered by query batch cases", label)
		}
	}
	if !labels["QueryEntry.op"] {
		t.Error("QueryEntry.op was skipped instead of checked against the batch operation cases")
	}
	for _, name := range []string{"id", "queries"} {
		if !labels["BatchRequest."+name] {
			t.Errorf("unregistered BatchRequest.%s was skipped", name)
		}
	}
	var txExecute *testCase
	for _, c := range transactionCases() {
		if c.name == "tx_execute" {
			txExecute = &c
			break
		}
	}
	if txExecute == nil {
		t.Fatal("no tx_execute request case")
	}
	decoded, err := msgpack.Decode(encode(t, lower(t, txExecute.request)))
	if err != nil {
		t.Fatal(err)
	}
	used := usage.Labels{}
	dbRequest, err := tables.Ref("DbRequest")
	if err != nil {
		t.Fatal(err)
	}
	if err := used.Add(dbRequest, decoded); err != nil {
		t.Fatal(err)
	}
	if !used["BatchRequest.scopes"] {
		t.Error("the encoded tx_execute case has no BatchRequest.scopes member")
	}
	for _, broad := range []string{"BatchRequest", "DbRequest::tx_execute"} {
		if _, excluded := elsewhere[broad]; excluded {
			t.Errorf("%s broadly excludes transaction batch coverage", broad)
		}
	}
}

// Every public request form has an exact named representation.
func TestPublicTransactionRequests(t *testing.T) {
	for _, c := range transactionCases() {
		t.Run(c.name, func(t *testing.T) {
			text := namedText(t, c.request)
			if want := compact(t, c.want); text != want {
				t.Fatalf("got %s, want %s", text, want)
			}
			parsed, err := named.Parse([]byte(text))
			if err != nil {
				t.Fatal(err)
			}
			made := lower(t, c.request)
			if !reflect.DeepEqual(made.Wanted(), parsed.Wanted()) {
				t.Errorf("the request asks for %+v, its text for %+v", made.Wanted(), parsed.Wanted())
			}
			if fromText := encode(t, parsed); !bytes.Equal(encode(t, made), fromText) {
				t.Errorf("the request gives %x, its text %x", encode(t, made), fromText)
			}
			body := encode(t, made)
			decoded, err := msgpack.Decode(body)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.Check("DbRequest", decoded); err != nil {
				t.Errorf("no request of the wire: %v", err)
			}
		})
	}
}

// Bad names, variants and timing options never become requests that could be sent.
func TestPublicTransactionRequestRefusals(t *testing.T) {
	for _, row := range []struct {
		name string
		call request
		want string
	}{
		{"begin without a database", query.BeginRequest("", "main"), noDatabase},
		{"begin without a repository", query.BeginRequest("app", ""), "repo: a repository has no name"},
		{"begin with invalid isolation", query.BeginRequest("app", "main", query.Isolation("read_uncommitted")), `isolation: "read_uncommitted" is not one of snapshot, serializable, pessimistic`},
		{"begin with two isolation levels", query.BeginRequest("app", "main", query.Snapshot, query.Serializable), "at most one isolation level is given"},
		{"execute without a database", query.ExecuteInRequest("", 1, query.NewBatch()), noDatabase},
		{"execute with invalid batch", query.ExecuteInRequest("app", 1, query.NewBatch().Add("", query.From("users"))), `operation "": an operation has no name`},
		{"commit without a database", query.CommitRequest("", 1), noDatabase},
		{"commit with two visibility waits", query.CommitRequest("app", 1, query.StrictVisibility(), query.StrictVisibility()), "at most one visibility wait is given"},
		{"commit with an empty wait", query.CommitRequest("app", 1, query.VisibilityWait{}), "VisibilityWait: the wait is empty: use StrictVisibility or BoundedVisibility"},
		{"commit with invalid duration", query.CommitRequest("app", 1, query.BoundedVisibility(-time.Millisecond)), "VisibilityWait: BoundedVisibility: -1ms is not a number of whole milliseconds"},
		{"rollback without a database", query.RollbackRequest("", 1), noDatabase},
		{"visibility without a database", query.WaitVisibleRequest("", "main", 1, query.StrictVisibility()), noDatabase},
		{"visibility without repository", query.WaitVisibleRequest("app", "", 1, query.StrictVisibility()), "repo: a repository has no name"},
		{"visibility without wait", query.WaitVisibleRequest("app", "main", 1), "one visibility wait is required"},
		{"visibility with multiple waits", query.WaitVisibleRequest("app", "main", 1, query.StrictVisibility(), query.StrictVisibility()), "exactly one visibility wait is required"},
		{"visibility with empty wait", query.WaitVisibleRequest("app", "main", 1, query.VisibilityWait{}), "VisibilityWait: the wait is empty: use StrictVisibility or BoundedVisibility"},
		{"visibility with invalid duration", query.WaitVisibleRequest("app", "main", 1, query.BoundedVisibility(time.Microsecond)), "VisibilityWait: BoundedVisibility: 1µs is not a number of whole milliseconds"},
	} {
		t.Run(row.name, func(t *testing.T) { checkRefusal(t, row.call, row.want) })
	}
}

// An operation that nobody has built yet is found by its name.
func TestAMissingPartIsFound(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	root, err := tables.Ref("CreateTableOp")
	if err != nil {
		t.Fatal(err)
	}
	all := usage.Of(root, func(label string) bool { return label == "FilterValue" })
	for _, label := range []string{"CreateTableOp.create_table", "Retention.max_count", "FieldRuleDto.one_of", "FkAction::cascade"} {
		if !all[label] {
			t.Errorf("%s is not listed", label)
		}
	}
	used := usage.Labels{}
	const name, repo, retention, maxCount = 0, 1, 3, 1
	node := msgpack.Map{
		{Key: uint64(name), Value: "t"}, {Key: uint64(repo), Value: "main"},
		{Key: uint64(retention), Value: msgpack.Map{{Key: uint64(maxCount), Value: uint64(0)}}},
	}
	if err := used.Add(root, node); err != nil {
		t.Fatal(err)
	}
	if want := (usage.Labels{"CreateTableOp.create_table": true, "CreateTableOp.retention": true, "Retention.max_count": true}); !maps.Equal(used, want) {
		t.Errorf("got %v, want %v", used, want)
	}
	if err := used.Add(root, msgpack.Map{{Key: uint64(99), Value: 1}}); err == nil {
		t.Error("a member that the table does not have was counted")
	}
}
