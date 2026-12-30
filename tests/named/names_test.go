package named_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/value"
)

// asked writes what a request wants: "main: age write, name read".
func asked(request *named.Request) []string {
	uses := map[named.Use]string{named.Read: " read", named.Write: " write"}
	lines := []string{}
	for _, repo := range request.Wanted() {
		var names []string
		for _, field := range repo.Fields {
			names = append(names, field.Name+uses[field.Use])
		}
		slices.Sort(names)
		lines = append(lines, repo.Repo+": "+strings.Join(names, ", "))
	}
	return lines
}

func parse(t *testing.T, text string) *named.Request {
	t.Helper()
	request, err := named.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestWantedNames(t *testing.T) {
	for _, test := range []struct {
		name, text string
		want       []string
	}{
		{"a request that only reads", batchOf(`{
			"a": {
				"from": ["second", "t"],
				"where": {"op": "eq", "field": ["x", "y"], "value": {"$ref": "z"}},
				"order_by": {"items": [{"field": "w"}]}
			},
			"b": {"from": "t"}
		}`), []string{"second: w read, x read, y read, z read", "main: "}},
		// One operation that writes makes every name one to register.
		{"a request that writes", batchOf(`{
			"a": {"from": "t", "where": {"op": "exists", "field": ["x"]}},
			"b": {
				"batch": {
					"id": 1,
					"queries": {
						"c": {
							"insert_into": ["second", "t"],
							"values": [{"n": {"m": 1}, "f": {"$fn": {"name": "F", "args": [{"$ref": "r"}]}}}]
						}
					}
				}
			}
		}`), []string{"main: x write", "second: f write, m write, n write, r write"}},
		{"names of a subscription have to exist", batchOf(`{
			"a": {"from": "t", "where": {"op": "exists", "field": ["x"]}},
			"b": {"subscribe": [{"table": "t", "filter": {"op": "exists", "field": ["y"]}, "events": "all"}]}
		}`), []string{"main: x read, y write"}},
		{"a name that is read and has to exist", batchOf(`{
			"a": {"from": "t", "where": {"op": "exists", "field": ["x"]}},
			"b": {"subscribe": [{"table": "t", "filter": {"op": "exists", "field": ["x"]}, "events": "all"}]}
		}`), []string{"main: x write"}},
		// The rows of a full history have these members only when the names have ids.
		{"a full history", entryOf(`{"from": "t", "temporal": {"kind": "history"}}`), []string{"main: _ts read, _version read"}},
		{"a history of columns", entryOf(`{
			"from": "t", "temporal": {"kind": "history"}, "select": {"items": [{"type": "field", "path": ["x"]}]}
		}`), []string{"main: x read"}},
		{"a repository that the request creates", batchOf(`{
			"a": {"create_repo": "new"},
			"b": {"create_table": "t", "repo": "new"}
		}`), []string{"new: "}},
		{"a delivery of a subscription", entryOf(`{
			"subscribe": [{"table": ["second", "t"], "events": "all"}],
			"deliver": {"batch": {"batch": {"id": 1, "queries": {"b": {"from": "t", "where": {"op": "exists", "field": ["x"]}}}}}}
		}`), []string{"second: ", "main: x write"}},
		{"a cursor", `{"op": "create_cursor", "db": "app", "query": {"from": ["second", "t"]}, "page_size": 5}`, []string{"second: "}},
		{"a cursor of main", `{"op": "create_cursor", "db": "app", "query": {"from": "t"}, "page_size": 5}`, []string{"main: "}},
		{"a point read", `{"op": "get_record", "db": "app", "repo": "second", "table": "t", "key": {"$bin": "AAAAAAAAAAAAAAAAAAAAAA"}}`, []string{"second: "}},
		{"a request without a version", `{
			"op": "execute", "db": "app", "batch": {"id": 1, "queries": {"a": {"from": "t", "return_result": false}}}
		}`, []string{"main: "}},
		{"another request", `{"op": "ping"}`, []string{}},
	} {
		if got := asked(parse(t, test.text)); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

func TestRequestTellsWhatItIs(t *testing.T) {
	request := parse(t, batchOf("{}"))
	if db, ok := request.DB(); request.Op() != "execute" || db != "app" || !ok {
		t.Errorf("got %q in %q", request.Op(), db)
	}
	if db, ok := parse(t, `{"op": "ping"}`).DB(); db != "" || ok {
		t.Errorf("a ping is sent to %q", db)
	}
}

func TestNamesWithoutIDs(t *testing.T) {
	only := func(repo string, fields map[string]uint64) named.Names {
		return named.Names{repo: {Incarnation: filled(3), IDs: fields}}
	}
	subscription := `{"subscribe": [{"table": "t", "filter": {"op": "exists", "field": ["y"]}, "events": "all"}]}`
	for _, test := range []struct {
		name, text  string
		names       named.Names
		path, words string
	}{
		{
			"a name in a write", entryOf(`{"insert_into": "t", "values": [{"known": 1}, {"new": {"deep": 1}}]}`),
			only("main", map[string]uint64{"known": 1, "new": 2}), "$.batch.queries.a.values[1].new.deep", `field "deep" of repository "main" is not registered`,
		},
		{"a name in a subscription", entryOf(subscription), only("main", nil), "$.batch.queries.a.subscribe[0].filter.field[0]", "subscription"},
		{
			"a repository without a dictionary", entryOf(`{"from": ["second", "t"], "where": {"op": "exists", "field": ["x"]}}`),
			only("main", nil), "$.batch.queries.a.where.field[0]", `repository "second" has no dictionary`,
		},
		{
			"the id 0", entryOf(`{"from": "t", "where": {"op": "exists", "field": "x"}}`),
			only("main", map[string]uint64{"x": 0}), "$.batch.queries.a.where.field", "the id 0",
		},
		{
			// A cursor cannot leave the declaration to the server.
			"a cursor without a dictionary", `{"op": "create_cursor", "db": "app", "query": {"from": ["second", "t"]}, "page_size": 5}`,
			only("main", nil), "$.scopes", `repository "second" has no dictionary to declare`,
		},
	} {
		_, err := parse(t, test.text).Encode(test.names)
		var refused *named.Error
		if !errors.As(err, &refused) || refused.Kind != named.KindName || refused.Path != test.path || !strings.Contains(refused.Message, test.words) {
			t.Errorf("%s: got %v, want %s with %q", test.name, err, test.path, test.words)
		}
	}
}

// queriesOf are the operations of a request, and its scope table.
func queriesOf(t *testing.T, body []byte) (queries, scopes any) {
	t.Helper()
	decoded, err := wire.DecodeRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	batch := member(member(decoded, 2), 2)
	return member(batch, 7), member(batch, 13)
}

func TestUnknownNameOfAReadMatchesNothing(t *testing.T) {
	text := entryOf(`{"from": "t", "where": {"op": "exists", "field": ["nowhere"]}}`)
	queries, _ := queriesOf(t, encode(t, text, named.Names{"main": {}}))
	want, err := parseNotation(`{0: {0: {0: {0: "t", 1: {0: [0], 1: false}, 2: {17: {0: [18446744073709551615]}}}}, 1: true}}`)
	if err != nil {
		t.Fatal(err)
	}
	if render(queries) != render(want) {
		t.Errorf("got %s, want %s", render(queries), render(want))
	}
}

// The table is that of the whole request, in the order the repositories are met; a
// nested body inherits it.
func TestScopeTable(t *testing.T) {
	names := dictionaries()
	nested := batchOf(`{
		"a": {"batch": {"id": 1, "queries": {"b": {"from": ["second", "users"]}}}},
		"c": {"from": "users"}
	}`)
	const main, second = `["main", h'07070707070707070707070707070707']`, `["second", h'09090909090909090909090909090909']`
	for _, test := range []struct{ name, text, want string }{
		{"two repositories", nested, "[" + second + ", " + main + "]"},
		{"one without a dictionary", batchOf(`{"a": {"create_repo": "new"}, "b": {"create_table": "t", "repo": "new"}, "c": {"from": "t"}}`), "[" + main + "]"},
		{"none", entryOf(`{"create_repo": "new"}`), "nil"},
	} {
		if _, scopes := queriesOf(t, encode(t, test.text, names)); render(scopes) != test.want {
			t.Errorf("%s: got %s, want %s", test.name, render(scopes), test.want)
		}
	}
}

// A Go map is data whatever its names say, and a Go value has a type of its own.
func TestGoValues(t *testing.T) {
	object := func(pairs ...any) value.Object {
		members := value.Object{}
		for i := 0; i < len(pairs); i += 2 {
			members = append(members, value.Member{Name: pairs[i].(string), Value: pairs[i+1]})
		}
		return members
	}
	insert := func(stored any) value.Object {
		return object("op", "execute", "query_version", int64(5), "db", "app", "batch", object(
			"id", uint64(1), "return_all", true, "queries", object(
				"a", object("insert_into", value.List{"second", "users"}, "values", []any{object("body", stored)}),
			),
		))
	}
	for _, test := range []struct {
		name   string
		stored any
		text   string
	}{
		{"map", map[string]any{"zip": int64(1), "age": nil}, `{"age": null, "zip": 1}`},
		{"map with the name of a function", map[string]any{"$fn": "NOW"}, `{"$map": {"$fn": "NOW"}}`},
		{"map with the name of a tag", map[string]any{"$i64": "5"}, `{"$map": {"$i64": "5"}}`},
		{"object with the name of a function", object("$fn", "NOW"), `{"$fn": "NOW"}`},
		{"float", 5.0, `{"$f64": "5"}`},
		{"integers", value.List{int64(-5), uint64(5), uint64(1 << 63), bigInt("7")}, `[-5, 5, {"$u64": "9223372036854775808"}, 7]`},
		{"decimal", value.Decimal("0.10"), `{"$dec": "0.10"}`},
		{"bytes", []byte{1, 2, 3}, `{"$bin": "AQID"}`},
		{"record id", value.RecordID{15: 1}, `"1111111111111112"`},
	} {
		request, err := named.New(insert(test.stored))
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		body, err := request.Encode(dictionaries())
		want := encode(t, entryOf(`{"insert_into": ["second", "users"], "values": [{"body": `+test.text+`}]}`), dictionaries())
		if err != nil || !slices.Equal(body, want) {
			t.Errorf("%s: got %x, %v, want %x", test.name, body, err, want)
		}
	}
	for name, stored := range map[string]any{
		"set": value.Set{int64(1)}, "integer beyond 64 bits": bigInt("18446744073709551616"), "decimal with an exponent": value.Decimal("1e5"), "float32": float32(1), "int": 1,
	} {
		var refused *named.Error
		if _, err := named.New(insert(stored)); !errors.As(err, &refused) || refused.Path != "$.batch.queries.a.values[0].body" {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
