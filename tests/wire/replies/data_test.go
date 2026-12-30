package replies_test

import (
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
)

const recordID = "8C2kCzsB2fJy9MiZos1mS"

// batchText is the whole text of a reply whose operation `a` has given this.
func batchText(result string) string {
	return `{"kind": "batch", "response": {"id": 1, "results": {"a": ` + result + `}, "execution_plan": [["a"]], "execution_time_us": 5}}`
}

// projected is a record of output columns.
func projected(id string, columns ...any) msgpack.Map {
	if id == "" {
		return m(23, m(0, m(columns...)))
	}
	return m(23, m(0, m(columns...), 1, id))
}

func TestRowsAsText(t *testing.T) {
	const columns = `{
		"from": "users",
		"select": {"items": [
			{"type": "count_all"},
			{"type": "field", "path": ["name"], "alias": "_id"},
			{"type": "field", "path": ["tags"], "alias": "$bin"}
		]}
	}`
	for _, test := range []struct {
		name, operation string
		records         []any
		want            string
	}{
		{"whole records", people, []any{
			stored(recordID, field(2), "ann", field(3), nil, field(4), m([]byte{0x2c, 1}, "Bonn"), field(9), list("a", true)),
			stored("", field(2), "bo"),
			stored(""),
		}, `[{"_id": "` + recordID + `", "name": "ann", "age": null, "body": {"city": "Bonn"}, "tags": ["a", true]}, {"name": "bo"}, {}]`},
		{"every kind of value", people, []any{
			stored("", field(1), uint64(math.MaxUint64), field(2), []byte{1, 2}, field(3), -5, field(4), 2.5, field(9), float32(0.5)),
			stored("", field(1), int64(math.MinInt64), field(3), 5.0, field(4), math.Inf(-1)),
		}, `[
			{"id": {"$u64": "18446744073709551615"}, "name": {"$bin": "AQI"}, "age": -5, "body": 2.5, "tags": 0.5},
			{"id": {"$i64": "-9223372036854775808"}, "age": {"$f64": "5"}, "body": {"$f64": "-Infinity"}}
		]`},
		// The same number is another field in another repository.
		{"another repository", `{"from": ["second", "users"]}`, []any{stored("", field(1), 5, field(2), nil)}, `[{"age": 5, "address": null}]`},
		// Data that would read as an expression or a tag is marked as data.
		{"maps that look like something else", people, []any{
			stored("", field(4), m(field(6), "5")),
			stored("", field(4), m(field(5), "a", field(2), nil)),
			stored("", field(4), m(field(6), "5", field(2), nil)),
			stored("", field(8), 1),
			stored(recordID, field(8), 1),
			stored("", field(4), m(field(5), m(field(6), "5"), field(6), nil)),
		}, `[
			{"body": {"$map": {"$i64": "5"}}},
			{"body": {"$map": {"$fn": "a", "name": null}}},
			{"body": {"$i64": "5", "name": null}},
			{"$map": {"$ref": 1}},
			{"_id": "` + recordID + `", "$ref": 1},
			{"body": {"$map": {"$fn": {"$map": {"$i64": "5"}}, "$i64": null}}}
		]`},
		// A field of the name of the record id is given, not the id.
		{"a field that is called like the record id", people, []any{stored(recordID, field(2), "ann", field(7), 7)}, `[{"name": "ann", "_id": 7}]`},
		{"output columns", columns, []any{
			projected(recordID, 0, 3),
			projected(recordID, 0, 3, 1, "ann"),
			projected("", 2, m(field(2), 1)),
		}, `[{"_id": "` + recordID + `", "count": 3}, {"count": 3, "_id": "ann"}, {"$map": {"$bin": {"name": 1}}}]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			same(t, told(t, one(test.operation), recordsOf(test.records...)), batchText(`{"records": `+test.want+`}`))
		})
	}
}

// For a Go program a row has its id beside its fields, and needs no marks.
func TestRowsAsValues(t *testing.T) {
	reply := values(t, one(people), recordsOf(
		stored(recordID, field(2), "ann", field(7), 7, field(4), m(field(6), []byte{1}), field(1), uint64(math.MaxUint64)),
		stored(""),
	))
	response, _ := reply.Members["response"].(map[string]any)
	results, _ := response["results"].(map[string]any)
	result, _ := results["a"].(map[string]any)
	want := []naming.Record{
		{ID: recordID, Fields: map[string]any{
			"name": "ann", "_id": int64(7), "body": map[string]any{"$i64": []byte{1}}, "id": uint64(math.MaxUint64),
		}},
		{Fields: map[string]any{}},
	}
	if reply.Kind != "batch" || !reflect.DeepEqual(result["records"], want) {
		t.Errorf("got %q, %+v", reply.Kind, result["records"])
	}
}

func TestResultsThatAreNoRows(t *testing.T) {
	const loop = `{"over": [1, 2], "bind_row": "row", "for_each": {"id": 1, "queries": {
		"add": {"insert_into": "users", "values": [{"age": {"$param": "row"}}]}
	}}}`
	const body = `{"batch": {"id": 2, "queries": {
		"people": {"from": "users"},
		"deeper": {"batch": {"id": 3, "queries": {"far": {"from": ["second", "users"]}}}}
	}}}`
	calls := batchOf(`{"a": {"call": "report", "params": [], "repo": "second"}, "b": {"from": "users"}}`)
	reflectedField := func(repo, id int) msgpack.Ext {
		return msgpack.Ext{Type: 2, Data: encode(t, list(repo, id))}
	}
	for _, test := range []struct {
		name, request string
		reply         any
		want          string
	}{
		{"a batch in a batch", one(body), batchWith(1, list(), 4, m(
			0, m(1, list(stored("", field(2), nil))),
			1, m(1, list(), 4, m(0, m(1, list(stored("", field(1), 5))))),
		)), `{"records": [], "value": {
			"people": {"records": [{"name": null}]},
			"deeper": {"records": [], "value": {"far": {"records": [{"age": 5}]}}}
		}}`},
		{"a loop", one(loop), batchWith(1, list(), 4, list(m(0, m(1, list(stored("", field(3), 1)))), m())), `{
			"records": [], "value": [{"add": {"records": [{"age": 1}]}}, {}]
		}`},
		// What a function has returned belongs to the repository it was called in; a field
		// as a value names its own.
		{"the value of a function", calls, batchWith(1, list(), 4, list(m(field(3), list(nil)), reflectedField(0, 2), reflectedField(1, 2))), `{
			"records": [], "value": [{"city": [null]}, "address", "name"]
		}`},
		{"a function that has returned nothing", calls, batchWith(1, list(), 4, nil), `{"records": []}`},
		{"a subscription", one(`{"subscribe": [{"table": "users", "events": "all"}]}`), batchWith(1, list(), 4, m(9, m(0, true, 1, 1, 2, 77))), `{
			"records": [], "value": {"subscriptionGrant": true, "sourcesCount": 1, "sub": 77}
		}`},
		// The wire marks a refusal as a grant too.
		{"a refused subscription", one(`{"subscribe": [{"table": "users", "events": "all"}]}`), batchWith(1, list(), 4, m(9, m(0, true, 1, 1, 3, m(0, 3)))), `{
			"records": [], "value": {"subscriptionGrant": false, "sourcesCount": 1, "error": {"code": "access_denied"}}
		}`},
		{"the end of a subscription", one(`{"unsubscribe": 77}`), batchWith(1, list(), 4, m(10, m(0, true, 1, 77))), `{
			"records": [], "value": {"unsubscribeGrant": true, "subId": 77}
		}`},
		{"a skipped operation", one(insert), batchWith(1, list(), 6, true), `{"records": [], "skipped": true}`},
	} {
		t.Run(test.name, func(t *testing.T) { same(t, told(t, test.request, test.reply), batchText(test.want)) })
	}
	reply := values(t, one(`{"subscribe": [{"table": "users", "events": "all"}]}`), batchWith(1, list(), 4, m(9, m(0, true, 1, 1, 2, 77))))
	if !slices.Equal(reply.Granted, []uint64{77}) {
		t.Errorf("the granted subscriptions are %d", reply.Granted)
	}
}

// The rules that a table gives are the rules that a request can set, but for a default that
// is a document or names things of another request: a request refuses what stands for it.
func TestDefaultsOfRules(t *testing.T) {
	age := m(7, m(0, list(3)))
	key := m(13, m(0, 2))
	call := func(name string, args ...any) msgpack.Map { return m(9, m(0, m(1, m(0, name, 1, list(args...))))) }
	document := func(v any) msgpack.Map { return m(15, m(0, v)) }
	for _, test := range []struct {
		name string
		rule any
		want string
		// refused: a request cannot say it.
		refused bool
	}{
		{"null", 0, `null`, false},
		{"a boolean", m(1, true), `true`, false},
		{"an integer", m(2, int64(math.MinInt64)), `{"$i64": "-9223372036854775808"}`, false},
		{"a float", m(3, 0.25), `0.25`, false},
		{"bytes", m(4, []byte{1, 2}), `{"$bin": "AQI"}`, false},
		{"a text", m(5, "$fn"), `"$fn"`, false},
		{"a list", m(6, list(m(2, 1), m(5, "a"))), `[1, "a"]`, false},
		{"a function", call("math/abs", age), `{"$fn": {"name": "math/abs", "args": [{"$ref": ["age"]}]}}`, false},
		{"an expression", m(10, m(0, m(0, 0, 1, list(m(2, 1), m(2, 2))))), `{"$expr": {"op": "add", "args": [1, 2]}}`, false},
		{"a condition", m(11, m(0, m(0, m(0, m(0, list(3), 1, m(2, 18))), 1, m(5, "a"), 2, 0))), `{
			"$cond": {"if": {"op": "eq", "field": ["age"], "value": 18}, "then": "a", "else": null}
		}`, false},
		// A document as a default is no expression, so a map of it always has its mark.
		{"a document", document(m(field(2), 1)), `{"$map": {"name": 1}}`, true},
		{"a document that looks like an expression", document(m(field(5), 1)), `{"$map": {"$fn": 1}}`, true},
		{"a list of documents", document(list(m(field(2), 1), m(field(6), 1))), `[{"name": 1}, {"$map": {"$i64": 1}}]`, true},
		{"a key", call("has_key", key), `{"$fn": {"name": "has_key", "args": [{"$unnamed": "key"}]}}`, true},
		{"keys", call("pick", m(6, list(key, key))), `{"$fn": {"name": "pick", "args": [[{"$unnamed": "key"}, {"$unnamed": "key"}]]}}`, true},
		{"a way", call("exists", m(14, m(0, list()))), `{"$fn": {"name": "exists", "args": [{"$unnamed": "path"}]}}`, true},
		{"a parameter", m(12, m(0, 0)), `{"$unnamed": "param"}`, true},
		{"another query", m(8, m(0, 0, 1, list())), `{"$unnamed": "query"}`, true},
		{"an event", m(16, m(0, 1)), `{"$unnamed": "event"}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			rule := m(0, list(3), 1, "int", 12, test.rule)
			reply := recordsOf(m(18, m(0, 55, 1, m(0, "users", 1, "main", 2, list(rule), 3, 4))))
			rules := `[{"path": ["age"], "type": "int", "default": ` + test.want + `}]`
			same(t, told(t, one(`{"get_table_schema": "users"}`), reply), batchText(`{"records": [
				{"get_table_schema": "users", "repo": "main", "schema": `+rules+`, "schema_version": 4}
			]}`))
			_, err := named.Parse([]byte(one(`{"set_table_schema": "users", "schema": ` + rules + `}`)))
			if (err != nil) != test.refused {
				t.Errorf("as a request: %v", err)
			}
		})
	}
}

