package named_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

// namedVectors is named_vectors.json: requests of the TypeScript client and the bytes it
// makes of them. A `request` row gives bytes, a `refused` row a place; a `reply` row waits
// for the part of this module that reads replies by names.
type namedVectors struct {
	// Dictionaries are {name: {repository: {incarnation: hex, fields: {id: name}}}}.
	Dictionaries map[string]map[string]struct {
		Incarnation string
		Fields      map[string]string
	}
	Vectors []namedVector
}

type namedVector struct {
	Name string
	Kind string
	// Named keeps its text: the order of the members numbers the operations.
	Named json.RawMessage
	Hex   string
	// Place may leave out the `$.` it begins with.
	Place string
	// Dictionary is `full` when it is left out.
	Dictionary string
}

func (vectors namedVectors) names(dictionary string) (named.Names, error) {
	if dictionary == "" {
		dictionary = "full"
	}
	repos, found := vectors.Dictionaries[dictionary]
	if !found {
		return nil, fmt.Errorf("there is no dictionary %q", dictionary)
	}
	names := named.Names{}
	for repo, entry := range repos {
		incarnation, err := hex.DecodeString(entry.Incarnation)
		if err != nil || len(incarnation) != 16 {
			return nil, fmt.Errorf("%q is no incarnation", entry.Incarnation)
		}
		fields := map[string]uint64{}
		for id, name := range entry.Fields {
			if fields[name], err = strconv.ParseUint(id, 10, 64); err != nil {
				return nil, err
			}
		}
		names[repo] = named.Dictionary{Incarnation: [16]byte(incarnation), IDs: fields}
	}
	return names, nil
}

