package query_test

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/wire/vectors"
	"github.com/shamir-db/shamir-db-go/value"
)

// testCase is a request of the builders and the named form that it has to give.
//
// A name that named_vectors.json of the server repository has too stands for the same
// request there, and TestRowsOfTheSharedVectors compares the bytes. The others are marked
// `go:`.
type testCase struct {
	name    string
	request query.Request
	// want is the whole request; spaces do not count, the order of the members does.
	want string
	// refused says why the server takes no such request. The row is kept because the
	// TypeScript client gives it too.
	refused string
}

// refusedByServer marks a case that shows the form and not a use.
func refusedByServer(why string, c testCase) testCase {
	c.refused = why
	return c
}

// notBuilt are the rows of named_vectors.json in the scope of this package that its
// builders refuse or have no call for.
var notBuilt = map[string]string{
	"read the record id":                 "the server refuses every filter on the record id, so the builder does",
	"read field":                         "the operator `field` is another name of `eq`, which Eq writes",
	"read literal list":                  "a list is equal to nothing on the server, so the builder refuses it",
	"batch with sync indexes":            "without a transaction the option has no effect, so the builder refuses it",
	"batch with async indexes":           "without a transaction the option has no effect, so the builder refuses it",
	"read $query of everything":          "a whole result is equal to no value, so the builder refuses to compare with it",
	"read after a key":                   "it has five values for the one field of its order, so the server and the builder refuse it",
	"operation as it is written by hand": "it is no form of a builder",
	"read computed":                      "the server compares only lower, upper, trim and length of a field, so the builder takes no `mod`",
	"read $fn":                           noNow,
	"read $fn with arguments":            noNow,
	"read select function":               noNow,
	"call":                               noNow,
	"insert computed values":             noNow,
	"update to computed values":          noNow,
}

const noNow = "the server has no function `NOW`, which is `datetime/now`, so the builder refuses it"

// whole is a case of any request.
func whole(name string, request query.Request, want string) testCase {
	return testCase{name: name, request: request, want: want}
}

// batch is a case of `execute`; want is its batch.
func batch(name string, body query.Batch, want string) testCase {
	return whole(name, query.ExecuteRequest("app", body), `{"op": "execute", "query_version": 5, "db": "app", "batch": `+want+`}`)
}

// queries is a case of a batch without options; want are its operations.
func queries(name string, body query.Batch, want string) testCase {
	return batch(name, body, `{"id": 1, "queries": `+want+`}`)
}

// operation is a case of one operation; want is the entry of the batch.
func operation(name string, op query.Operation, want string) testCase {
	return queries(name, query.NewBatch().Add("a", op), `{"a": `+want+`}`)
}

// where is a case of a filter on the table `users`; want is the filter.
func where(name string, filter query.Filter, want string) testCase {
	return operation(name, query.From("users").Where(filter), `{"from": "users", "where": `+want+`}`)
}

func allCases() []testCase {
	var all []testCase
	for _, cases := range [][]testCase{
		filterCases(), literalCases(), expressionCases(), referenceCases(), selectionCases(), clauseCases(),
		changeCases(), storedCases(), structCases(), batchCases(), nestedCases(), subscriptionCases(), requestCases(),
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

func namedText(t testing.TB, request query.Request) string {
	t.Helper()
	text, err := request.Named()
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func lower(t testing.TB, request query.Request) *named.Request {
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
	rows = slices.DeleteFunc(rows, func(row vectors.Request) bool { return !row.OfQuery })
	cases := map[string]*named.Request{}
	for _, c := range allCases() {
		cases[c.name] = lower(t, c.request)
	}
	for _, wrong := range vectors.Compare(rows, cases, notBuilt, "read select an aggregate of the value null") {
		t.Error(wrong)
	}
	if len(rows) < 196 {
		t.Errorf("only %d rows were compared", len(rows))
	}
}

// ordered is a record whose fields keep this order: name, value, name, value.
func ordered(pairs ...any) value.Object {
	var record value.Object
	for i := 0; i < len(pairs); i += 2 {
		record = append(record, value.Member{Name: pairs[i].(string), Value: pairs[i+1]})
	}
	return record
}
