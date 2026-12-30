package named_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/value"
)

// refusal is a text, the place where it is refused and a part of the message.
type refusal struct{ text, path, words string }

// checkRefusals puts each text into its place and expects a refusal of the form, also
// for the same request made of Go values.
func checkRefusals(t *testing.T, whole func(string) string, path string, rows []refusal) {
	t.Helper()
	for _, row := range rows {
		text, path := whole(row.text), path+row.path
		_, err := named.Parse([]byte(text))
		var refused *named.Error
		if !errors.As(err, &refused) || refused.Kind != named.KindShape || refused.Path != path || !strings.Contains(refused.Message, row.words) {
			t.Errorf("%s\ngot  %v\nwant %s with %q", text, err, path, row.words)
			continue
		}
		root, err := goTree(text)
		if err != nil || strings.Contains(refused.Message, "ambiguous") {
			// A tag that is wrong, or a number whose type a Go value tells.
			continue
		}
		if _, err := named.New(root); !errors.As(err, &refused) || refused.Kind != named.KindShape || refused.Path != path {
			t.Errorf("%s\nof Go values: got %v, want %s", text, err, path)
		}
	}
}

func same(text string) string { return text }

func TestRefusedRequests(t *testing.T) {
	checkRefusals(t, same, "$", []refusal{
		{`{}`, ".op", "names itself"},
		{`{"op": 1}`, ".op", "found a number"},
		{`{"op": "pong"}`, ".op", `no request "pong"; expected one of ping, `},
		{`{"op": "ping", "x": 1}`, ".x", "no member is expected"},
		{`{"op": "tx_rollback", "db": "app", "tx_handle": 41, "surprise": true}`, ".surprise", `no member "surprise"; expected one of db, tx_handle`},
		{`{"op": "tx_rollback", "db": "app"}`, ".tx_handle", "missing"},
		{`{"op": "tx_rollback", "db": 7, "tx_handle": 41}`, ".db", "expected a string, found a number"},
		{`{"op": "set_superuser", "user": "u", "on": 1, "hmac": null}`, ".on", "expected true or false, found a number"},
		// The reserved spelling of the dictionary is not that of the builders.
		{`{"op": "repl", "repl_op": "hello", "proto_ver": 1, "node_id": "n"}`, ".variant", "missing; expected one of hello"},
		{`{"op": "repl", "variant": 1}`, ".variant", "expected one of hello"},
		{`{"op": "create_cursor", "db": "app", "query": {"from": "t"}, "page_size": 1, "scopes": []}`, ".scopes", "does not carry"},
		{`{"op": "create_cursor", "db": "app", "query": [], "page_size": 1}`, ".query", "expected an object, found an array"},
		{`{"op": "issue_rest_nonces", "count": 4294967296}`, ".count", "from 0 to 4294967295"},
		{`{"op": "change_password_challenge", "client_nonce_cp": "AQID"}`, ".client_nonce_cp", "$bin"},
		{`{"op": "change_password_challenge", "client_nonce_cp": {"$bin": "AQ=="}}`, ".client_nonce_cp", "base64url"},
		{`{"op": "get_record", "db": "app", "repo": "main", "table": "t", "key": {"$bin": "AQID"}}`, ".key", "expected 16 bytes, found 3"},
	})
	if _, err := named.Parse([]byte("7")); err == nil || err.Error() != "named: $: expected an object, found a number" {
		t.Errorf("a number: got %v", err)
	}
}

func TestRefusedIntegers(t *testing.T) {
	checkRefusals(t, func(handle string) string {
		return `{"op": "tx_rollback", "db": "app", "tx_handle": ` + handle + `}`
	}, "$.tx_handle", []refusal{
		{"-1", "", "from 0 to 18446744073709551615"},
		{"1.5", "", "expected an integer"},
		{"5.0", "", "expected an integer"},
		{`"5"`, "", "found a string"},
		{"null", "", "found null"},
		{"9007199254740992", "", "$u64"},
		{`{"$u64": 5}`, "", "takes a text"},
		{`{"$u64": "18446744073709551616"}`, "", "out of range"},
		{`{"$big": "18446744073709551616"}`, "", "from 0 to"},
		{`{"$i64": "-1"}`, "", "from 0 to"},
		{`{"$i64": "05"}`, "", "decimal integer"},
		{`{"$f64": "5"}`, "", "expected an integer"},
	})
}

