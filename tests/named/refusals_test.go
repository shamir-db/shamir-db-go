package named_test

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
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
		{`{"op": "create_cursor", "query_version": 5, "db": "app", "query": {"from": "t"}, "page_size": 1, "scopes": []}`, ".scopes", "does not carry"},
		{`{"op": "create_cursor", "query_version": 5, "db": "app", "query": [], "page_size": 1}`, ".query", "expected an object, found an array"},
		// Leaving the session out must not end all of them.
		{`{"op": "kick_sessions", "user": "bob"}`, ".session", "missing; write null"},
		{`{"op": "issue_rest_nonces", "count": 4294967296}`, ".count", "from 0 to 4294967295"},
		{`{"op": "change_password_challenge", "client_nonce_cp": "AQID"}`, ".client_nonce_cp", "$bin"},
		{`{"op": "change_password_challenge", "client_nonce_cp": {"$bin": "AQ=="}}`, ".client_nonce_cp", "base64url"},
		{`{"op": "get_record", "db": "app", "repo": "main", "table": "t", "key": {"$bin": "AQID"}}`, ".key", "expected 16 bytes, found 3"},
	})
	if _, err := named.Parse([]byte("7")); err == nil || err.Error() != "named: $: expected an object, found a number" {
		t.Errorf("a number: got %v", err)
	}
}

