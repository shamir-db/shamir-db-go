package named_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/value"
)

// asked writes what a request wants: "main: age write, name read".
func asked(request *named.Request) []string {
	uses := map[named.Use]string{named.Read: " read", named.Wish: " wish", named.Write: " write"}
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
		{"a full history", entryOf(`{"from": "t", "temporal": {"kind": "history"}}`), []string{"main: _ts wish, _version wish"}},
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
		{"a cursor", `{"op": "create_cursor", "query_version": 5, "db": "app", "query": {"from": ["second", "t"]}, "page_size": 5}`, []string{"second: "}},
		{"a cursor of main", `{"op": "create_cursor", "query_version": 5, "db": "app", "query": {"from": "t"}, "page_size": 5}`, []string{"main: "}},
		{"a point read", `{"op": "get_record", "db": "app", "repo": "second", "table": "t", "key": {"$bin": "AAAAAAAAAAAAAAAAAAAAAA"}}`, []string{"second: "}},
		// The condition belongs to the repository of its operation, or to `main`.
		{"a condition", batchOf(`{
			"a": {"insert_into": ["second", "t"], "values": [{"n": 1}], "when": {"op": "exists", "field": ["x"]}},
			"b": {"drop_user": "bob", "when": {"op": "exists", "field": ["y"]}}
		}`), []string{"second: n write, x write", "main: y write"}},
		// As an expression a map has no names of its own, with `$map` it is data.
		{"a map that runs", batchOf(`{
			"adults": {"from": "t"},
			"a": {"update": "t", "set": {"x": {"$query": "adults", "path": "[0].name"}}}
		}`), []string{"main: name write, x write"}},
		{"a map that looks like one that runs", batchOf(`{
			"adults": {"from": "t"},
			"a": {"update": "t", "set": {"x": {"$map": {"$query": "adults", "path": "[0].name"}}}}
		}`), []string{"main: $query write, path write, x write"}},
		// Their replies have field ids, so `main` has to be declared.
		{"a description of a table", entryOf(`{"describe_table": "t"}`), []string{"main: "}},
		{"a schema of a table", entryOf(`{"get_table_schema": "t"}`), []string{"main: "}},
		{"changes", entryOf(`{"changes_since": 7}`), []string{"main: "}},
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
			"a cursor without a dictionary", `{"op": "create_cursor", "query_version": 5, "db": "app", "query": {"from": ["second", "t"]}, "page_size": 5}`,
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

// A write that names what no dictionary takes is refused before anything is registered. A
// read registers nothing and may ask for any name.
func TestNamesNoDictionaryTakes(t *testing.T) {
	for name, taken := range map[string]bool{
		"": false, "*": false, "**": true, "a\x00b": false, " ": true, "$x": true,
		strings.Repeat("n", 256): true, strings.Repeat("n", 257): false,
		// Two bytes each: the limit is one of bytes.
		strings.Repeat("\u00e9", 128): true, strings.Repeat("\u00e9", 129): false,
	} {
		text, err := json.Marshal(name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = named.Parse([]byte(entryOf(`{"insert_into": "t", "values": [{` + string(text) + `: 1, "y": 1}]}`)))
		var refused *named.Error
		if taken != (err == nil) || err != nil && (!errors.As(err, &refused) || refused.Kind != named.KindShape || !strings.Contains(refused.Message, "cannot name a field")) {
			t.Errorf("%.20q: got %v", name, err)
		}
		request := parse(t, entryOf(`{"from": "t", "where": {"op": "exists", "field": [`+string(text)+`]}}`))
		if wanted := request.Wanted(); len(wanted) != 1 || len(wanted[0].Fields) != 1 || wanted[0].Fields[0].Name != name {
			t.Errorf("%.20q: a read wants %v", name, wanted)
		}
	}
}

// Every way of printing hides the values, among them passwords.
func TestRequestIsPrintedWithoutValues(t *testing.T) {
	request := parse(t, `{"op": "create_scram_user", "name": "alice", "password": "s3cret", "hmac": "cafe"}`)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		for _, shown := range []any{request, *request} {
			if text := fmt.Sprintf(verb, shown); text != `named.Request{op: "create_scram_user"}` {
				t.Errorf("%s of %T is %q", verb, shown, text)
			}
		}
	}
	if text := fmt.Sprint(parse(t, batchOf("{}"))); text != `named.Request{op: "execute", db: "app"}` {
		t.Errorf("got %q", text)
	}
}

// What a request has numbered is kept, so that a reply can be read by names.
func TestOperationsOfARequest(t *testing.T) {
	request := parse(t, batchOf(`{
		"new": {"create_repo": "new"},
		"places": {
			"from": ["second", "t"],
			"select": {"items": [{"type": "field", "path": ["address", "city"], "alias": "place"}, {"type": "count_all"}]},
			"group_by": {"fields": [["address", "city"], ["address", "zip"]]}
		},
		"@all": {"from": "t"},
		"both": {"batch": {"id": 1, "queries": {"in": {"insert_into": "t", "values": []}}}},
		"each": {"over": [1], "bind_row": "r", "for_each": {"id": 1, "queries": {"call": {"call": "f", "repo": "third"}}}},
		"live": {
			"subscribe": [
				{"table": ["third", "t"], "events": "all"},
				{"table": "t", "events": "all"},
				{"table": ["third", "u"], "events": "all"}
			],
			"deliver": {"batch": {"batch": {"id": 1, "queries": {"now": {"from": "t"}}}}}
		}
	}`))
	want := []named.Operation{
		{Alias: "new", Name: "create_repo", Repo: "main"},
		{Alias: "places", Name: "from", Repo: "second", Columns: []string{"place", "count", "zip"}},
		{Alias: "all", Name: "from", Repo: "main"},
		{Alias: "both", Name: "batch", Repo: "main", Operations: []named.Operation{{Alias: "in", Name: "insert_into", Repo: "main"}}},
		{Alias: "each", Name: "for_each", Repo: "main", Operations: []named.Operation{{Alias: "call", Name: "call", Repo: "third"}}},
		{
			Alias: "live", Name: "subscribe", Sources: []string{"third", "main", "third"},
			Operations: []named.Operation{{Alias: "now", Name: "from", Repo: "main"}},
		},
	}
	if got := request.Operations(); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	// The slots are those of the table that was written: `new` has no dictionary.
	encoded, err := request.Encode(named.Names{"main": {IDs: dictionaries()["main"].IDs}, "second": dictionaries()["second"]})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"second", "main"}; !slices.Equal(encoded.Repos, want) {
		t.Errorf("the scope table is %q, want %q", encoded.Repos, want)
	}
	cursor := parse(t, `{"op": "create_cursor", "query_version": 5, "db": "app", "page_size": 5, "query": {
		"from": "t", "select": {"items": [{"type": "field", "path": ["name"]}]}
	}}`)
	if got := cursor.Operations(); !reflect.DeepEqual(got, []named.Operation{{Name: "from", Repo: "main", Columns: []string{"name"}}}) {
		t.Errorf("a cursor: %+v", got)
	}
	if got := parse(t, `{"op": "ping"}`).Operations(); len(got) != 0 {
		t.Errorf("a ping: %+v", got)
	}
}