// A change has the text of the record id as its key and the record with its names; what is
// neither stays bytes.
func TestChangesOfRecords(t *testing.T) {
	key := make([]byte, 16)
	key[15] = 1
	event := m(0, "main", 1, 8, 2, 9, 3, 0, 4, 12, 5, list(
		m(0, "users", 1, key, 2, 0, 3, encode(t, m(field(2), "ann", field(4), m(field(6), "5")))),
		m(0, "users", 1, key, 2, 1, 3, nil),
		m(0, "users", 1, []byte{1, 2}, 2, 0, 3, []byte{0xc1}, 4, list(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16)),
	))
	got := told(t, one(`{"changes_since": 7, "repo": "main", "limit": 25}`), recordsOf(m(4, m(0, 7, 1, list(event), 3, 15))))
	same(t, got, batchText(`{"records": [{
		"typedReply": 4, "changes_since": 7, "gap_at": null, "visible_through": 15,
		"events": [{
			"repo": "main", "commit_version": 8, "tx_id": 9, "actor": "System", "timestamp_ns": 12,
			"changes": [
				{"table": "users", "key": "1111111111111112", "op": "Put", "value": {"name": "ann", "body": {"$map": {"$i64": "5"}}}},
				{"table": "users", "key": "1111111111111112", "op": "Delete", "value": null},
				{"table": "users", "key": {"$bin": "AQI"}, "op": "Put", "value": {"$bin": "wQ"}, "incarnation": {"$bin": "AQIDBAUGBwgJCgsMDQ4PEA"}}
			]
		}]
	}]}`))
}