func TestRefusedBatches(t *testing.T) {
	checkRefusals(t, func(members string) string {
		return `{"op": "execute", "db": "app", "batch": ` + members + `}`
	}, "$.batch", []refusal{
		{`[]`, "", "expected an object"},
		{`{"queries": {}}`, ".id", "missing"},
		{`{"id": 1}`, ".queries", "missing"},
		{`{"id": 1, "queries": []}`, ".queries", "expected an object"},
		{`{"id": -1, "queries": {}}`, ".id", "from 0 to"},
		{`{"id": 1, "name": 1, "queries": {}}`, ".name", "expected a string"},
		{`{"id": 1, "queries": {}, "scopes": []}`, ".scopes", "does not carry"},
		{`{"id": 1, "queries": {}, "interner_epochs": {}}`, ".interner_epochs", "no member"},
		{`{"id": 1, "queries": {}, "isolation": "none"}`, ".isolation", `"none" is not one of snapshot`},
		{`{"id": 1, "queries": {}, "return_only": ["b"]}`, ".return_only[0]", `no operation "b"`},
		{`{"id": 1, "queries": {"0": {"from": "t"}}}`, ".queries.0", "is a number"},
		{`{"id": 1, "queries": {"99999999999999999999999": {"from": "t"}}}`, ".queries.99999999999999999999999", "is a number"},
		{`{"id": 1, "queries": {"b": {"from": "t"}, "@b": {"from": "t"}}}`, ".queries.@b", `"b" is given twice`},
		{`{"id": 1, "queries": {"two words": 1}}`, `.queries["two words"]`, "expected an object"},
	})
}