// Requests, tables and dictionaries are read by many goroutines at once.
func TestConcurrentUse(t *testing.T) {
	text := []byte(batchOf(`{
		"a": {"insert_into": "users", "values": [{"name": "Ada", "age": {"$fn": "NOW"}}]},
		"b": {"from": ["second", "users"], "where": {"op": "eq", "field": ["address", "city"], "value": {"$query": "a", "path": "[0].name"}}}
	}`))
	names := dictionaries()
	shared, err := named.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	want, err := shared.Encode(names)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 20 {
				own, err := named.Parse(text)
				if err != nil {
					t.Error(err)
					return
				}
				for _, request := range []*named.Request{shared, own} {
					encoded, err := request.Encode(names)
					if err != nil || !slices.Equal(encoded.Body, want.Body) || !reflect.DeepEqual(request.Wanted(), shared.Wanted()) {
						t.Errorf("got %x, %v, want %x", encoded.Body, err, want.Body)
						return
					}
				}
				if _, err := wire.DecodeRequest(want.Body); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	workers.Wait()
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

// One id for both would be one grouping key twice, and the server refuses that. The ids go by the
// order of the names, not by that of the request, so every client writes the same bytes. Each
// repository has its own.
func TestUnknownNamesOfAReadHaveDifferentIDs(t *testing.T) {
	text := batchOf(`{
		"a": {"from": "t", "group_by": {"fields": [["y"], ["known"], ["x"]]}},
		"b": {"from": ["second", "t"], "where": {"op": "exists", "field": ["z"]}},
		"c": {"from": "t", "where": {"op": "exists", "field": ["b"]}}
	}`)
	queries, _ := queriesOf(t, encode(t, text, named.Names{"main": {IDs: map[string]uint64{"known": 7}}, "second": {}}))
	got := render(queries)
	for _, part := range []string{
		"[[18446744073709551613], [7], [18446744073709551614]]", // y, known, x
		"{17: {0: [18446744073709551615]}}",                     // z and b
	} {
		if !strings.Contains(got, part) {
			t.Errorf("%s is not in %s", part, got)
		}
	}
	if count := strings.Count(got, "18446744073709551615"); count != 2 {
		t.Errorf("the first unknown name of a repository stands %d times in %s", count, got)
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

func object(pairs ...any) value.Object {
	members := value.Object{}
	for i := 0; i < len(pairs); i += 2 {
		members = append(members, value.Member{Name: pairs[i].(string), Value: pairs[i+1]})
	}
	return members
}

// Two operations of a Go tree may share their first members. A path into one of them
// must not see the columns of the other.
func TestOperationsThatShareTheirMembers(t *testing.T) {
	columns := object("from", "users", "select", object("items", []any{
		object("type", "field", "path", []any{"city"}, "alias", "name"),
	}))
	const values = `[{"$query": "columns", "path": "[0].name"}, {"$query": "records", "path": "[0].name"}]`
	read := func(name string) any { return object("$query", name, "path", "[0].name") }
	request, err := named.New(object("op", "execute", "query_version", int64(5), "db", "app", "batch", object(
		"id", int64(1), "return_all", true, "queries", object(
			"columns", columns,
			"records", columns[:1],
			"reader", object("from", "users", "where", object(
				"op", "in", "field", []any{"age"}, "values", []any{read("columns"), read("records")},
			)),
		),
	)))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := request.Encode(dictionaries())
	want := encode(t, batchOf(`{
		"columns": {"from": "users", "select": {"items": [{"type": "field", "path": ["city"], "alias": "name"}]}},
		"records": {"from": "users"},
		"reader": {"from": "users", "where": {"op": "in", "field": ["age"], "values": `+values+`}}
	}`), dictionaries())
	if err != nil || !slices.Equal(encoded.Body, want) {
		t.Errorf("got %x, %v, want %x", encoded.Body, err, want)
	}
}

// A Go map is data whatever its names say, and a Go value has a type of its own.
func TestGoValues(t *testing.T) {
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
		encoded, err := request.Encode(dictionaries())
		body, want := encoded.Body, encode(t, entryOf(`{"insert_into": ["second", "users"], "values": [{"body": `+test.text+`}]}`), dictionaries())
		if err != nil || !slices.Equal(body, want) {
			t.Errorf("%s: got %x, %v, want %x", test.name, body, err, want)
		}
	}
	for name, stored := range map[string]any{
		"set": tree.SetValue{int64(1)}, "integer beyond 64 bits": bigInt("18446744073709551616"), "decimal with an exponent": value.Decimal("1e5"), "float32": float32(1), "int": 1,
	} {
		var refused *named.Error
		if _, err := named.New(insert(stored)); !errors.As(err, &refused) || refused.Path != "$.batch.queries.a.values[0].body" {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// What the reply to an administrative operation leaves to the request is kept, too.
func TestSubjectsOfOperations(t *testing.T) {
	request := parse(t, batchOf(`{
		"rules": {"get_table_schema": "t", "repo": "second"},
		"list": {"list": "indexes", "table": "t"},
		"names": {"interner_touch": "second", "names": ["a", "b"], "incarnation": {"$bin": "AQIDBAUGBwgJCgsMDQ4PEA"}},
		"whole": {"batch": {"id": 1, "transactional": true, "queries": {}}}
	}`))
	want := []named.Operation{
		{Alias: "rules", Name: "get_table_schema", Repo: "second", Subject: "t"},
		{Alias: "list", Name: "list", Repo: "main", Detail: "indexes", Subject: "t"},
		{Alias: "names", Name: "interner_touch", Repo: "main", Subject: "second", Registers: []string{"a", "b"}},
		{Alias: "whole", Name: "batch", Repo: "main", Transactional: true},
	}
	if got := request.Operations(); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	record := parse(t, `{"op": "get_record", "db": "app", "repo": "second", "table": "t", "key": {"$bin": "AQIDBAUGBwgJCgsMDQ4PEA"}}`)
	if got := record.Operations(); !reflect.DeepEqual(got, []named.Operation{{Name: "from", Repo: "second"}}) {
		t.Errorf("a point read: %+v", got)
	}
}

func TestEntriesOfARequest(t *testing.T) {
	request := parse(t, batchOf(`{
		"a": {"from": "t"},
		"b": {"batch": {"id": 1, "queries": {"c": {"drop_table": "t"}}}},
		"d": {"over": [1], "bind_row": "r", "for_each": {"id": 1, "queries": {"e": {"delete_from": "t", "where": {"op": "exists", "field": ["x"]}}}}}
	}`))
	var names []string
	for name, operation := range request.Entries() {
		names = append(names, name)
		if operation == nil {
			t.Errorf("%s has no members", name)
		}
	}
	if want := []string{"from", "batch", "drop_table", "for_each", "delete_from"}; !slices.Equal(names, want) {
		t.Errorf("got %q, want %q", names, want)
	}
	for name := range request.Entries() {
		if name == "batch" {
			break
		}
		if name != "from" {
			t.Errorf("%s comes after the end", name)
		}
	}
	for name := range parse(t, `{"op": "ping"}`).Entries() {
		t.Errorf("a ping has the operation %s", name)
	}
	if got := request.Get("batch", "queries", "a", "from"); got != "t" {
		t.Errorf("got %v", got)
	}
	if got := request.Get("batch", "nothing", "a"); got != nil {
		t.Errorf("got %v for what is not there", got)
	}
}

// Only the word in the place of a tag becomes one, in a copy of the request.
func TestConfirm(t *testing.T) {
	request := parse(t, batchOf(`{
		"a": {"drop_table": "t", "hmac": "confirm"},
		"b": {"batch": {"id": 1, "queries": {
			"c": {"over": [1], "bind_row": "r", "for_each": {"id": 1, "queries": {"d": {"drop_repo": "r", "hmac": "confirm"}}}}
		}}},
		"e": {"drop_user": "u", "hmac": "00ff"},
		"f": {"insert_into": "t", "values": [{"hmac": "confirm"}]}
	}`))
	before := encode(t, batchOf(`{"a": {"insert_into": "t", "values": [{"hmac": "confirm"}]}}`), oneName("hmac"))
	var asked []string
	tag := func(db string, operation value.Object) (string, error) {
		asked = append(asked, db+" "+operation[0].Name)
		return fmt.Sprintf("tag %d", len(asked)), nil
	}
	signed, err := request.Confirm(tag)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"app drop_table", "app drop_repo"}; !slices.Equal(asked, want) {
		t.Errorf("tags were asked for %q, want %q", asked, want)
	}
	for _, test := range []struct {
		request *named.Request
		want    []any
	}{
		{signed, []any{"tag 1", "tag 2", "00ff"}},
		{request, []any{named.Confirmed, named.Confirmed, "00ff"}},
	} {
		got := []any{
			test.request.Get("batch", "queries", "a", "hmac"),
			test.request.Get("batch", "queries", "b", "batch", "queries", "c", "for_each", "queries", "d", "hmac"),
			test.request.Get("batch", "queries", "e", "hmac"),
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("got %v, want %v", got, test.want)
		}
	}
	if encoded, err := signed.Encode(oneName("hmac")); err != nil || !bytes.Contains(encoded.Body, []byte("tag 2")) {
		t.Errorf("the tag is not in %x, %v", encoded.Body, err)
	}

	// A request that is no batch has no database, and one without the word stays itself.
	asked = nil
	kick, err := parse(t, `{"op": "kick_sessions", "user": "ann", "session": null, "hmac": "confirm"}`).Confirm(tag)
	if err != nil || kick.Get("hmac") != "tag 1" || !slices.Equal(asked, []string{" op"}) {
		t.Errorf("got %v, %v, %q", kick.Get("hmac"), err, asked)
	}
	plain := parse(t, batchOf(`{"a": {"insert_into": "t", "values": [{"hmac": "confirm"}]}}`))
	same, err := plain.Confirm(func(string, value.Object) (string, error) { return "", errors.New("nobody asks") })
	if err != nil || same != plain {
		t.Errorf("got %v, %v", same, err)
	}
	if encoded, err := same.Encode(oneName("hmac")); err != nil || !bytes.Equal(encoded.Body, before) {
		t.Errorf("a record has changed: %x, %v", encoded.Body, err)
	}
	refused := errors.New("no session")
	if _, err := request.Confirm(func(string, value.Object) (string, error) { return "", refused }); !errors.Is(err, refused) {
		t.Errorf("got %v", err)
	}
}

func oneName(name string) named.Names {
	return named.Names{"main": {Incarnation: filled(7), IDs: map[string]uint64{name: 1}}}
}
