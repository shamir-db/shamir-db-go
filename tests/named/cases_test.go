package named_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/value"
)

const (
	contract           = "../../testdata/contract/"
	numericVectorsPath = contract + "crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	namedVectorsPath   = contract + "docs/guide-docs/client-server-protocol-spec/named_vectors.json"
)

// testCase is one row of testdata/cases:
//
//	=== KIND [REPOSITORIES] | NAME
//	the JSON text
//	---
//	the tree of the wire
//
// A `request` is a whole request, a `batch` the operations of an `execute`, an
// `operation` one of them; the tree is that of the same part. REPOSITORIES is the scope
// table.
//
// A `vector` is a whole request whose bytes are the shared numeric vector of this name.
// The trees of the other rows were computed from the tables and read by a person: they show
// what the bytes of named_vectors.json do not say, which member has which number.
//
// In a tree `{1: x}` has numbers as keys and `{#5: x}` fields, `h'00ff'` are bytes,
// `bin(x)` is a value packed in bytes and `ext1(x)` one packed in an extension.
type testCase struct {
	kind, name string
	// repos is nil when the row does not say it.
	repos []string
	text  string
	tree  string
}

func loadCases(t testing.TB) []testCase {
	t.Helper()
	files, err := filepath.Glob("testdata/cases/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	var cases []testCase
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		_, rows, _ := strings.Cut(string(content), "\n=== ")
		for _, row := range strings.Split(rows, "\n=== ") {
			head, rest, _ := strings.Cut(row, "\n")
			kind, name, hasName := strings.Cut(head, " | ")
			text, tree, hasTree := strings.Cut(rest, "\n---\n")
			if !hasName || !hasTree {
				t.Fatalf("%s: a row without its parts: %s", file, head)
			}
			c := testCase{name: name, text: text, tree: tree}
			var repos string
			var hasRepos bool
			if c.kind, repos, hasRepos = strings.Cut(kind, " ["); hasRepos {
				c.repos = []string{}
				if repos = strings.TrimSuffix(repos, "]"); repos != "" {
					c.repos = strings.Split(repos, ", ")
				}
			}
			cases = append(cases, c)
		}
	}
	return cases
}

// batchOf is an `execute` with these operations.
func batchOf(queries string) string {
	return `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "return_all": true, "queries": ` + queries + `}}`
}

func entryOf(operation string) string { return batchOf(`{"a": ` + operation + `}`) }

func (c testCase) request() string {
	switch c.kind {
	case "operation":
		return entryOf(c.text)
	case "batch":
		return batchOf(c.text)
	default:
		return c.text
	}
}

// part leads from a decoded request to the part that the row is about: the batch of an
// `execute`, its operations, the first of them, what it does.
func (c testCase) part(request any) any {
	steps := map[string][]uint64{"operation": {2, 2, 7, 0, 0}, "batch": {2, 2, 7}}
	for _, step := range steps[c.kind] {
		request = member(request, step)
	}
	return request
}

func member(node any, number uint64) any {
	entries, _ := node.(msgpack.Map)
	for _, entry := range entries {
		if key, ok := entry.Key.(uint64); ok && key == number {
			return entry.Value
		}
	}
	return nil
}

// dictionaries have a field for every width of a key on the wire.
func dictionaries() named.Names {
	fields := map[string]uint64{
		"id": 1, "name": 2, "age": 3, "email": 4, "address": 5, "tags": 6, "total": 7, "body": 8, "$fn": 9, "$i64": 10,
		"_version": 11, "_ts": 12, "records": 13, "count": 14, "_id": 15, "$query": 16, "path": 17, "note": 18, "city": 300, "zip": 70000,
	}
	second := map[string]uint64{}
	for name, id := range fields {
		second[name] = id + 1<<33
	}
	return named.Names{
		"main":   {Incarnation: filled(7), IDs: fields},
		"second": {Incarnation: filled(9), IDs: second},
	}
}

func filled(char byte) (incarnation [16]byte) {
	for i := range incarnation {
		incarnation[i] = char
	}
	return incarnation
}