func TestRefusedOperations(t *testing.T) {
	checkRefusals(t, entryOf, "$.batch.queries.a", []refusal{
		{`{}`, "", "names no operation"},
		{`{"unknown_operator": true}`, "", `"unknown_operator" is not one`},
		{`{"from": "t", "insert_into": "t", "values": []}`, "", `two operations, "from" and "insert_into"`},
		// The lowered form of the clients is not the named one.
		{`{"variant": "from", "from": {"repo": "main", "table": "t"}}`, ".variant", "no member"},
		{`{"from": 7}`, ".from", "found a number"},
		{`{"from": ["t"]}`, ".from", "[repo, table]"},
		{`{"from": "t", "limit": 5}`, ".limit", `no member "limit"`},
		{`{"from": "t", "after": ["b"]}`, ".after[0]", "no operation"},
		{`{"from": "t", "after": [0]}`, ".after[0]", "found a number"},
		{`{"insert_into": "t"}`, ".values", "missing"},
		{`{"insert_into": "t", "values": [5]}`, ".values[0]", "a map of field names"},
		{`{"insert_into": "t", "values": [{"$fn": "NOW"}]}`, ".values[0]", "a map of field names"},
		{`{"insert_into": "t", "records_idmsgpack": []}`, ".records_idmsgpack", "no member"},
		{`{"list": "planets"}`, ".list", `"planets" is not one of`},
		{`{"list": "users", "repo": "main"}`, ".repo", "no member"},
		{`{"list_activity": 1, "scope": "own", "kind": "all"}`, ".list_activity", "expected true"},
		{`{"cancel_tx": 1, "repo": "main"}`, ".repo", "no member"},
		{`{"chmod": {"table": ["app", "main"]}, "mode": 1}`, ".chmod.table", "expected 3 elements, found 2"},
		{`{"chmod": {"database": "app", "function": "f"}, "mode": 1}`, ".chmod", "exactly one of"},
		{`{"chmod": {"planet": "app"}, "mode": 1}`, ".chmod.planet", `no member "planet"; expected one of`},
		{`{"alter_subscription": "s", "action": "set_profile"}`, ".action", `"set_profile" is written {"set_profile": ...}`},
		{`{"alter_subscription": "s", "action": {"pause": true}}`, ".action", "is written as a string"},
		{`{"alter_subscription": "s", "action": 1}`, ".action", "found a number"},
		{`{"alter_repo": "main", "durability": {"wal_retention_max_bytes": 0}}`, ".durability.wal_retention_max_bytes", "positive"},
		{`{"create_index": "i", "table": "t", "fields": ["a"]}`, ".fields[0]", "an array of field names"},
		{`{"insert_into": "t", "values": [], "select": {"fields": [["a", "b"]]}}`, ".select.fields[0]", "one field name"},
		{`{"insert_into": "t", "values": [], "select": {"fields": [{"output": 0}]}}`, ".select.fields[0]", "by its label"},
		{`{"from": "t", "where": {"op": "near", "field": ["x"]}}`, ".where.op", `"near" is not one of`},
		{`{"from": "t", "where": {"op": "vector_similarity", "field": ["x"], "query": [1e99], "k": 1}}`, ".where.query[0]", "32-bit float"},
		// An integer with no literal is refused where it could be stored.
		{`{"call": "f", "params": [{"$u64": "18446744073709551615"}]}`, ".params[0]", "beyond i64"},
		{
			`{"update": "t", "set": {"x": {"$expr": {"op": "add", "args": [{"$ref": "y"}, 1]}}}}`,
			".set.x.$expr.args[0].$ref", "only as an argument of $fn",
		},
		{
			`{"update": "t", "set": {"x": {"$fn": {"name": "f", "args": [[{"$ref": "y"}]]}}}}`,
			".set.x.$fn.args[0][0].$ref", "only as an argument of $fn",
		},
		// Where only a value may stand an expression is refused.
		{
			`{"add_schema_rule": "t", "rule": {"path": ["x"], "type": "any", "one_of": [{"$fn": "NOW"}]}}`,
			".rule.one_of[0]", "only a value may stand here",
		},
		{
			`{"from": "t", "pagination": {"mode": "After", "key": [{"$param": "p"}]}}`,
			".pagination.key[0]", "only a value may stand here",
		},
		{`{"from": "t", "group_by": {"fields": [["a"]], "output_slots": [1]}}`, ".group_by.output_slots", "does not carry"},
		{`{"over": [1], "bind_row": "r", "batch": {"id": 1, "queries": {}}}`, ".over", `no member "over"`},
		{`{"over": [1], "for_each": {"id": 1, "queries": {}}}`, ".bind_row", "missing"},
		{`{"over": [1], "bind_row": "7", "for_each": {"id": 1, "queries": {}}}`, ".bind_row", "is a number"},
		{`{"bind_row": "r", "for_each": {"id": 1, "queries": {}}}`, ".over", "missing"},
	})
}

func TestRefusedFields(t *testing.T) {
	checkRefusals(t, func(field string) string {
		return entryOf(`{"from": "t", "where": {"op": "exists", "field": ` + field + `}}`)
	}, "$.batch.queries.a.where.field", []refusal{
		{`[]`, "", "at least one"},
		{`7`, "", "found a number"},
		{`[1]`, "[0]", "found a number"},
		{`["a", 1]`, "[1]", "found a number"},
		{`{"output": 0}`, "", "by its label"},
		{`{"identity": false}`, "", "identity"},
		{`{"repo": "main", "table": "t"}`, "", "identity"},
	})
}

func TestRefusedColumns(t *testing.T) {
	checkRefusals(t, func(items string) string {
		return entryOf(`{"from": "t", "select": {"items": ` + items + `}}`)
	}, "$.batch.queries.a.select.items", []refusal{
		{`[{"type": "field", "path": ["a"]}, {"type": "field", "path": ["b", "a"]}]`, "[1]", `the label "a"`},
		{`[{"type": "count_all"}, {"type": "count_all"}]`, "[1]", `the label "count"`},
		{`[{"type": "count_all", "alias": 0}]`, "[0].alias", "found a number"},
		{`[{"type": "everything"}]`, "[0].type", `"everything" is not one of all`},
		{`[7]`, "[0]", "expected an object"},
		{`7`, "", "expected an array"},
	})
}

