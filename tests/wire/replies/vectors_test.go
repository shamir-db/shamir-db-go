// Package replies_test covers the reply half of the named form: package naming.
package replies_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

const (
	contract         = "../../../testdata/contract/"
	namedVectorsPath = contract + "docs/guide-docs/client-server-protocol-spec/named_vectors.json"
	// ownVectorsPath are the `reply` rows of that file and the requests they answer. The
	// contract copy gets the file with #2833; this one goes then.
	ownVectorsPath = "testdata/named_replies.json"
)

// corpus is named_vectors.json: the bytes of a reply and what the TypeScript client gives
// its caller for them. What it throws has the members of the error.
type corpus struct {
	Dictionaries map[string]map[string]struct{ Fields map[string]string }
	Vectors      []row
}

type row struct {
	Name, Kind, Hex string
	// Dictionary is `full` when it is left out.
	Dictionary string
	// Request is the name of the request that a reply answers.
	Request string
	Named   json.RawMessage
}

func readCorpus(t testing.TB) *corpus {
	t.Helper()
	content, err := os.ReadFile(namedVectorsPath)
	if errors.Is(err, fs.ErrNotExist) {
		content, err = os.ReadFile(ownVectorsPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	vectors := &corpus{}
	if err := json.Unmarshal(content, vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

func (c *corpus) replies() []row {
	return slices.DeleteFunc(slices.Clone(c.Vectors), func(r row) bool { return r.Kind != "reply" })
}

func (c *corpus) names(dictionary string) (names, error) {
	if dictionary == "" {
		dictionary = "full"
	}
	repos, found := c.Dictionaries[dictionary]
	if !found {
		return nil, fmt.Errorf("there is no dictionary %q", dictionary)
	}
	all := names{}
	for repo, entry := range repos {
		all[repo] = map[uint64]string{}
		for text, name := range entry.Fields {
			id, err := strconv.ParseUint(text, 10, 64)
			if err != nil {
				return nil, err
			}
			all[repo][id] = name
		}
	}
	return all, nil
}

// plan makes the plan of the request that a row answers, and gives the bytes of the reply.
func (c *corpus) plan(r row) (*naming.Plan, names, []byte, error) {
	at := slices.IndexFunc(c.Vectors, func(other row) bool { return other.Kind == "request" && other.Name == r.Request })
	if at < 0 {
		return nil, nil, nil, fmt.Errorf("there is no request %q", r.Request)
	}
	names, err := c.names(r.Dictionary)
	if err != nil {
		return nil, nil, nil, err
	}
	plan, err := planOf(string(c.Vectors[at].Named), names.ids())
	if err != nil {
		return nil, nil, nil, err
	}
	body, err := hex.DecodeString(r.Hex)
	if err != nil || len(body) == 0 {
		return nil, nil, nil, errors.New("the row has no bytes")
	}
	return plan, names, body, nil
}

// judge says what is wrong with a row.
func (c *corpus) judge(r row) error {
	plan, names, body, err := c.plan(r)
	if err != nil {
		return err
	}
	opened, err := plan.Open(body)
	if err != nil {
		return err
	}
	text, err := textOf(opened, names)
	if err != nil {
		return err
	}
	given, err := tree([]byte(text))
	if err != nil {
		return err
	}
	expected, err := tree(r.Named)
	if err != nil {
		return err
	}
	there, _ := expected.(map[string]any)
	if there["kind"] == "error" || there["kind"] == "as_of_visibility_timeout" {
		return wrong(ofRefusals(there, given.(map[string]any)))
	}
	if err := wrong(comparison{}.difference(expected, given, "$")); err != nil {
		return err
	}
	// The form for a Go program says the same.
	reply, err := opened.Named(names, naming.Values, true)
	if err != nil {
		return err
	}
	members, _ := written(reply.Members).(map[string]any)
	members["kind"] = reply.Kind
	return wrong(comparison{values: true}.difference(expected, members, "values"))
}

func wrong(difference string) error {
	if difference == "" {
		return nil
	}
	return errors.New(difference)
}

// written gives values for a Go program the form of a JSON tree.
func written(v any) any {
	switch v := v.(type) {
	case []naming.Record:
		out := make([]any, len(v))
		for i, record := range v {
			out[i] = written(record)
		}
		return out
	case naming.Record:
		if v.Fields == nil {
			return written(v.Value)
		}
		fields, _ := written(v.Fields).(map[string]any)
		if _, own := fields["_id"]; !own && v.ID != "" {
			fields["_id"] = v.ID
		}
		return fields
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, member := range v {
			out[name] = written(member)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = written(item)
		}
		return out
	case []byte:
		return map[string]any{"$bin": base64.RawURLEncoding.EncodeToString(v)}
	case int64, uint64:
		return json.Number(fmt.Sprint(v))
	case float64:
		return map[string]any{"$f64": strconv.FormatFloat(v, 'g', -1, 64)}
	}
	return v
}

// onlyThere are members that only TypeScript has: it keeps them for its own use, or repeats
// what the request says. onlyHere is one that takes the place of one of them.
var onlyThere = []string{"variant", "typedReply", "0", "1", "2", "3"}

const onlyHere = "incarnation"

// comparison finds the first place where a reply is not what was expected.
type comparison struct {
	// exact: nothing is passed over.
	exact bool
	// values: a map of the user has no mark.
	values bool
}

func (c comparison) difference(expected, given any, at string) string {
	if !c.exact && strings.HasSuffix(at, "].default") && strings.Contains(at, ".schema[") {
		// The TypeScript client gives an expression there as its codec has read it.
		return ""
	}
	if there, ok := numberOf(expected); ok {
		if here, ok := numberOf(given); ok {
			if there != here {
				return fmt.Sprintf("%s: %s is not %s", at, here, there)
			}
			return ""
		}
	}
	same := false
	switch expected := expected.(type) {
	case []any:
		given, isList := given.([]any)
		if isList && len(given) == len(expected) {
			for i := range expected {
				if found := c.difference(expected[i], given[i], fmt.Sprintf("%s[%d]", at, i)); found != "" {
					return found
				}
			}
			return ""
		}
	case map[string]any:
		if inner, marked := expected["$map"]; marked && c.values {
			return c.difference(inner, given, at)
		}
		if given, isObject := given.(map[string]any); isObject {
			return c.members(expected, given, at)
		}
	case json.Number:
		// Inside of a reply the TypeScript client leaves the code of a fault a number.
		if label, isText := given.(string); isText && !c.exact && strings.HasSuffix(at, ".code") {
			same = labelOf(expected) == label
		}
	default:
		same = expected == given
	}
	if same {
		return ""
	}
	return fmt.Sprintf("%s: %v is not %v", at, given, expected)
}

func (c comparison) members(expected, given map[string]any, at string) string {
	for _, name := range sorted(expected) {
		inner, there := given[name]
		if !there {
			if !c.exact && slices.Contains(onlyThere, name) {
				continue
			}
			return at + "." + name + " is missing"
		}
		if found := c.difference(expected[name], inner, at+"."+name); found != "" {
			return found
		}
	}
	for _, name := range sorted(given) {
		if _, there := expected[name]; !there && (c.exact || name != onlyHere) {
			return at + "." + name + " is more than expected"
		}
	}
	return ""
}

func sorted(members map[string]any) []string {
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// numberOf is a number by its value: the text of JavaScript does not say whether it was a
// float.
func numberOf(v any) (text string, ok bool) {
	switch v := v.(type) {
	case json.Number:
		return byValue(string(v)), true
	case map[string]any:
		for name, inner := range v {
			text, isText := inner.(string)
			if len(v) != 1 || !isText {
				return "", false
			}
			switch name {
			case "$i64", "$u64", "$big":
				return text, true
			case "$f64":
				return byValue(text), true
			}
		}
	}
	return "", false
}

func byValue(text string) string {
	if !strings.ContainsAny(text, ".eEIN") {
		return text
	}
	number, err := strconv.ParseFloat(text, 64)
	switch {
	case err != nil:
		return text
	case number == math.Trunc(number):
		return strconv.FormatFloat(number, 'f', 0, 64)
	}
	return strconv.FormatFloat(number, 'g', -1, 64)
}

func labelOf(code json.Number) string {
	number, err := strconv.ParseUint(string(code), 10, 64)
	var fault *wire.FaultError
	if err != nil || !errors.As(wire.InterpretFault(msgpack.Map{{Key: uint64(0), Value: number}}), &fault) {
		return ""
	}
	return fault.Label
}

// ofRefusals says where a refusal is told otherwise than the TypeScript client throws it.
func ofRefusals(expected, given map[string]any) string {
	for _, name := range []string{"outcome", "retryable", "fault"} {
		if _, there := given[name]; !there && expected["kind"] == "error" {
			return "$." + name + " is missing"
		}
	}
	for _, name := range sorted(expected) {
		switch value := expected[name]; name {
		case "message":
			// The refused fields follow the words there.
			there, _ := value.(string)
			if here, _ := given[name].(string); here == "" || !strings.HasPrefix(there, here) {
				return fmt.Sprintf("$.message: %q is not %q", here, there)
			}
		case "faults":
			if found := ofFields(value, given["details"]); found != "" {
				return found
			}
		default:
			if found := (comparison{}).difference(value, given[name], "$."+name); found != "" {
				return found
			}
		}
	}
	return ""
}

// ofFields: `faults` of TypeScript have ids in `path` and the names in `fields`.
func ofFields(faults, details any) string {
	there, _ := faults.([]any)
	here, _ := details.([]any)
	if len(there) != len(here) {
		return fmt.Sprintf("$.details has %d fields, not %d", len(here), len(there))
	}
	for i := range there {
		expected, _ := there[i].(map[string]any)
		given, _ := here[i].(map[string]any)
		if expected["code"] != given["code"] || !reflect.DeepEqual(expected["fields"], given["path"]) {
			return fmt.Sprintf("$.details[%d]: %v is not %v", i, given, expected)
		}
	}
	return ""
}

func TestNamedVectorsOfReplies(t *testing.T) {
	vectors := readCorpus(t)
	replies := vectors.replies()
	for _, r := range replies {
		if err := vectors.judge(r); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
	}
	if len(replies) < 168 {
		t.Errorf("only %d replies were compared", len(replies))
	}
}

// The runner itself: right rows, and wrong ones that it has to find.
func TestRunnerOfTheReplies(t *testing.T) {
	vectors := &corpus{}
	if err := json.Unmarshal([]byte(`{
		"dictionaries": {"full": {"main": {"fields": {"1": "n", "2": "m"}}}},
		"vectors": [{"name": "reads", "kind": "request", "named": `+batchOf(`{"a": {"from": "t"}, "b": {"from": "t"}}`)+`}]
	}`), vectors); err != nil {
		t.Fatal(err)
	}
	// {22: {0: h'{1: 5}'}} and {14: {0: 6, 10: [{0: 87, 2: 0, 3: [2]}]}}.
	record := "8103810084000101810081019181168100c40581c401010502919100" + "0405"
	fault := "810e8200060a918300570200039102"
	records := func(records string) string {
		return `{"kind": "batch", "response": {"id": {"$i64": "1"}, "results": {"a": {"records": ` + records +
			`}}, "execution_plan": [["a"]], "execution_time_us": 5}}`
	}
	refused := func(message, fields string) string {
		return `{"kind": "error", "code": "validation", "message": "` + message +
			`", "faults": [{"code": "type_mismatch", "repo": 0, "path": [2], "fields": ` + fields + `}]}`
	}
	const words = "Validation failed: type_mismatch path=[2]"
	for _, test := range []struct{ request, hex, named, wrong string }{
		{"reads", record, records(`[{"n": 5}]`), ""},
		{"reads", record, records(`[{"n": {"$i64": "5"}}]`), ""},
		{"reads", record, records(`[]`), "$.response.results.a.records: "},
		{"reads", record, records(`[{"n": 6}]`), "$.response.results.a.records[0].n: "},
		{"reads", record, records(`[{"n": 5, "m": 1}]`), "$.response.results.a.records[0].m is missing"},
		{"reads", record, records(`[{}]`), "$.response.results.a.records[0].n is more"},
		{"reads", fault, refused(words, `["m"]`), ""},
		{"reads", fault, refused(words, `["n"]`), "$.details[0]"},
		{"reads", fault, refused("Invalid request", `["m"]`), "$.message"},
		// A reply without its request cannot be named, and is not let through.
		{"none", record, records(`[{"n": 5}]`), "there is no request"},
		{"reads", "", records(`[{"n": 5}]`), "the row has no bytes"},
	} {
		err := vectors.judge(row{Kind: "reply", Request: test.request, Hex: test.hex, Named: json.RawMessage(test.named)})
		if test.wrong == "" && err != nil || test.wrong != "" && (err == nil || !strings.HasPrefix(err.Error(), test.wrong)) {
			t.Errorf("%s: got %v, want %q", test.named, err, test.wrong)
		}
	}
}