// The id of a batch is that of the caller, also when it is a text.
func TestIDOfABatch(t *testing.T) {
	for id, want := range map[string]string{
		`"first"`: `"first"`, `7`: `7`, `{"$u64": "18446744073709551615"}`: `{"$u64": "18446744073709551615"}`,
	} {
		request := `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": ` + id + `, "queries": {"a": ` + people + `}}}`
		same(t, told(t, request, m(3, m(0, m(0, 0, 1, m(), 2, list(), 4, 5)))), `{
			"kind": "batch", "response": {"id": `+want+`, "results": {}, "execution_plan": [], "execution_time_us": 5}
		}`)
	}
}

// Members of a newer server change nothing, and are told by their numbers.
func TestMembersOfANewerServer(t *testing.T) {
	row := stored("", field(2), "ann")
	newer := m(22, append(slices.Clone(row[0].Value.(msgpack.Map)), m(9, "later")...))
	reply := m(3, m(0, m(0, 1, 1, m(0, m(1, list(newer, newer), 77, m())), 2, list(), 4, 5), 9, "later"))
	opened := open(t, one(people), reply)
	text, err := textOf(opened, known)
	if err != nil {
		t.Fatal(err)
	}
	same(t, text, `{"kind": "batch", "response": {
		"id": 1, "results": {"a": {"records": [{"name": "ann"}, {"name": "ann"}]}}, "execution_plan": [], "execution_time_us": 5
	}}`)
	named, err := opened.Named(known, naming.Values, true)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(named.Passed)
	if want := []string{"DbResponse 9", "QueryRecord 9", "QueryResult 77"}; !slices.Equal(named.Passed, want) {
		t.Errorf("passed over %q, want %q", named.Passed, want)
	}
}