func TestRefusedStoredValues(t *testing.T) {
	checkRefusals(t, func(stored string) string {
		return entryOf(`{"insert_into": "t", "values": [{"x": ` + stored + `}]}`)
	}, "$.batch.queries.a.values[0].x", []refusal{
		{"5.0", "", "ambiguous"},
		{"1e3", "", "ambiguous"},
		{"-0", "", "ambiguous"},
		{"9007199254740992", "", "$i64"},
		{"1e999", "", "beyond the range"},
		{`{"$i64": 5}`, "", "$i64 takes a text, not a number"},
		{`{"$i64": "9223372036854775808"}`, "", "out of range"},
		{`{"$big": "18446744073709551616"}`, "", "beyond 64 bits"},
		{`{"$dec": "1e5"}`, "", "decimal number"},
		{`{"$f64": "NaN"}`, "", "finite"},
		{`{"$f64": "-Infinity"}`, "", "finite"},
		{`{"$f64": "inf"}`, "", "64-bit float"},
		{`{"$set": [1]}`, "", "no sets"},
		{`{"$set": 1}`, "", "$set takes an array"},
		{`{"$map": 1}`, "", "$map takes an object"},
		{`{"$weight": 1}`, "", `"$weight" is no tag; a map with this one key is written {"$map": ...}`},
		{`{"$ref": "name"}`, "", "only as an argument of $fn"},
		{`{"$fn": "NOW", "$expr": {}}`, "", "one expression"},
		{`{"$fn": "NOW", "at": 1}`, ".at", `"$fn" takes no such member`},
		{`[{"deep": {"$weight": 1}}]`, "[0].deep", "is no tag"},
	})
}

func TestRefusedComparedValues(t *testing.T) {
	checkRefusals(t, func(compared string) string {
		return entryOf(`{"from": "t", "where": {"op": "eq", "field": ["x"], "value": ` + compared + `}}`)
	}, "$.batch.queries.a.where.value", []refusal{
		{"5.0", "", "ambiguous"},
		{`{}`, "", "no value here"},
		{`{"a": 1}`, "", "no value here"},
		{`{"$map": {"a": 1}}`, "", "no value here"},
		{`{"$set": []}`, "", "no value here"},
		{`{"$f64": "Infinity"}`, "", "finite"},
		{`{"$fn": "NOW", "x": 1}`, ".x", "takes no such member"},
		{`{"$fn": 1}`, ".$fn", "expected an object"},
		{`{"$fn": {"args": []}}`, ".$fn.name", "missing"},
		{`{"$expr": {"op": "pow", "args": []}}`, ".$expr.op", `"pow"`},
		{`{"$cond": {"if": {"op": "exists", "field": ["x"]}, "then": 1}}`, ".$cond.else", "missing"},
		{`{"$event": "time"}`, ".$event", "commit_version"},
		{`{"$event": 1}`, ".$event", "expected a string"},
		{`{"$param": "p"}`, ".$param", `no binding "p"`},
		{`{"$query": "b"}`, ".$query", `no operation "b"`},
		{`{"$query": "a", "path": 1}`, ".path", "expected a string"},
		{`{"$query": "a", "path": "[0"}`, ".path", `malformed at "[0"`},
		{`{"$query": "a", "path": "a..b"}`, ".path", "malformed"},
		{`{"$query": "a", "path": "[99999999999999999999]"}`, ".path", "malformed"},
	})
}

