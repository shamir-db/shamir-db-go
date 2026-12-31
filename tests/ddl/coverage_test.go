package ddl_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/tests/ddl/usage"
)

const (
	ofQuery        = "package query builds it"
	ofTransactions = "it belongs to the transactions of the client"
	ofSession      = "the client makes it of the secrets or the state of its session"
	ofAuthKeys     = "the client makes it of its session; production coverage is in keys_request_test.go"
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

	"DbRequest::tx_begin":            ofTransactions,
	"DbRequest::tx_execute":          ofTransactions,
	"DbRequest::tx_commit":           ofTransactions,
	"DbRequest::tx_rollback":         ofTransactions,
	"DbRequest::wait_for_visibility": ofTransactions,

	"DbRequest::change_password_challenge": ofSession,
	"DbRequest::change_password_verify":    ofSession,
	"DbRequest::ping":                      ofSession,
	"DbRequest::open_rest_session":         ofSession,
	"DbRequest::issue_rest_nonces":         ofSession,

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