func pack(t testing.TB, node any) []byte {
	t.Helper()
	body, err := msgpack.Encode(node)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func encode(t testing.TB, text string, names named.Names) []byte {
	t.Helper()
	request, err := named.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := request.Encode(names)
	if err != nil {
		t.Fatal(err)
	}
	return encoded.Body
}

// numericVectors are the shared bytes, by their names.
func numericVectors(t testing.TB) map[string]string {
	t.Helper()
	content, err := os.ReadFile(numericVectorsPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct{ Name, Kind, Hex string }
	if err := json.Unmarshal(content, &rows); err != nil {
		t.Fatal(err)
	}
	vectors := map[string]string{}
	for _, row := range rows {
		if row.Kind == "accept" {
			vectors[row.Name] = row.Hex
		}
	}
	return vectors
}

func TestCases(t *testing.T) {
	vectors := numericVectors(t)
	for _, c := range loadCases(t) {
		t.Run(c.kind+"/"+c.name, func(t *testing.T) {
			request, err := named.Parse([]byte(c.request()))
			if err != nil {
				t.Fatal(err)
			}
			if repos := reposOf(request); c.repos != nil && !slices.Equal(repos, c.repos) {
				t.Errorf("the scope table has %q, want %q", repos, c.repos)
			}
			encoded, err := request.Encode(dictionaries())
			if err != nil {
				t.Fatal(err)
			}
			body := encoded.Body
			decoded, err := wire.DecodeRequest(body)
			if err != nil {
				t.Fatalf("no request of the wire: %v", err)
			}
			if again := pack(t, decoded); !bytes.Equal(again, body) {
				t.Errorf("%x is not canonical: %x", body, again)
			}
			if c.kind == "vector" {
				if want := vectors[c.name]; hex.EncodeToString(body) != want || want == "" {
					t.Errorf("got %x, want %s", body, want)
				}
			} else {
				want, err := parseNotation(c.tree)
				if err != nil {
					t.Fatal(err)
				}
				if got := c.part(decoded); !bytes.Equal(pack(t, got), pack(t, want)) {
					t.Errorf("got  %s\nwant %s", render(got), render(want))
				}
			}
			checkGoTree(t, c.request(), request, body)
		})
	}
}

func reposOf(request *named.Request) []string {
	repos := []string{}
	for _, wanted := range request.Wanted() {
		repos = append(repos, wanted.Repo)
	}
	return repos
}

// checkGoTree makes the same request of Go values, which has to give the same bytes.
func checkGoTree(t *testing.T, text string, parsed *named.Request, body []byte) {
	t.Helper()
	root, err := goTree(text)
	if err != nil {
		t.Fatal(err)
	}
	request, err := named.New(root)
	if err != nil {
		t.Errorf("of Go values: %v", err)
		return
	}
	if !reflect.DeepEqual(request.Wanted(), parsed.Wanted()) {
		t.Errorf("of Go values: wants %+v, not %+v", request.Wanted(), parsed.Wanted())
	}
	if again, err := request.Encode(dictionaries()); err != nil || !bytes.Equal(again.Body, body) {
		t.Errorf("of Go values: got %x, %v, want %x", again.Body, err, body)
	}
}

// goTree reads a text and puts Go values in the place of its tags.
func goTree(text string) (value.Object, error) {
	parsed, err := tree.Parse([]byte(text))
	if err == nil {
		parsed, err = goValue(parsed, "")
	}
	root, _ := parsed.(value.Object)
	return root, err
}

// goValue converts the member `name`. The names of operations and bindings are free, so
// an object of them is no tag whatever they are.
func goValue(node any, name string) (any, error) {
	if members, ok := tree.MembersOf(node); ok && (name == "queries" || name == "bind") {
		object, _, err := goMembers(members)
		return object, err
	}
	view, err := tree.Look(node, nil)
	if err != nil {
		return nil, err
	}
	switch view.Kind {
	case tree.Int:
		return view.Int, nil
	case tree.Uint:
		return view.Uint, nil
	case tree.Big:
		return bigInt(view.Text), nil
	case tree.Decimal:
		return value.Decimal(view.Text), nil
	case tree.Float, tree.Whole:
		return view.Float, nil
	case tree.Bytes:
		return view.Bytes, nil
	case tree.List, tree.Set:
		items := make([]any, len(view.Items))
		for i, item := range view.Items {
			if items[i], err = goValue(item, ""); err != nil {
				return nil, err
			}
		}
		if view.Kind == tree.Set {
			return tree.SetValue(items), nil
		}
		return items, nil
	case tree.Object, tree.Map:
		object, entries, err := goMembers(view.Members)
		if err != nil {
			return nil, err
		}
		sorted := slices.IsSortedFunc(object, func(a, b value.Member) int { return strings.Compare(a.Name, b.Name) })
		switch {
		case view.Kind == tree.Object:
			return object, nil
		case sorted:
			return entries, nil
		}
		// A Go map has no order of its own.
		return value.Object{{Name: "$map", Value: object}}, nil
	}
	return node, nil
}

func goMembers(members tree.Members) (value.Object, map[string]any, error) {
	object := value.Object{}
	entries := map[string]any{}
	for name, node := range members.All() {
		inner, err := goValue(node, name)
		if err != nil {
			return nil, nil, err
		}
		object = append(object, value.Member{Name: name, Value: inner})
		entries[name] = inner
	}
	return object, entries, nil
}

// Every operation and every request has a case, and so has every variant that a text
// names.
func TestCoverageOfTheCases(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	operations := map[string]bool{}
	texts := map[string]map[string]bool{"": {}}
	var collect func(node any)
	collect = func(node any) {
		if items, ok := tree.ItemsOf(node); ok {
			for _, item := range items {
				collect(item)
			}
		}
		members, _ := tree.MembersOf(node)
		for name, inner := range members.All() {
			if text, ok := inner.(string); ok {
				if texts[name] == nil {
					texts[name] = map[string]bool{}
				}
				texts[name][text] = true
			}
			if name == "queries" {
				queries, _ := tree.MembersOf(inner)
				for _, entry := range queries.All() {
					operation, _ := tree.MembersOf(entry)
					for name := range operation.All() {
						operations[name] = true
					}
				}
			}
			collect(inner)
		}
	}
	for _, c := range loadCases(t) {
		root, err := tree.Parse([]byte(c.request()))
		if err != nil {
			t.Fatal(err)
		}
		op, _ := tree.Get(root, "op")
		text, _ := op.(string)
		texts[""][text] = true
		collect(root)
	}
	for _, covered := range []struct {
		typeName string
		names    map[string]bool
	}{
		{"DbRequest", texts[""]},
		{"BatchOp", operations},
		{"Filter", texts["op"]},
		{"SelectExpr", texts["op"]},
		{"SelectItem", texts["type"]},
		{"AggFunc", texts["func"]},
		{"Pagination", texts["mode"]},
		{"Temporal", texts["kind"]},
		{"EventMask", texts["events"]},
		{"ReplRequest", texts["variant"]},
		{"VisibilityWait", texts["mode"]},
		{"ReactiveEventField", texts["$event"]},
	} {
		typ := tables.Type(covered.typeName)
		if typ == nil || len(typ.Variants()) == 0 {
			t.Errorf("there is no enum %s", covered.typeName)
			continue
		}
		for _, variant := range typ.Variants() {
			if !covered.names[variant.Name] {
				t.Errorf("%s::%s has no case", covered.typeName, variant.Name)
			}
		}
	}
}

// notInTheForm are members that a named request writes in another way: the walk makes
// them, or a path has them in it.
var notInTheForm = []string{"output_slots", "scopes", "steps"}

// Every member of a request is set by a case, as far as its name tells.
func TestEveryMemberHasACase(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	var collect func(node any)
	collect = func(node any) {
		items, _ := tree.ItemsOf(node)
		for _, item := range items {
			collect(item)
		}
		members, _ := tree.MembersOf(node)
		for name, inner := range members.All() {
			named[name] = true
			collect(inner)
		}
	}
	for _, c := range loadCases(t) {
		root, err := tree.Parse([]byte(c.request()))
		if err != nil {
			t.Fatal(err)
		}
		collect(root)
	}
	seen := map[*schema.Type]bool{}
	var visit func(ref *schema.Ref)
	check := func(owner string, members schema.Members, isStruct bool) {
		for _, member := range members.All() {
			visit(member.Type)
			if isStruct && !named[member.Name] && !slices.Contains(notInTheForm, member.Name) {
				t.Errorf("%s.%s has no case", owner, member.Name)
			}
		}
	}
	visit = func(ref *schema.Ref) {
		for _, arg := range ref.Args {
			visit(arg)
		}
		typ := ref.Type
		if typ == nil || seen[typ] || typ.Kind == schema.KindRule {
			return
		}
		seen[typ] = true
		check(typ.Name, typ.Members, typ.Kind == schema.KindStruct)
		for _, variant := range typ.Variants() {
			check(typ.Name+"::"+variant.Name, variant.Members, variant.Shape == schema.ShapeStruct)
		}
	}
	root, err := tables.Ref("DbRequest")
	if err != nil {
		t.Fatal(err)
	}
	visit(root)
	if len(seen) < 150 {
		t.Errorf("a request reaches only %d types", len(seen))
	}
}

// The order of the members is that of the wire, whatever it is in the text.
func TestOrderOfMembers(t *testing.T) {
	const text = `{"op_id": "op-1", "table": "users", "repo": "main", "db": "db0", "op": "get_ddl_op_status"}`
	if got, want := encode(t, text, nil), numericVectors(t)["dbrequest-get-ddl-op-status"]; hex.EncodeToString(got) != want {
		t.Errorf("got %x, want %s", got, want)
	}
}