func TestRefusedNestedBodies(t *testing.T) {
	nested := func(bind, compared string) string {
		return `{"batch": {"id": 1, "queries": {"b": {"from": "t", "where": {"op": "eq", "field": ["x"], "value": ` + compared + `}}}}, "bind": ` + bind + `}`
	}
	const inner = ".batch.queries.b.where.value"
	checkRefusals(t, entryOf, "$.batch.queries.a", []refusal{
		{nested("{}", `{"$param": "p"}`), inner + ".$param", "no binding"},
		// A nested body does not see the operations around it.
		{nested("{}", `{"$query": "a"}`), inner + ".$query", "no operation"},
		{nested(`{"0": 1}`, "1"), ".bind.0", "is a number"},
		{nested(`{"p": 1, "@p": 2}`, "1"), ".bind.@p", "given twice"},
		{nested(`[]`, "1"), ".bind", "expected an object"},
		{`{"batch": {"id": 1, "queries": {}, "scopes": []}}`, ".batch.scopes", "does not carry"},
		{`{"batch": {"id": 1, "queries": {}}, "mode": 1}`, ".mode", "no member"},
	})
	other := batchOf(`{
		"n": {"batch": {"id": 1, "queries": {"b": {"from": "t"}}}},
		"a": {"from": "t", "where": {"op": "eq", "field": ["x"], "value": {"$query": "n", "path": "c"}}}
	}`)
	checkRefusals(t, same, "$.batch.queries.a.where.value.path", []refusal{{other, "", `no nested operation "c"`}})
}

func TestTextsThatAreRefused(t *testing.T) {
	aliases := make([]string, 1001)
	for i := range aliases {
		aliases[i] = `"q` + strings.Repeat("x", i) + `": {"from": "t"}`
	}
	many := batchOf("{" + strings.Join(aliases, ", ") + "}")
	// The root, the batch, the operations, one of them, its rows and a row are around.
	const around = 6
	deep := func(depth int) string {
		return entryOf(`{"insert_into": "t", "values": [{"x": ` + strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth) + `}]}`)
	}
	for _, test := range []struct {
		name, text string
		kind       named.Kind
		path       string
	}{
		{"no JSON", `{"op": "ping"`, named.KindJSON, "$"},
		{"member twice", `{"op": "ping", "op": "status"}`, named.KindShape, "$.op"},
		{"operations", many, named.KindLimit, "$.batch.queries"},
		{"depth", deep(256 - around + 1), named.KindLimit, "$.batch.queries.a.values[0].x" + strings.Repeat("[0]", 256-around)},
	} {
		_, err := named.Parse([]byte(test.text))
		var refused *named.Error
		if !errors.As(err, &refused) || refused.Kind != test.kind || refused.Path != test.path {
			t.Errorf("%s: got %.300v", test.name, err)
		}
	}
	// The deepest text is walked; that the server reads documents less deep is its own
	// refusal.
	if _, err := named.Parse([]byte(deep(256 - around))); err != nil {
		t.Errorf("the deepest text: %.300v", err)
	}
	// The tag says that the number is an integer, the plain number is of any type.
	vector := func(number string) string {
		return entryOf(`{"from": "t", "where": {"op": "vector_similarity", "field": ["x"], "query": [` + number + `], "k": 1}}`)
	}
	if _, err := named.Parse([]byte(vector("1"))); err != nil {
		t.Error(err)
	}
	if _, err := named.Parse([]byte(vector(`{"$i64": "1"}`))); err == nil || !strings.Contains(err.Error(), "where.query[0]: expected a number") {
		t.Errorf("an integer as a float: got %v", err)
	}
	if _, err := named.New(value.Object{{Name: "op", Value: 5}}); err == nil {
		t.Error("a Go type without a form was accepted")
	}
}

// An array of arguments is two levels on the wire.
func TestWireIsLessDeepThanText(t *testing.T) {
	const depth = 200
	text := entryOf(`{"call": "f", "params": [` + strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth) + `]}`)
	request, err := named.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var refused *named.Error
	if _, err := request.Encode(dictionaries()); !errors.As(err, &refused) || refused.Kind != named.KindLimit || refused.Path != "$" {
		t.Errorf("got %v", err)
	}
}

// A refusal shows a text of the caller only in part.
func TestRefusalsAreShort(t *testing.T) {
	name := bytes.Repeat([]byte("n"), 100_000)
	_, err := named.Parse([]byte(`{"op": "ping", "` + string(name) + `": 1}`))
	if err == nil || len(err.Error()) > 200 {
		t.Errorf("got %.300v", err)
	}
}