// A version that the server refuses is named before anything else of the request.
func TestRefusedVersions(t *testing.T) {
	for _, op := range []string{"execute", "tx_begin", "tx_execute", "tx_commit", "wait_for_visibility", "create_cursor"} {
		checkRefusals(t, func(rest string) string { return `{"op": "` + op + `"` + rest + `}` }, "$.query_version", []refusal{
			{"", "", "missing; expected 5"},
			{`, "query_version": 4, "other": 1`, "", "expected version 5, found 4"},
			{`, "query_version": "5"`, "", "expected an integer"},
			{`, "query_version": 4294967296`, "", "from 0 to 4294967295"},
		})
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
		return `{"op": "execute", "query_version": 5, "db": "app", "batch": ` + members + `}`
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
		// Leaving the group out must not clear it.
		{`{"chgrp": {"database": "app"}}`, ".group", "missing; write null"},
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
		{`{"add_schema_rule": "t", "rule": {"path": ["x"], "type": "any", "one_of": [{"note": 1, "$fn": "a"}]}}`, ".rule.one_of[0]", `"$fn" is an expression, and only a value may stand here`},
		{`{"add_schema_rule": "t", "rule": {"path": ["x"], "type": "any", "one_of": [{"$query": "a", "note": 1}]}}`, ".rule.one_of[0]", "only a value may stand here"},
		{`{"create_index": "i", "table": "t", "fields": [["a"]], "functional_args": [{"note": 1, "$expr": "a"}]}`, ".functional_args[0]", "only a value may stand here"},
		{`{"from": "t", "pagination": {"mode": "After", "key": [{"note": 1, "$cond": "a"}]}}`, ".pagination.key[0]", "only a value may stand here"},
		{`{"from": "t", "pagination": {"mode": "After", "key": [{"note": 1, "$event": "a"}]}}`, ".pagination.key[0]", "only a value may stand here"},
		// An operand: it runs, so the operation it names has to exist.
		{`{"update": "t", "set": {"x": {"$query": "adults", "path": "[0].name"}}}`, ".set.x.$query", `no operation "adults"`},
		{`{"update": "t", "set": {"x": {"$fn": "x", "note": 1}}}`, ".set.x.note", `takes no such member; stored data with this key is written {"$map": ...}`},
		{`{"from": "t", "pagination": {"mode": "After", "key": [1], "after_id": ""}}`, ".pagination.after_id", "the text is not a record id"},
		{`{"from": "t", "pagination": {"mode": "After", "key": [1], "after_id": "8DfbjXLth7APvt3qQPgt0"}}`, ".pagination.after_id", "is not a record id"},
		{`{"drop_index": "i", "table": "t", "request_id": "8Dfb"}`, ".request_id", "is not a record id"},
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
		{`[{"type": "all"}, {"type": "count_all"}]`, "[0]", "stands alone"},
		{`[{"type": "field", "path": ["a"]}, {"type": "all"}]`, "[1]", "stands alone"},
		{`[{"type": "all"}, {"type": "all"}]`, "[0]", "stands alone"},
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
		{`{"$weight": 1}`, "", `"$weight" is no tag; data with this key is written {"$map": ...}`},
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
		// Nor the bindings of the body around it.
		{
			`{
				"batch": {"id": 1, "queries": {"b": {"batch": {"id": 1, "queries": {"c": {"call": "f", "params": [{"$param": "p"}]}}}}}},
				"bind": {"p": 1}
			}`,
			".batch.queries.b.batch.queries.c.params[0].$param", `no binding "p"`,
		},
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

// checkLimit expects that a request is beyond a limit at a place that begins with `path`,
// or that it is accepted when `path` is empty.
func checkLimit(t *testing.T, name, text, path string) {
	t.Helper()
	_, err := named.Parse([]byte(text))
	if path == "" {
		if err != nil {
			t.Errorf("%s: %.300v", name, err)
		}
		return
	}
	var refused *named.Error
	if !errors.As(err, &refused) || refused.Kind != named.KindLimit || !strings.HasPrefix(refused.Path, path) {
		t.Errorf("%s: got %.300v, want a limit at %s", name, err, path)
	}
}

func inside(depth int, open, innermost, closing string) string {
	return strings.Repeat(open, depth) + innermost + strings.Repeat(closing, depth)
}

// What stands inside of each other goes as deep as the server follows it.
func TestDepthLimits(t *testing.T) {
	const operation = "$.batch.queries.a"
	for _, test := range []struct {
		name string
		// most is the deepest form that is accepted.
		most                     int
		open, innermost, closing string
		around, path             string
	}{
		{"inserted data", 63, "[", "1", "]", `{"insert_into": "t", "values": [{"x": %s}]}`, ".values[0].x[0]"},
		{"written data", 63, "[", "1", "]", `{"update": "t", "set": {"x": %s}}`, ".set.x[0]"},
		// A key is a value itself, not a member of a map: one level more.
		{"key of a page", 64, "[", "1", "]", `{"from": "t", "pagination": {"mode": "After", "key": [%s]}}`, ".pagination.key[0][0]"},
		{"condition", 63, `{"op": "not", "filter": `, `{"op": "exists", "field": ["x"]}`, "}", `{"from": "t", "where": %s}`, ".where.filter"},
		{"condition of an operation", 63, `{"op": "not", "filter": `, `{"op": "exists", "field": ["x"]}`, "}", `{"from": "t", "when": %s}`, ".when.filter"},
		{"compared value", 62, "[", "null", "]", `{"from": "t", "where": {"op": "eq", "field": ["x"], "value": %s}}`, ".where.value[0]"},
		{"argument", 63, "[", "null", "]", `{"call": "f", "params": [%s]}`, ".params[0][0]"},
		// The operand is counted on its own, without the record around.
		{"argument of an operand", 62, "[", "null", "]", `{"insert_into": "t", "values": [{"x": [[{"$fn": {"name": "f", "args": [%s]}}]]}]}`, ".values[0].x[0][0].$fn.args[0][0]"},
		{
			"selected expression", 63, `{"op": "add", "right": {"op": "literal", "value": 1}, "left": `, `{"op": "literal", "value": 1}`, "}",
			`{"from": "t", "select": {"items": [{"type": "expr", "expr": %s}]}}`, ".select.items[0].expr.left",
		},
		{"operations", 9, `{"batch": {"id": 1, "queries": {"b": `, `{"from": "t"}`, "}}}", "%s", ".batch.queries.b"},
	} {
		form := func(depth int) string {
			return entryOf(strings.Replace(test.around, "%s", inside(depth, test.open, test.innermost, test.closing), 1))
		}
		checkLimit(t, test.name, form(test.most), "")
		checkLimit(t, test.name, form(test.most+1), operation+test.path)
	}
	// An operator is four levels on the wire, so 64 of them do not fit there.
	operators := inside(62, `{"$expr": {"op": "add", "args": [`, "1", "]}}")
	checkLimit(t, "operators", entryOf(`{"call": "f", "params": [`+operators+`]}`), "$")
}

func TestCountLimits(t *testing.T) {
	numbered := func(count int, form string) string {
		members := make([]string, count)
		for i := range members {
			members[i] = strings.ReplaceAll(form, "#", strconv.Itoa(i))
		}
		return strings.Join(members, ", ")
	}
	for count, over := range map[int]bool{1000: false, 1001: true} {
		at := func(path string) string {
			if over {
				return path
			}
			return ""
		}
		checkLimit(t, "operations", batchOf("{"+numbered(count, `"q#": {"from": "t"}`)+"}"), at("$.batch.queries"))
		checkLimit(t, "bindings", entryOf(`{"batch": {"id": 1, "queries": {}}, "bind": {`+numbered(count, `"p#": 1`)+`}}`), at("$.batch.queries.a.bind"))
		checkLimit(t, "results", `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"from": "t"}}, "return_only": [`+
			numbered(count, `"a"`)+`]}}`, at("$.batch.return_only"))
		checkLimit(t, "repositories", entryOf(`{"subscribe": [`+numbered(count, `{"table": ["r#", "t"], "events": "all"}`)+`]}`), at("$"))
	}
	// A literal of a filter is one value in the text and three on the wire.
	literals := strings.Repeat("1,", msgpack.MaxRequestValues/3) + "1"
	checkLimit(t, "values", entryOf(`{"from": "t", "where": {"op": "in", "field": ["x"], "values": [`+literals+`]}}`), "$")
}

// The steps of a path are values of the request, those of all paths together. One path
// has no limit of its own.
func TestStepsOfPathsAreCounted(t *testing.T) {
	request := func(paths ...string) string {
		values := make([]string, len(paths))
		for i, path := range paths {
			values[i] = `{"$query": "b", "path": "` + path + `"}`
		}
		return batchOf(`{
			"a": {"from": "t", "where": {"op": "in", "field": ["x"], "values": [` + strings.Join(values, ", ") + `]}},
			"b": {"from": "t"}
		}`)
	}
	const place = "$.batch.queries.a.where.values"
	const most = msgpack.MaxRequestValues
	checkLimit(t, "long paths", request(strings.Repeat("[0]", 10_000), strings.Repeat(".x", 10_000)), "")
	checkLimit(t, "every row", request(strings.Repeat("[]", most+1)), place+"[0].path")
	// A name is three values: a map, its key and the id.
	checkLimit(t, "names", request(strings.Repeat(".x", most/3+1)), place+"[0].path")
	half := strings.Repeat("[]", most/2)
	checkLimit(t, "three paths", request(half, half, half), place+"[2].path")
}

// What only the numeric form shows is refused for the whole request, before a name is
// asked for.
func TestRefusalsOfTheServer(t *testing.T) {
	touch := func(names string) string {
		return `{"interner_touch": "main", "names": [` + names + `], "incarnation": {"$bin": "BwcHBwcHBwcHBwcHBwcHBw"}}`
	}
	checkRefusals(t, entryOf, "$", []refusal{
		{touch(strings.Repeat(`"n", `, 256) + `"n"`), "", "the server refuses this request: "},
		{touch(`""`), "", "the server refuses this request: "},
		{`{"create_index": "i", "table": "t", "fields": [["a"]], "vector_metric": "euclid"}`, "", `the vector metric "euclid" is not known`},
		{`{"from": "t", "where": {"op": "eq", "field": ["x"], "value": {"$fn": {"name": "has_key", "args": ["a"]}}}}`, "", "the function has_key"},
		{`{"insert_into": "t", "values": [], "on_conflict": {"target": [], "action": "select"}}`, "", "at least one target"},
	})
}

// The entry a `$query` names may be of any size: it is read once in a walk, not for every
// reference and every step. With one reading each this would be ten thousand million.
func TestReferencesDoNotRescanTheirTarget(t *testing.T) {
	junk := make([]string, 100_000)
	for i := range junk {
		junk[i] = `"m` + strconv.Itoa(i) + `": 1`
	}
	references := strings.TrimSuffix(strings.Repeat(`{"$query": "b", "path": "[0].x.x.x"}, `, 100_000), ", ")
	text := batchOf(`{
		"a": {"from": "t", "where": {"op": "in", "field": ["x"], "values": [` + references + `]}},
		"b": {"from": "t", ` + strings.Join(junk, ", ") + `}
	}`)
	_, err := named.Parse([]byte(text))
	var refused *named.Error
	if !errors.As(err, &refused) || refused.Path != "$.batch.queries.b.m0" {
		t.Errorf("got %.300v", err)
	}
}

// A refusal shows a text of the caller only in part.
func TestRefusalsAreShort(t *testing.T) {
	name := bytes.Repeat([]byte("n"), 100_000)
	_, err := named.Parse([]byte(`{"op": "ping", "` + string(name) + `": 1}`))
	if err == nil || len(err.Error()) > 200 {
		t.Errorf("got %.300v", err)
	}
	// This one comes from the check of the numeric form.
	_, err = named.Parse([]byte(entryOf(`{"create_index": "i", "table": "t", "fields": [["a"]], "vector_metric": "` + string(name) + `"}`)))
	if err == nil || !strings.Contains(err.Error(), "the vector metric") || len(err.Error()) > 300 {
		t.Errorf("got %.400v", err)
	}
}
