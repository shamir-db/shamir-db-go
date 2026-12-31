// Package ddl_test holds the tests of the packages ddl, admin and migration: together they
// build every operation and request that package query does not.
package ddl_test

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/wire/vectors"
)

// request is a query.Request or an admin.Request.
type request interface{ Named() ([]byte, error) }

// testCase is a request of the builders and the named form that it has to give.
//
// A name that named_vectors.json of the server repository has too stands for the same
// request there, and TestRowsOfTheSharedVectors compares the bytes; where the row has a tag,
// the builder has the word `confirm`. The other names are marked `go:`.
type testCase struct {
	name    string
	request request
	// want is the whole request; spaces do not count, the order of the members does.
	want string
	// refused says why the server takes no such request. The case is kept because the
	// TypeScript client gives it too.
	refused string
}

func refusedByServer(why string, c testCase) testCase {
	c.refused = why
	return c
}

// notBuilt are the rows of named_vectors.json in the scope of these packages that their
// builders refuse or have no call for.
var notBuilt = map[string]string{
	"create_repo":                             "the server refuses a path and knows no engine `mem`, so the builder has neither",
	"create_index on a function":              "the server never reads arguments for the function of an index, so the builder has none",
	"create_index for words":                  "the server does nothing with the language, so the builder has none",
	"add_schema_rule with a computed default": "the server has no function `NOW`, so the builder refuses it",
	"create_replication_profile":              "the server only pulls, so the builder has no other direction",
	"start_export":                            "the server cannot export modules, so the builder does not ask for them",
	"get_ddl_op_status":                       "its id is none that an operation can have, so the builder has another type for it",
	"set_retention":                           "the age is beyond the 292 years of a time.Duration",
	"application_schema_plan":                 "its checksum is made up, and the builder computes it",
	"application_schema_apply":                "its checksum is made up, and the builder computes it",
	"ping":                                    "the client sends it itself",
	"open_rest_session":                       "the client sends it itself",
	"issue_rest_nonces":                       "the client sends it itself",
	"wait_for_visibility":                     "it belongs to the transactions of the client",
	"tx_begin":                                "it belongs to the transactions of the client",
	"tx_begin snapshot":                       "it belongs to the transactions of the client",
	"tx_begin serializable":                   "it belongs to the transactions of the client",
	"tx_begin pessimistic":                    "it belongs to the transactions of the client",
	"tx_execute":                              "it belongs to the transactions of the client",
	"tx_commit":                               "it belongs to the transactions of the client",
	"tx_commit strict":                        "it belongs to the transactions of the client",
	"tx_commit bounded":                       "it belongs to the transactions of the client",
	"tx_rollback":                             "it belongs to the transactions of the client",
	"change_password_challenge":               "the client makes it of its secrets",
	"change_password_verify keep_active":      "the client makes it of its secrets",
	"change_password_verify revoke_all":       "the client makes it of its secrets",
	"begin_auth_key_enrollment":               "production coverage is in keys_request_test.go",
	"add_auth_key":                            "production coverage is in keys_request_test.go",
}

// whole is a case of a request that is no batch.
func whole(name string, request request, want string) testCase {
	return testCase{name: name, request: request, want: want}
}

// operation is a case of one operation; want is the entry of the batch.
func operation(name string, op query.Operation, want string) testCase {
	return testCase{
		name:    name,
		request: alone(op),
		want:    `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": ` + want + `}}}`,
	}
}

func alone(op query.Operation) request {
	return query.ExecuteRequest("app", query.NewBatch().Add("a", op))
}

func allCases() []testCase {
	var all []testCase
	for _, cases := range [][]testCase{
		catalogueCases(), listCases(), indexCases(), schemaCases(), codeCases(), historyCases(), otherRepoCases(),
		accessCases(), replicationCases(), jobCases(), observeCases(), rootCases(), migrationCases(),
	} {
		all = append(all, cases...)
	}
	return all
}

// compact writes a JSON text as the writer of the module does.
func compact(t testing.TB, text string) string {
	t.Helper()
	root, err := tree.Parse([]byte(text))
	if err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	written, err := tree.Write(root)
	if err != nil {
		t.Fatal(err)
	}
	return string(written)
}

