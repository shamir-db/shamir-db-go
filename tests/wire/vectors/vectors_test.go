package vectors

import (
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named"
)

const (
	drop = `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"drop_db": "old", "hmac": "TAG"}}}}`
	read = `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"from": "users", "where": {"op": "exists", "field": ["age"]}}}}}`
	add  = `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"insert_into": "users", "values": [{"n": 1}]}}}}`
	both = `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"from": "users"}, "b": {"list": "users"}}}}`
)

func confirmed(with string) string { return strings.Replace(drop, "TAG", with, 1) }

func parsed(t *testing.T, text string) *named.Request {
	t.Helper()
	request, err := named.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func bytesOf(t *testing.T, text string, names named.Names) string {
	t.Helper()
	encoded, err := parsed(t, text).Encode(names)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(encoded.Body)
}

// Every way in which cases and rows can differ is told.
func TestDifferencesAreFound(t *testing.T) {
	names := named.Names{"main": {Incarnation: [16]byte{15: 7}, IDs: map[string]uint64{"age": 5}}}
	rows, err := parse([]byte(`{
		"dictionaries": {"full": {"main": {"incarnation": "00000000000000000000000000000007", "fields": {"5": "age"}}}},
		"vectors": [
			{"name": "drop", "kind": "request", "named": ` + confirmed(tag) + `, "hex": "` + bytesOf(t, confirmed(tag), names) + `"},
			{"name": "read", "kind": "request", "dictionary": "full", "named": ` + read + `, "hex": "` + bytesOf(t, read, names) + `"},
			{"name": "both", "kind": "request", "named": ` + both + `, "hex": "00"},
			{"name": "ping", "kind": "request", "named": {"op": "ping"}, "hex": "00"},
			{"name": "page", "kind": "request", "named": {"op": "fetch_next", "cursor_id": 1}, "hex": "00"},
			{"name": "none", "kind": "refused", "named": {"op": "none"}, "place": "op"},
			{"name": "pong", "kind": "reply", "named": {"kind": "pong"}, "hex": "00"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	var ofQuery []string
	for _, row := range rows {
		if row.OfQuery {
			ofQuery = append(ofQuery, row.Name)
		}
	}
	if want := []string{"read", "page"}; len(rows) != 5 || !slices.Equal(ofQuery, want) {
		t.Errorf("%q of %d rows are those of package query, want %q", ofQuery, len(rows), want)
	}
	rows = rows[:2]
	right := map[string]*named.Request{"drop": parsed(t, confirmed("confirm")), "read": parsed(t, read), "go: own": parsed(t, both)}
	with := func(name, text string) map[string]*named.Request {
		cases := map[string]*named.Request{name: parsed(t, text)}
		for known, request := range right {
			if _, changed := cases[known]; !changed {
				cases[known] = request
			}
		}
		return cases
	}
	without := map[string]*named.Request{"drop": right["drop"]}
	for _, test := range []struct {
		name     string
		cases    map[string]*named.Request
		notBuilt map[string]string
		coming   []string
		want     string
	}{
		{"all is right", right, nil, nil, ""},
		{"a row with an excuse", without, map[string]string{"read": "nobody reads"}, nil, ""},
		{"a row of a later contract", with("new", read), nil, []string{"new"}, ""},
		{"other bytes", with("read", strings.Replace(read, "users", "user", 1)), nil, nil, `"read" gives `},
		{"a name without an id", with("read", add), nil, nil, `"read" gives `},
		{"no case", without, nil, nil, `"read" is not built`},
		{"a case and an excuse", right, map[string]string{"read": "nobody reads"}, nil, `"read" has a case and an excuse`},
		{"no row", with("new", read), nil, nil, `"new" has no row`},
		{"an excuse for nothing", right, map[string]string{"new": "nobody reads"}, nil, `"new" is excused and has no row`},
	} {
		wrong := Compare(rows, test.cases, test.notBuilt, test.coming...)
		if test.want == "" && len(wrong) > 0 || test.want != "" && (len(wrong) != 1 || !strings.HasPrefix(wrong[0], test.want)) {
			t.Errorf("%s: got %q, want %q", test.name, wrong, test.want)
		}
	}
	// When the row has come, it is compared like the others.
	rows[1].Name = "new"
	if wrong := Compare(rows, map[string]*named.Request{"drop": right["drop"], "new": parsed(t, both)}, nil, "new"); len(wrong) != 1 {
		t.Errorf("a wrong row that was awaited gives %q", wrong)
	}
}

func TestFilesThatAreRefused(t *testing.T) {
	const dictionary = `"dictionaries": {"full": {}}`
	for name, text := range map[string]string{
		"no JSON":                    `{`,
		"another dictionary":         `{` + dictionary + `, "vectors": [{"kind": "request", "named": {"op": "ping"}, "dictionary": "none"}]}`,
		"no request":                 `{` + dictionary + `, "vectors": [{"kind": "request", "named": {"op": "none"}}]}`,
		"no bytes":                   `{` + dictionary + `, "vectors": [{"kind": "request", "named": {"op": "ping"}, "hex": "0"}]}`,
		"a short incarnation":        `{"dictionaries": {"full": {"main": {"incarnation": "07"}}}}`,
		"a field without a number":   `{"dictionaries": {"full": {"main": {"incarnation": "00000000000000000000000000000007", "fields": {"a": "b"}}}}}`,
		"an incarnation of no bytes": `{"dictionaries": {"full": {"main": {"incarnation": "x"}}}}`,
	} {
		if rows, err := parse([]byte(text)); err == nil {
			t.Errorf("%s gives %d rows", name, len(rows))
		}
	}
	if _, err := Read("nowhere.json"); err == nil {
		t.Error("a file that is not there is read")
	}
}