// A fetch_next names no table, so its rows need the plan of the request that opened the
// cursor.
func TestPagesOfACursor(t *testing.T) {
	const next = `{"op": "fetch_next", "cursor_id": 5}`
	page := func(records ...any) msgpack.Map { return m(22, m(0, 5, 1, m(1, list(records...)), 2, false)) }
	same(t, told(t, next, page()), `{"kind": "cursor_page", "cursor_id": 5, "page": {"records": []}, "has_more": false}`)

	row := page(stored("", field(1), 7))
	if text, err := textOf(open(t, next, row), known); err == nil {
		t.Errorf("rows without their request: %s", text)
	}
	opening := plan(t, `{
		"op": "create_cursor", "query_version": 5, "db": "app", "query": {"from": ["second", "users"]}, "page_size": 2
	}`)
	request, err := named.Parse([]byte(next))
	if err != nil {
		t.Fatal(err)
	}
	opened, err := opening.Next(request).Open(encode(t, row))
	if err != nil {
		t.Fatal(err)
	}
	text, err := textOf(opened, known)
	if err != nil {
		t.Fatal(err)
	}
	same(t, text, `{"kind": "cursor_page", "cursor_id": 5, "page": {"records": [{"age": 7}]}, "has_more": false}`)
}

// Ids without a name are asked for together, and are never told as numbers.
func TestIDsWithoutANameInRows(t *testing.T) {
	opened := open(t, one(people), recordsOf(stored("", field(77), 1, field(2), m(field(78), 1)), stored("", field(77), 1)))
	for _, last := range []bool{false, true} {
		_, err := opened.Named(known, naming.Values, last)
		wantUnnamed(t, err, map[string][]uint64{"main": {77, 78}})
	}
	more := names{"main": {2: "name", 77: "late", 78: "later"}}
	text, err := textOf(opened, more)
	if err != nil {
		t.Fatal(err)
	}
	same(t, text, batchText(`{"records": [{"late": 1, "name": {"later": 1}}, {"late": 1}]}`))
}