func namedText(t testing.TB, request request) string {
	t.Helper()
	text, err := request.Named()
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func lower(t testing.TB, request request) *named.Request {
	t.Helper()
	lowered, err := form.Lower(request)
	if err != nil {
		t.Fatal(err)
	}
	return lowered
}

// encode gives the bytes of a request, with dictionaries that have all of its names.
func encode(t testing.TB, request *named.Request) []byte {
	t.Helper()
	names := named.Names{}
	for i, wanted := range request.Wanted() {
		dictionary := named.Dictionary{Incarnation: [16]byte{byte(i + 1)}, IDs: map[string]uint64{}}
		for at, field := range wanted.Fields {
			dictionary.IDs[field.Name] = uint64(at + 1)
		}
		names[wanted.Repo] = dictionary
	}
	encoded, err := request.Encode(names)
	if err != nil {
		t.Fatal(err)
	}
	return encoded.Body
}

func TestCases(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range allCases() {
		if seen[c.name] {
			t.Errorf("two cases have the name %q", c.name)
		}
		if why, excused := notBuilt[c.name]; excused {
			t.Errorf("%q has a case, although %s", c.name, why)
		}
		seen[c.name] = true
		t.Run(c.name, func(t *testing.T) {
			if c.refused != "" {
				t.Logf("the server refuses this request: %s", c.refused)
			}
			text := namedText(t, c.request)
			if want := compact(t, c.want); text != want {
				t.Fatalf("\ngot  %s\nwant %s", text, want)
			}
			parsed, err := named.Parse([]byte(text))
			if err != nil {
				t.Fatal(err)
			}
			made := lower(t, c.request)
			if !reflect.DeepEqual(made.Wanted(), parsed.Wanted()) {
				t.Errorf("the request asks for %+v, its text for %+v", made.Wanted(), parsed.Wanted())
			}
			body := encode(t, made)
			if fromText := encode(t, parsed); !bytes.Equal(body, fromText) {
				t.Errorf("the request gives %x, its text %x", body, fromText)
			}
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

// The builders and the TypeScript client give the same bytes for the same request.
func TestRowsOfTheSharedVectors(t *testing.T) {
	rows, err := vectors.Read("../../testdata/contract/docs/guide-docs/client-server-protocol-spec/named_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	rows = slices.DeleteFunc(rows, func(row vectors.Request) bool { return row.OfQuery })
	cases := map[string]*named.Request{}
	for _, c := range allCases() {
		cases[c.name] = lower(t, c.request)
	}
	for _, wrong := range vectors.Compare(rows, cases, notBuilt, "add_schema_rule with the default null") {
		t.Error(wrong)
	}
	if len(rows) < 164 {
		t.Errorf("only %d rows were compared", len(rows))
	}
}

// Many goroutines extend one base and write it; `go test -race` watches them.
func TestSharedBase(t *testing.T) {
	rule := ddl.Rule(age, ddl.Int)
	// Three single steps leave room behind a slice, which a step that does not copy it
	// would write into.
	table := ddl.CreateTable("t").Schema(rule).Schema(rule).Schema(rule)
	repo := ddl.CreateRepo("r").Tables("a").Tables("b").Tables("c").Durability(ddl.WALMaxBytes(1))
	function := ddl.CreateFunction("f", ddl.Source("s")).SecretGrants("a").SecretGrants("b").SecretGrants("c")
	user := admin.CreateUser("u", "p").Roles("a").Roles("b").Roles("c")
	changed := migration.New("m", 1, "", table).DependsOn("a").DependsOn("b").DependsOn("c")
	bodyOf := func(number uint64, ops ...query.Operation) string {
		b := query.NewBatch().ID(number)
		for i, op := range ops {
			b = b.Add(fmt.Sprintf("a%d", i), op)
		}
		text, err := query.ExecuteRequest("app", b).Named()
		return fmt.Sprintf("%s %v", text, err)
	}
	base := func() string {
		return bodyOf(0, table, repo, function, user, ddl.AddSchemaRule("t", rule), migration.Plan(recordID, migration.NoneApplied(), changed))
	}
	extended := func(i uint64) string {
		label := fmt.Sprintf("n%d", i)
		return bodyOf(i,
			table.Schema(rule.Min(int64(i))).Repo(label), repo.Tables(label).Durability(ddl.ChangelogMaxBytes(i+1)), function.SecretGrants(label).Replace(),
			user.Roles(label).Confirm(), ddl.AddSchemaRule("t", rule.Max(int64(i)).Default(label)),
			migration.Plan(recordID, migration.NoneApplied(), changed.DependsOn(label, "x")),
		)
	}
	before := base()
	const goroutines = 32
	want := make([]string, goroutines)
	for i := range want {
		want[i] = extended(uint64(i))
	}
	var group sync.WaitGroup
	for i := range goroutines {
		group.Go(func() {
			for range 20 {
				if got := extended(uint64(i)); got != want[i] {
					t.Errorf("goroutine %d: got %s\nwant %s", i, got, want[i])
					return
				}
				if got := base(); got != before {
					t.Errorf("the base became %s", got)
					return
				}
			}
		})
	}
	group.Wait()
	for i, text := range want {
		if !strings.Contains(text, fmt.Sprintf(`"n%d"`, i)) || strings.Contains(text, fmt.Sprintf(`"n%d"`, i+1)) || !strings.HasSuffix(text, "<nil>") {
			t.Errorf("goroutine %d gave %s", i, text)
		}
	}
}

// What the caller gives is copied at once.
func TestTheCallerKeepsHisValues(t *testing.T) {
	names := []string{"a", "b"}
	module := []byte{1, 2}
	fields := []query.FieldPath{age, name}
	rules := []ddl.FieldRule{ddl.Rule(age, ddl.Int)}
	allowed := []any{"open"}
	requests := []request{
		alone(ddl.CreateRepo("r").Tables(names...)), alone(admin.CreateUser("u", "p").Roles(names...)),
		alone(ddl.CreateFunction("f", ddl.Module(module))), alone(ddl.CreateIndex("t", "i", ddl.Hash(fields...))), alone(ddl.CreateTable("t").Schema(rules...)),
		alone(ddl.AddSchemaRule("t", ddl.Rule(name, ddl.String).OneOf(allowed...))),
		alone(migration.Plan(recordID, migration.NoneApplied(), migration.New("m", 1, "").DependsOn("f", names...))),
	}
	before := make([]string, len(requests))
	for i, request := range requests {
		before[i] = namedText(t, request)
	}
	names[0], module[0], fields[0], rules[0], allowed[0] = "changed", 9, city, ddl.Rule(city, ddl.Any), "changed"
	for i, request := range requests {
		if got := namedText(t, request); got != before[i] {
			t.Errorf("a request became %s, not %s", got, before[i])
		}
	}
}