// judge says what is wrong with a row.
func (vectors namedVectors) judge(row namedVector) error {
	switch {
	case row.Kind == "reply":
		return nil
	case row.Kind != "request" && row.Kind != "refused":
		return fmt.Errorf("a row of the kind %q is not judged", row.Kind)
	case len(row.Named) == 0:
		return errors.New("the row has no named form")
	}
	request, err := named.Parse(row.Named)
	if row.Kind == "refused" {
		if row.Place == "" {
			return errors.New("the row has no place")
		}
		var refused *named.Error
		if !errors.As(err, &refused) {
			return errors.New("accepted")
		}
		if strings.TrimPrefix(refused.Path, "$.") != strings.TrimPrefix(row.Place, "$.") {
			return fmt.Errorf("refused, but not at %s: %w", row.Place, err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	names, err := vectors.names(row.Dictionary)
	if err != nil {
		return err
	}
	encoded, err := request.Encode(names)
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(encoded.Body); got != row.Hex {
		return fmt.Errorf("%s is not %s", got, row.Hex)
	}
	return nil
}

// judgeAll wants every row right and a request among them.
func (vectors namedVectors) judgeAll() error {
	var wrong []error
	requests := 0
	for _, row := range vectors.Vectors {
		if err := vectors.judge(row); err != nil {
			wrong = append(wrong, fmt.Errorf("%s: %w", row.Name, err))
		}
		if row.Kind == "request" {
			requests++
		}
	}
	if len(wrong) == 0 && requests == 0 {
		return errors.New("no request was compared")
	}
	return errors.Join(wrong...)
}

// Without rows this compares nothing with the TypeScript client, and is skipped only
// until #2833 lands. CI runs it once more with its output shown. The first row turns the
// strict form on; the name then goes.
func TestNamedVectorsAreMissingUntil2833(t *testing.T) {
	content, err := os.ReadFile(namedVectorsPath)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("named_vectors.json is NOT THERE: no request of the TypeScript client was compared")
	}
	if err != nil {
		t.Fatal(err)
	}
	var vectors namedVectors
	if err := json.Unmarshal(content, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Vectors) == 0 {
		t.Skip("named_vectors.json is EMPTY: no request of the TypeScript client was compared")
	}
	if err := vectors.judgeAll(); err != nil {
		t.Error(err)
	}
}

// The runner itself: a right row, wrong ones, a refusal, a reply, and rows that compare
// nothing.
func TestRunnerOfTheNamedVectors(t *testing.T) {
	const text = `{"insert_into": "users", "values": [{"n": 7}]}`
	names := named.Names{"main": {Incarnation: filled(7), IDs: map[string]uint64{"n": 1}}}
	body := hex.EncodeToString(encode(t, entryOf(text), names))
	// The shared vector is this very operation.
	if operation := numericVectors(t)["insertop-records-idmsgpack"]; operation == "" || !strings.Contains(body, operation) {
		t.Errorf("%s has not the operation %s", body, operation)
	}
	content := `{
		"dictionaries": {"full": {"main": {"incarnation": "07070707070707070707070707070707", "fields": {"1": "n"}}}},
		"vectors": [
			{"name": "right", "kind": "request", "named": ` + entryOf(text) + `, "hex": "` + body + `"},
			{"name": "refused", "kind": "refused", "named": {"op": "tx_rollback", "db": "app"}, "place": "tx_handle"},
			{"name": "refused with its root", "kind": "refused", "named": {"op": "tx_rollback", "db": "app"}, "place": "$.tx_handle"},
			{"name": "reply", "kind": "reply", "named": {}, "hex": "00"},
			{"name": "wrong kind", "kind": "requests", "named": ` + entryOf(text) + `, "hex": "` + body + `"},
			{"name": "wrong row", "kind": "request", "hex": "` + body + `"},
			{"name": "wrong row of a refusal", "kind": "refused", "named": {"op": "tx_rollback", "db": "app"}},
			{"name": "wrong bytes", "kind": "request", "named": ` + entryOf(text) + `, "hex": "00"},
			{"name": "wrong form", "kind": "request", "named": {}, "hex": "00"},
			{"name": "wrong dictionary", "kind": "request", "named": ` + entryOf(text) + `, "hex": "` + body + `", "dictionary": "none"},
			{"name": "wrong place", "kind": "refused", "named": {"op": "tx_rollback", "db": "app"}, "place": "db"},
			{"name": "wrong refusal", "kind": "refused", "named": {"op": "ping"}, "place": "op"}
		]
	}`
	var vectors namedVectors
	if err := json.Unmarshal([]byte(content), &vectors); err != nil {
		t.Fatal(err)
	}
	for _, row := range vectors.Vectors {
		if err := vectors.judge(row); (err != nil) != strings.HasPrefix(row.Name, "wrong") {
			t.Errorf("%s: got %v", row.Name, err)
		}
	}
	right := vectors
	right.Vectors = vectors.Vectors[:4]
	if err := right.judgeAll(); err != nil {
		t.Error(err)
	}
	if err := vectors.judgeAll(); err == nil || !strings.Contains(err.Error(), "wrong bytes") {
		t.Errorf("wrong rows: got %v", err)
	}
	for _, rows := range [][]namedVector{nil, vectors.Vectors[3:4], vectors.Vectors[1:3]} {
		right.Vectors = rows
		if err := right.judgeAll(); err == nil {
			t.Errorf("%d rows without a request were enough", len(rows))
		}
	}
}

// A whole request of the wire dictionary: a renamed column, and an order by it.
func TestWorkedRequest(t *testing.T) {
	const text = `{
		"op": "execute",
		"query_version": 5,
		"db": "d",
		"batch": {
			"id": 1,
			"return_all": true,
			"queries": {
				"places": {
					"from": "t",
					"select": {"items": [{"type": "field", "path": ["address", "city"], "alias": "place"}]},
					"where": {"op": "eq", "field": ["active"], "value": true},
					"order_by": {"items": [{"field": ["place"], "direction": "desc"}]}
				}
			}
		}
	}`
	wanted := parse(t, text).Wanted()
	isPlace := func(field named.WantedField) bool { return field.Name == "place" }
	if len(wanted) != 1 || slices.ContainsFunc(wanted[0].Fields, isPlace) {
		t.Errorf("a label is no field: %+v", wanted)
	}
	var incarnation [16]byte
	for i := range incarnation {
		incarnation[i] = byte(i)
	}
	names := named.Names{"main": {Incarnation: incarnation, IDs: map[string]uint64{"address": 17, "city": 300, "active": 9}}}
	want := numericVectors(t)["worked-select-address-city-place-order-slot"]
	if got := hex.EncodeToString(encode(t, text, names)); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Whatever a text holds, reading and writing it ends in bytes or in a refusal, and a
// request made of Go values ends in the same.
func FuzzRequest(f *testing.F) {
	for _, c := range loadCases(f) {
		f.Add([]byte(c.request()))
	}
	for _, seed := range []string{
		`{"op": "execute", "batch": {"queries": {"a": {"$fn": {"$set": 1}}}}}`,
		entryOf(`{"from": "t", "where": {"op": "eq", "field": [], "value": {"$query": "a", "path": "[].a[1]"}}}`),
		entryOf(`{"from": "t", "group_by": {"fields": [["a"], ["a"]]}, "select": {"items": [{"type": "all"}]}}`),
		entryOf(`{"batch": {"id": 1, "queries": {"a": {"for_each": {"queries": null}}}}}`),
		entryOf(`{"insert_into": ["second", "t"], "values": [{"$map": {"name": {"$ref": ["age"]}}}]}`),
	} {
		f.Add([]byte(seed))
	}
	names := dictionaries()
	f.Fuzz(func(t *testing.T, text []byte) {
		request, err := named.Parse(text)
		if err != nil {
			checkFuzzRefusal(t, err)
			return
		}
		encoded, err := request.Encode(names)
		if err != nil {
			checkFuzzRefusal(t, err)
			return
		}
		again, err := request.Encode(names)
		if err != nil || !bytes.Equal(again.Body, encoded.Body) {
			t.Fatalf("a second time: %x, %v, not %x", again.Body, err, encoded.Body)
		}
		// Unknown names of a read share one id, so two of them may contradict each other.
		if _, err := wire.DecodeRequest(encoded.Body); err != nil && haveAll(names, request.Wanted()) {
			t.Fatalf("the server refuses %x: %v", encoded.Body, err)
		}
		root, err := goTree(string(text))
		if err != nil {
			t.Fatalf("a request without its Go values: %v", err)
		}
		made, err := named.New(root)
		if err != nil {
			t.Fatalf("of Go values: %v", err)
		}
		if again, err = made.Encode(names); err != nil || !bytes.Equal(again.Body, encoded.Body) {
			t.Fatalf("of Go values: %x, %v, not %x", again.Body, err, encoded.Body)
		}
	})
}

// haveAll reports whether every name that a request wants has an id.
func haveAll(names named.Names, wanted named.Wanted) bool {
	for _, repo := range wanted {
		for _, field := range repo.Fields {
			if names[repo.Repo].IDs[field.Name] == 0 {
				return false
			}
		}
	}
	return true
}

func checkFuzzRefusal(t *testing.T, err error) {
	t.Helper()
	var refused *named.Error
	if !errors.As(err, &refused) || refused.Kind == named.KindInternal || refused.Kind == 0 || !strings.HasPrefix(refused.Path, "$") {
		t.Fatalf("no refusal: %v", err)
	}
}
