package replies_test

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
)

// names are the dictionaries of the tests: the field names of a repository by their ids.
type names map[string]map[uint64]string

func (n names) Name(repo string, id uint64) (name string, known bool) {
	name, known = n[repo][id]
	return name, known
}

// ids are the same names for a request.
func (n names) ids() named.Names {
	all := named.Names{}
	for repo, fields := range n {
		ids := map[string]uint64{}
		for id, name := range fields {
			ids[name] = id
		}
		all[repo] = named.Dictionary{Incarnation: [16]byte{1}, IDs: ids}
	}
	return all
}

// known are the names of the tests that have no names of their own.
var known = names{
	"main": {
		1: "id", 2: "name", 3: "age", 4: "body", 5: "$fn", 6: "$i64", 7: "_id", 8: "$ref", 9: "tags",
		300: "city", 70_000: "zip",
	},
	"second": {1: "age", 2: "address", 3: "city"},
}

func planOf(text string, names named.Names) (*naming.Plan, error) {
	request, err := named.Parse([]byte(text))
	if err != nil {
		return nil, err
	}
	encoded, err := request.Encode(names)
	if err != nil {
		return nil, err
	}
	return naming.NewPlan(request, encoded.Repos), nil
}

func plan(t testing.TB, request string) *naming.Plan {
	t.Helper()
	plan, err := planOf(request, known.ids())
	if err != nil {
		t.Fatalf("%v\n%s", err, request)
	}
	return plan
}

// batchOf is a request of these operations.
func batchOf(queries string) string {
	return `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": ` + queries + `}}`
}

// one is a request of the operation `a`.
func one(operation string) string { return batchOf(`{"a": ` + operation + `}`) }

const people = `{"from": "users"}`

// open decodes a reply that can be read.
func open(t testing.TB, request string, reply any) *naming.Opened {
	t.Helper()
	opened, err := plan(t, request).Open(encode(t, reply))
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

// textOf is the reply as a named text.
func textOf(opened *naming.Opened, names names) (string, error) {
	reply, err := opened.Named(names, naming.Tree, true)
	if err != nil {
		return "", err
	}
	text, err := reply.Text(1 << 24)
	return string(text), err
}

// told is the text of the reply to a request.
func told(t testing.TB, request string, reply any) string {
	t.Helper()
	text, err := textOf(open(t, request, reply), known)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// values are the members of a reply for a Go program.
func values(t testing.TB, request string, reply any) *naming.Reply {
	t.Helper()
	named, err := open(t, request, reply).Named(known, naming.Values, true)
	if err != nil {
		t.Fatal(err)
	}
	return named
}

// m is a map of the wire, of keys and values in turn. An int is an integer of the wire, and
// as a key the number of a member.
func m(items ...any) msgpack.Map {
	out := make(msgpack.Map, 0, len(items)/2)
	for i := 0; i < len(items); i += 2 {
		out = append(out, msgpack.Entry{Key: plain(items[i]), Value: plain(items[i+1])})
	}
	return out
}

func list(items ...any) []any {
	for i := range items {
		items[i] = plain(items[i])
	}
	return items
}

func plain(v any) any {
	if number, ok := v.(int); ok {
		if number < 0 {
			return int64(number)
		}
		return uint64(number)
	}
	return v
}

func encode(t testing.TB, tree any) []byte {
	t.Helper()
	if body, ok := tree.([]byte); ok {
		return body
	}
	body, err := msgpack.Encode(tree)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// field is the key of a stored field with an id below 256.
func field(id byte) []byte { return []byte{id} }

// batchWith is the reply to a batch of `a`, whose result has these members.
func batchWith(result ...any) msgpack.Map {
	return m(3, m(0, m(0, 1, 1, m(0, m(result...)), 2, list(list(0)), 4, 5)))
}

// recordsOf is the same for a result of records.
func recordsOf(records ...any) msgpack.Map { return batchWith(1, list(records...)) }

// stored is a whole record with its fields, and its id when that is not empty.
func stored(id string, fields ...any) msgpack.Map {
	row := msgpack.Packed{Value: m(fields...)}
	if id == "" {
		return m(22, m(0, row))
	}
	return m(22, m(0, row, 1, id))
}

// refusal is the root `error` of a fault with these members.
func refusal(members ...any) msgpack.Map { return m(14, m(members...)) }

func unhex(t testing.TB, text string) []byte {
	t.Helper()
	body, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// tree is a JSON text as Go values, with its numbers as they are written.
func tree(text []byte) (any, error) {
	reader := json.NewDecoder(strings.NewReader(string(text)))
	reader.UseNumber()
	var v any
	err := reader.Decode(&v)
	return v, err
}

// same wants the named text got to say what want says.
func same(t testing.TB, got, want string) {
	t.Helper()
	there, err := tree([]byte(want))
	if err != nil {
		t.Fatalf("%v\n%s", err, want)
	}
	here, err := tree([]byte(got))
	if err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	if at := (comparison{exact: true}).difference(there, here, "$"); at != "" {
		t.Errorf("%s\ngot  %s\nwant %s", at, got, want)
	}
}
