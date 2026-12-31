package shamir_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

const namedReplyVectors = "testdata/contract/docs/guide-docs/client-server-protocol-spec/named_vectors.json"

type namedReplyCorpus struct {
	Vectors []namedReplyVector
}

type namedReplyVector struct {
	Name, Kind, Request string
	Named               json.RawMessage
}

func readNamedReplyCorpus(t *testing.T) []namedReplyVector {
	t.Helper()
	text, err := os.ReadFile(namedReplyVectors)
	if err != nil {
		t.Fatal(err)
	}
	var corpus namedReplyCorpus
	if err := json.Unmarshal(text, &corpus); err != nil {
		t.Fatal(err)
	}
	return corpus.Vectors
}

func namedReplyRequests(t *testing.T, vectors []namedReplyVector) map[string]shamir.Request {
	t.Helper()
	requests := make(map[string]shamir.Request)
	for _, row := range vectors {
		if row.Kind != "request" {
			continue
		}
		if _, exists := requests[row.Name]; exists {
			t.Fatalf("duplicate shared request %q", row.Name)
		}
		requests[row.Name] = shamir.NamedJSON(row.Named)
	}
	return requests
}

// namedValue gives a shared JSON reply the exact Go values ParseNamedReply returns.
func namedValue(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var node any
	if err := decoder.Decode(&node); err != nil {
		t.Fatal(err)
	}
	got, err := exactNamedValue(node)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func exactNamedValue(node any) (any, error) {
	switch node := node.(type) {
	case json.Number:
		if node.String() == "-0" {
			return math.Copysign(0, -1), nil
		}
		if number, err := strconv.ParseInt(node.String(), 10, 64); err == nil {
			return number, nil
		}
		if number, err := strconv.ParseUint(node.String(), 10, 64); err == nil {
			return number, nil
		}
		number, err := strconv.ParseFloat(node.String(), 64)
		return number, err
	case []any:
		items := make([]any, len(node))
		for i, item := range node {
			converted, err := exactNamedValue(item)
			if err != nil {
				return nil, err
			}
			items[i] = converted
		}
		return items, nil
	case map[string]any:
		if len(node) == 1 {
			for tag, raw := range node {
				text, isText := raw.(string)
				if isText {
					switch tag {
					case "$i64":
						return strconv.ParseInt(text, 10, 64)
					case "$u64":
						return strconv.ParseUint(text, 10, 64)
					case "$big":
						integer, ok := new(big.Int).SetString(text, 10)
						if !ok {
							return nil, errors.New("invalid $big value in shared vector")
						}
						return *integer, nil
					case "$dec":
						return value.Decimal(text), nil
					case "$bin":
						return base64.RawURLEncoding.DecodeString(text)
					case "$f64":
						switch text {
						case "NaN":
							return math.NaN(), nil
						case "Infinity":
							return math.Inf(1), nil
						case "-Infinity":
							return math.Inf(-1), nil
						default:
							return strconv.ParseFloat(text, 64)
						}
					}
				}
				switch tag {
				case "$map":
					members, ok := raw.(map[string]any)
					if !ok {
						return nil, errors.New("invalid $map value in shared vector")
					}
					out := make(map[string]any, len(members))
					for name, item := range members {
						converted, err := exactNamedValue(item)
						if err != nil {
							return nil, err
						}
						out[name] = converted
					}
					return out, nil
				case "$set":
					items, ok := raw.([]any)
					if !ok {
						return nil, errors.New("invalid $set value in shared vector")
					}
					set := make([]any, len(items))
					for i, item := range items {
						converted, err := exactNamedValue(item)
						if err != nil {
							return nil, err
						}
						set[i] = converted
					}
					return set, nil
				}
			}
		}
		members := make(map[string]any, len(node))
		for name, raw := range node {
			converted, err := exactNamedValue(raw)
			if err != nil {
				return nil, err
			}
			members[name] = converted
		}
		return members, nil
	default:
		return node, nil
	}
}

func equalNamedValue(left, right any) bool {
	switch left := left.(type) {
	case float64:
		other, ok := right.(float64)
		return ok && (left == other || math.IsNaN(left) && math.IsNaN(other))
	case []any:
		other, ok := right.([]any)
		if !ok || len(left) != len(other) {
			return false
		}
		for i := range left {
			if !equalNamedValue(left[i], other[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		other, ok := right.(map[string]any)
		if !ok || len(left) != len(other) {
			return false
		}
		for name, value := range left {
			otherValue, exists := other[name]
			if !exists || !equalNamedValue(value, otherValue) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(left, right)
	}
}

// Every shared reply row is parsed through the public API with the public request it answers.
func TestParseNamedReplySharedRows(t *testing.T) {
	vectors := readNamedReplyCorpus(t)
	requests := namedReplyRequests(t, vectors)
	replies := 0
	for _, row := range vectors {
		if row.Kind != "reply" {
			continue
		}
		replies++
		t.Run(row.Name, func(t *testing.T) {
			request, ok := requests[row.Request]
			if !ok {
				t.Fatalf("shared reply has no request row %q", row.Request)
			}
			var expected map[string]any
			if err := json.Unmarshal(row.Named, &expected); err != nil {
				t.Fatal(err)
			}
			kind, _ := expected["kind"].(string)
			if kind != "error" && kind != "as_of_visibility_timeout" {
				wrongRequest := shamir.NamedJSON(`{"op":"ping"}`)
				if row.Request == "ping" {
					wrongRequest = shamir.NamedJSON(`{"op":"status"}`)
				}
				if wrong, wrongErr := shamir.ParseNamedReply(row.Named, wrongRequest); wrong != nil || !errors.Is(wrongErr, shamir.ErrProtocol) {
					t.Errorf("reply accepted for unrelated request: %+v, %v", wrong, wrongErr)
				}
			}
			got, err := shamir.ParseNamedReply(row.Named, request)
			if kind == "error" || kind == "as_of_visibility_timeout" {
				if got != nil {
					t.Fatalf("refusal returned a reply: %+v", got)
				}
				var failure *shamir.Error
				if !errors.As(err, &failure) {
					t.Fatalf("refusal error = %T %v", err, err)
				}
				code, _ := expected["code"].(string)
				if failure.Code != shamir.Code(code) || !errors.Is(err, shamir.Code(code)) {
					t.Errorf("code = %q, want %q and errors.Is", failure.Code, code)
				}
				if message, ok := expected["message"].(string); ok && failure.Message != message {
					t.Errorf("message = %q, want %q", failure.Message, message)
				}
				if outcome, ok := expected["outcome"].(string); ok {
					want := map[string]shamir.Outcome{"not_applied": shamir.NotApplied, "applied": shamir.Applied, "unknown": shamir.OutcomeUnknown}[outcome]
					if failure.Outcome != want {
						t.Errorf("outcome = %v, want %q", failure.Outcome, outcome)
					}
				}
				if retryable, ok := expected["retryable"].(bool); ok && failure.Retryable != retryable {
					t.Errorf("retryable = %t, want %t", failure.Retryable, retryable)
				}
				if row.Name == "reply that refuses a field" {
					want := &shamir.Fault{Code: shamir.Code("missing_required"), Path: []string{"address", "city"}, PathIDs: []uint64{4, 3}}
					if failure.Fault == nil || len(failure.Fault.Faults) != 1 || !reflect.DeepEqual(failure.Fault.Faults[0], *want) {
						t.Errorf("parsed shared fault = %#v, want nested %#v", failure.Fault, want)
					}
				}
				if row.Name == "reply that refuses two fields" {
					wantFaults := []shamir.Fault{
						{Code: shamir.Code("type_mismatch"), Path: []string{"age"}, PathIDs: []uint64{3}},
						{Code: shamir.Code("too_long"), Path: []string{"address", "city"}, PathIDs: []uint64{5, 300}},
					}
					if failure.Fault == nil || !reflect.DeepEqual(failure.Fault.Faults, wantFaults) {
						t.Errorf("parsed shared faults = %#v, want %#v", failure.Fault, wantFaults)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseNamedReply: %v", err)
			}
			if got == nil || got.Kind != kind {
				t.Fatalf("reply = %+v, want kind %q", got, kind)
			}
			want := namedValue(t, row.Named).(map[string]any)
			delete(want, "kind")
			if !equalNamedValue(want, got.Members) {
				t.Errorf("Members = %#v, want exact values %#v", got.Members, want)
			}
			if row.Name == "dbresponse-batch-result-members" {
				result := got.Results.Get("a")
				if result == nil {
					t.Fatal("parsed shared result a is missing")
				}
				if !reflect.DeepEqual(result.Versions, []uint64{4}) {
					t.Errorf("parsed shared versions = %#v, want [4]", result.Versions)
				}
				wantCorrupt := []shamir.CorruptRecord{{Table: "t", ID: mustRecordID(t, "8C2kCzsB2fJy9MiZos1mS")}}
				if !reflect.DeepEqual(result.Corrupt, wantCorrupt) {
					t.Errorf("parsed shared corrupt records = %#v, want %#v", result.Corrupt, wantCorrupt)
				}
				if _, err := shamir.Decode[[]map[string]any](result); err == nil {
					t.Error("Decode accepted the parsed shared result with a corrupt record")
				}
			}
		})
	}
	if replies != 181 {
		t.Errorf("parsed %d shared reply rows, want 181", replies)
	}
}

func mustRecordID(t *testing.T, text string) value.RecordID {
	t.Helper()
	id, err := value.ParseRecordID(text)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestParseNamedReplyDecodeAndRefusal(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"people":{"from":"users"}}}}`)
	reply, err := shamir.ParseNamedReply([]byte(`{"kind":"batch","response":{"id":1,"results":{"people":{"records":[{"name":"Ada","age":38}]}},"execution_plan":[],"execution_time_us":0}}`), request)
	if err != nil {
		t.Fatal(err)
	}
	type person struct {
		Name string `shamir:"name"`
		Age  int64  `shamir:"age"`
	}
	people, err := shamir.Decode[[]person](reply.Results.Get("people"))
	if err != nil || !reflect.DeepEqual(people, []person{{Name: "Ada", Age: 38}}) {
		t.Fatalf("Decode = %#v, %v", people, err)
	}

	empty, err := shamir.ParseNamedReply([]byte(`{"kind":"batch","response":{"id":1,"results":{"people":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shamir.Decode[person](empty.Results.Get("people")); !errors.Is(err, shamir.ErrNotFound) {
		t.Errorf("empty Fetch-like result error = %v, want ErrNotFound", err)
	}

	refused, err := shamir.ParseNamedReply([]byte(`{"kind":"error","code":"not_found","message":"No record","outcome":"not_applied","retryable":false}`), request)
	var failure *shamir.Error
	if refused != nil || !errors.As(err, &failure) || !errors.Is(err, shamir.ErrNotFound) {
		t.Fatalf("refusal = %+v, %v", refused, err)
	}
	if failure.Outcome != shamir.NotApplied || failure.Retryable {
		t.Errorf("refusal outcome/retryable = %v/%t", failure.Outcome, failure.Retryable)
	}
}

func TestParseNamedReplyDecodeExactTaggedValues(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"values":{"from":"users"}}}}`)
	text := []byte(`{"kind":"batch","response":{"id":1,"results":{"values":{"records":[{"whole":{"$f64":"5"},"empty_bytes":{"$bin":""},"signed_small":{"$i64":"5"},"unsigned_small":{"$u64":"5"},"big_small":{"$big":"5"},"wide_signed":{"$i64":"-9007199254740993"},"wide_unsigned":{"$u64":"18446744073709551615"}}]}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err := shamir.ParseNamedReply(text, request)
	if err != nil {
		t.Fatal(err)
	}
	type exactValues struct {
		Whole         float64 `shamir:"whole"`
		EmptyBytes    []byte  `shamir:"empty_bytes"`
		SignedSmall   int64   `shamir:"signed_small"`
		UnsignedSmall uint64  `shamir:"unsigned_small"`
		WideSigned    int64   `shamir:"wide_signed"`
		WideUnsigned  uint64  `shamir:"wide_unsigned"`
	}
	got, err := shamir.Decode[exactValues](reply.Results.Get("values"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Whole != 5 || got.EmptyBytes == nil || len(got.EmptyBytes) != 0 || got.SignedSmall != 5 || got.UnsignedSmall != 5 || got.WideSigned != -9007199254740993 || got.WideUnsigned != math.MaxUint64 {
		t.Errorf("Decode exact tagged values = %#v", got)
	}
	fields := reply.Results.Get("values").Rows[0].Fields
	if bigValue, ok := fields["big_small"].(big.Int); !ok || bigValue.Cmp(big.NewInt(5)) != 0 {
		t.Errorf("$big value = %#v, want exact big.Int(5)", fields["big_small"])
	}
	if _, ok := fields["signed_small"].(int64); !ok {
		t.Errorf("$i64 value type = %T, want int64", fields["signed_small"])
	}
	if _, ok := fields["unsigned_small"].(uint64); !ok {
		t.Errorf("$u64 value type = %T, want uint64", fields["unsigned_small"])
	}
}

func TestParseNamedReplyRetainsSchemaExpressionDefaults(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"schema":{"get_table_schema":"users"}}}}`)
	text := []byte(`{"kind":"batch","response":{"id":1,"results":{"schema":{"records":[{"schema":[{"path":["fn"],"type":"any","default":{"$fn":{"name":"math/abs","args":[]}}},{"path":["ref"],"type":"any","default":{"$ref":["age"]}},{"path":["expr"],"type":"any","default":{"$expr":{"op":"add","args":[1,2]}}},{"path":["cond"],"type":"any","default":{"$cond":{"if":{"op":"eq","field":["age"],"value":18},"then":"adult","else":null}}}]}]}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err := shamir.ParseNamedReply(text, request)
	if err != nil {
		t.Fatal(err)
	}
	result := reply.Results.Get("schema")
	if result == nil || result.Receipt == nil {
		t.Fatalf("schema result = %#v, want a receipt", result)
	}
	rules, ok := result.Receipt["schema"].([]any)
	if !ok || len(rules) != 4 {
		t.Fatalf("schema rules = %#v, want four rules", result.Receipt["schema"])
	}
	for i, tag := range []string{"$fn", "$ref", "$expr", "$cond"} {
		rule, ok := rules[i].(map[string]any)
		if !ok {
			t.Fatalf("schema rule %d = %#v, want object", i, rules[i])
		}
		defaultValue, ok := rule["default"].(map[string]any)
		if !ok || len(defaultValue) != 1 {
			t.Errorf("schema rule %d default = %#v, want retained %s expression", i, rule["default"], tag)
			continue
		}
		if _, ok := defaultValue[tag]; !ok {
			t.Errorf("schema rule %d default = %#v, want retained %s expression", i, defaultValue, tag)
		}
	}
}

func TestParseNamedReplyRejectsMalformedValueTags(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"ping"}`)
	for _, text := range []string{
		`{"kind":"pong","extra":{"$i64":"9223372036854775808"}}`,
		`{"kind":"pong","extra":{"$u64":"-1"}}`,
		`{"kind":"pong","extra":{"$big":"01"}}`,
		`{"kind":"pong","extra":{"$f64":"not-a-float"}}`,
		`{"kind":"pong","extra":{"$bin":"AQ=="}}`,
		`{"kind":"pong","extra":{"$map":5}}`,
		`{"kind":"pong","extra":{"$unknown":"value"}}`,
	} {
		t.Run(text, func(t *testing.T) {
			if reply, err := shamir.ParseNamedReply([]byte(text), request); reply != nil || !errors.Is(err, shamir.ErrProtocol) {
				t.Errorf("ParseNamedReply = %+v, %v; want protocol error", reply, err)
			}
		})
	}
}

func TestParseNamedReplyRefusalOutcomeAndRetryability(t *testing.T) {
	insert := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"insert_into":"users","values":[{"name":"Ada","age":37}]}}}}`)
	readAsOf := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users","temporal":{"kind":"as_of","at":{"version":{"$i64":"9007199254740993"}}}}}}}`)
	cancelAndRead := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"cancel":{"cancel_request":77},"users":{"from":"users"}}}}`)

	cases := []struct {
		name      string
		request   shamir.Request
		reply     string
		outcome   shamir.Outcome
		retryable bool
	}{
		{"single insert validation", insert, `{"kind":"error","code":"validation"}`, shamir.OutcomeUnknown, false},
		{"single insert unique refusal", insert, `{"kind":"error","code":"unique_violation"}`, shamir.OutcomeUnknown, false},
		{"read refusal", readAsOf, `{"kind":"error","code":"internal"}`, shamir.OutcomeUnknown, false},
		{"unknown code on write", insert, `{"kind":"error","code":"unknown_fault(999)"}`, shamir.OutcomeUnknown, false},
		{"explicit retryable not-applied outcome", cancelAndRead, `{"kind":"error","code":"lock_timeout","outcome":"not_applied","retryable":true}`, shamir.NotApplied, true},
		{"visibility timeout", readAsOf, `{"kind":"as_of_visibility_timeout","code":"internal","requested":9,"visible_through":7,"blocking_version":8}`, shamir.OutcomeUnknown, false},
		{"explicit outcome", readAsOf, `{"kind":"error","code":"internal","outcome":"applied"}`, shamir.Applied, false},
		{"unknown outcome word", readAsOf, `{"kind":"error","code":"internal","outcome":"later","retryable":true}`, shamir.OutcomeUnknown, false},
		{"not applied without retryable", readAsOf, `{"kind":"error","code":"internal","outcome":"not_applied"}`, shamir.NotApplied, false},
		{"retryable without not applied", readAsOf, `{"kind":"error","code":"internal","retryable":true}`, shamir.OutcomeUnknown, false},
		{"nonboolean retryable", readAsOf, `{"kind":"error","code":"internal","outcome":"not_applied","retryable":"true"}`, shamir.NotApplied, false},
		{"contradictory aborted transaction", readAsOf, `{"kind":"error","code":"internal","outcome":"applied","retryable":true,"transaction":{"status":"aborted"}}`, shamir.OutcomeUnknown, false},
		{"contradictory committed transaction", readAsOf, `{"kind":"error","code":"internal","outcome":"not_applied","retryable":true,"transaction":{"status":"committed"}}`, shamir.OutcomeUnknown, false},
		{"malformed transaction receipt", readAsOf, `{"kind":"error","code":"internal","outcome":"not_applied","retryable":true,"transaction":7}`, shamir.OutcomeUnknown, false},
		{"tx_conflict indeterminate transaction", insert, `{"kind":"error","code":"tx_conflict","outcome":"not_applied","retryable":true,"transaction":{"status":"indeterminate"}}`, shamir.OutcomeUnknown, false},
		{"tx_conflict future transaction status", insert, `{"kind":"error","code":"tx_conflict","outcome":"not_applied","retryable":true,"transaction":{"status":"prepared"}}`, shamir.OutcomeUnknown, false},
		{"tx_conflict empty transaction", insert, `{"kind":"error","code":"tx_conflict","outcome":"not_applied","retryable":true,"transaction":{}}`, shamir.OutcomeUnknown, false},
		{"tx_conflict aborted transaction", insert, `{"kind":"error","code":"tx_conflict","outcome":"not_applied","retryable":true,"transaction":{"status":"aborted"}}`, shamir.NotApplied, true},
		{"tx_conflict applied outcome", insert, `{"kind":"error","code":"tx_conflict","outcome":"applied","retryable":true}`, shamir.Applied, false},
		{"tx_conflict unknown outcome", insert, `{"kind":"error","code":"tx_conflict","outcome":"unknown","retryable":true}`, shamir.OutcomeUnknown, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply([]byte(test.reply), test.request)
			var failure *shamir.Error
			if reply != nil || !errors.As(err, &failure) {
				t.Fatalf("ParseNamedReply = %+v, %v", reply, err)
			}
			if failure.Outcome != test.outcome || failure.Retryable != test.retryable {
				t.Errorf("outcome/retryable = %v/%t, want %v/%t", failure.Outcome, failure.Retryable, test.outcome, test.retryable)
			}
			if test.name == "visibility timeout" && (failure.Requested != 9 || failure.VisibleThrough != 7 || failure.BlockingVersion != 8) {
				t.Errorf("visibility versions = %d/%d/%d", failure.Requested, failure.VisibleThrough, failure.BlockingVersion)
			}
		})
	}
}

func TestParseNamedReplyNestedRefusalFaultsMatch(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"users":{"from":"users"}}}}`)
	cases := []struct {
		name, reply string
	}{
		{"nested fault tree", `{"kind":"error","code":"validation","fault":{"code":"validation","faults":[{"code":"type_mismatch","faults":[{"code":"too_long"}]}]}}`},
		{"top-level fault list", `{"kind":"error","code":"validation","faults":[{"code":"type_mismatch","faults":[{"code":"too_long"}]}]}`},
		{"text and numeric paths", `{"kind":"error","code":"validation","fault":{"code":"validation","repo":"main","path":["address","city"],"path_ids":[7,8],"faults":[{"code":"too_long","repo":"main","path":[5,6],"fields":["profile","name"]}]}}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := shamir.ParseNamedReply([]byte(test.reply), request)
			if !errors.Is(err, shamir.Code("too_long")) {
				t.Errorf("errors.Is(%v, %q) = false", err, "too_long")
			}
			if test.name == "text and numeric paths" {
				var failure *shamir.Error
				if !errors.As(err, &failure) || failure.Fault == nil || len(failure.Fault.Faults) != 1 {
					t.Fatalf("parsed fault tree = %#v, %v", failure, err)
				}
				want := &shamir.Fault{Code: shamir.Code("validation"), Repo: "main", Path: []string{"address", "city"}, PathIDs: []uint64{7, 8}, Faults: []shamir.Fault{{Code: shamir.Code("too_long"), Repo: "main", Path: []string{"profile", "name"}, PathIDs: []uint64{5, 6}}}}
				if !reflect.DeepEqual(failure.Fault, want) {
					t.Errorf("parsed text/numeric fault paths = %#v, want %#v", failure.Fault, want)
				}
			}
		})
	}
}

func TestParseNamedReplyRejectsWrongKinds(t *testing.T) {
	requests := map[string]shamir.Request{
		"ping":       shamir.NamedJSON(`{"op":"ping"}`),
		"execute":    shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`),
		"tx_execute": shamir.NamedJSON(`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":{"$u64":"18446744073709551615"},"batch":{"id":1,"queries":{"a":{"insert_into":"users","values":[{"age":37}]}}}}`),
		"tx_commit":  shamir.NamedJSON(`{"op":"tx_commit","query_version":5,"db":"app","tx_handle":41}`),
	}
	cases := []struct {
		name, request, reply string
	}{
		{"pong for execute", "execute", `{"kind":"pong"}`},
		{"non-pong for ping", "ping", `{"kind":"status"}`},
		{"batch for wrong op", "ping", `{"kind":"batch","response":{"id":1,"results":{},"execution_plan":[],"execution_time_us":0}}`},
		{"status is invalid for commit", "tx_commit", `{"kind":"status","status":{}}`},
		{"tx_batch for execute", "execute", `{"kind":"tx_batch","response":{"id":1,"results":{},"execution_plan":[],"execution_time_us":0}}`},
		{"wrong success for tx_execute", "tx_execute", `{"kind":"status"}`},
		{"batch for tx_execute", "tx_execute", `{"kind":"batch","response":{"id":1,"results":{},"execution_plan":[],"execution_time_us":0}}`},
		{"missing results", "tx_execute", `{"kind":"tx_batch","response":{"id":1,"results":[],"execution_plan":[],"execution_time_us":0}}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply([]byte(test.reply), requests[test.request])
			if reply != nil || !errors.Is(err, shamir.ErrProtocol) {
				t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", reply, err)
			}
		})
	}
}

func TestParseNamedReplyAcceptsEmptyTxBatch(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":{"$u64":"18446744073709551615"},"batch":{"id":1,"queries":{"a":{"insert_into":"users","values":[{"age":37}]}}}}`)
	reply, err := shamir.ParseNamedReply([]byte(`{"kind":"tx_batch","response":{"id":1,"results":{},"execution_plan":[],"execution_time_us":0}}`), request)
	if err != nil || reply == nil || reply.Kind != "tx_batch" || reply.Results == nil || len(slices.Collect(reply.Results.All())) != 0 {
		t.Fatalf("ParseNamedReply = %+v, %v; want empty tx_batch success", reply, err)
	}
}

func TestParseNamedReplyMatchesStandaloneAdminRoots(t *testing.T) {
	cancelRequest := func(op query.Operation) shamir.Request {
		text, err := query.ExecuteRequest("app", query.NewBatch().Add("admin", op)).Named()
		if err != nil {
			t.Fatal(err)
		}
		return shamir.NamedJSON(text)
	}
	kickRequest := func(request admin.Request) shamir.Request {
		text, err := request.Named()
		if err != nil {
			t.Fatal(err)
		}
		return shamir.NamedJSON(text)
	}
	for _, test := range []struct {
		name, reply string
		request     shamir.Request
	}{
		{"cancel request", `{"kind":"cancel_outcome","outcome":"cancelled"}`, cancelRequest(admin.CancelRequest(5))},
		{"cancel tx", `{"kind":"cancel_outcome","outcome":"cancelled"}`, cancelRequest(admin.CancelTx(41))},
		{"cancel cursor admin", `{"kind":"cancel_outcome","outcome":"cancelled"}`, cancelRequest(admin.CancelCursor(7))},
		{"kick one session", `{"kind":"sessions_ended","count":1}`, kickRequest(admin.KickSessionRequest("alice", 7).Confirm())},
		{"kick all sessions", `{"kind":"sessions_ended","count":2}`, kickRequest(admin.KickAllSessionsRequest("alice").Confirm())},
	} {
		t.Run(test.name, func(t *testing.T) {
			if reply, err := shamir.ParseNamedReply([]byte(test.reply), test.request); err != nil || reply == nil {
				t.Fatalf("ParseNamedReply = %+v, %v; want success", reply, err)
			}
		})
	}
}

func TestParseNamedReplyRootMatchesBothDirections(t *testing.T) {
	reset := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"reset_shape_stats":true,"repo":"main"}}}}`)
	commit := shamir.NamedJSON(`{"op":"tx_commit","query_version":5,"db":"app","tx_handle":41}`)
	for _, test := range []struct {
		name, reply string
		request     shamir.Request
		wantError   bool
	}{
		{"reset shape stats is a direct reply", `{"kind":"shape_stats_reset"}`, reset, false},
		{"direct op reply is not a batch result", `{"kind":"batch","response":{"id":1,"results":{},"execution_plan":[],"execution_time_us":0}}`, shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"reset_shape_stats":true,"repo":"main"}}}}`), true},
		{"wrong operation cannot claim shape stats reset", `{"kind":"shape_stats_reset"}`, shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"list_shape_stats":true,"repo":"main"}}}}`), true},
		{"as-of timeout cannot answer an ordinary read", `{"kind":"as_of_visibility_timeout","code":"internal"}`, shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`), true},
		{"commit has committed reply", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"committed","materialized":true}}`, commit, false},
		{"pong cannot answer another root", `{"kind":"pong"}`, commit, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply([]byte(test.reply), test.request)
			if test.wantError {
				if reply != nil || !errors.Is(err, shamir.ErrProtocol) {
					t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", reply, err)
				}
			} else if err != nil || reply == nil {
				t.Fatalf("ParseNamedReply = %+v, %v; want success", reply, err)
			}
		})
	}
}

func TestParseNamedReplyRequiresResultObjectsAndChecksNestedAliases(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"nested":{"batch":{"id":2,"queries":{"inner":{"from":"users"}}}}}}}`)
	for _, test := range []struct {
		name, response string
		wantError      bool
	}{
		{"missing results", `{"id":1,"execution_plan":[],"execution_time_us":0}`, true},
		{"nil results", `{"id":1,"results":null,"execution_plan":[],"execution_time_us":0}`, true},
		{"scalar results", `{"id":1,"results":[],"execution_plan":[],"execution_time_us":0}`, true},
		{"unknown nested alias", `{"id":1,"results":{"nested":{"records":[],"value":{"other":{"records":[]}}}},"execution_plan":[],"execution_time_us":0}`, true},
		{"nonobject nested results", `{"id":1,"results":{"nested":{"records":[],"value":7}},"execution_plan":[],"execution_time_us":0}`, true},
		{"valid nested results", `{"id":1,"results":{"nested":{"records":[],"value":{"inner":{"records":[]}}}},"execution_plan":[],"execution_time_us":0}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := `{"kind":"batch","response":` + test.response + `}`
			reply, err := shamir.ParseNamedReply([]byte(text), request)
			if test.wantError {
				if reply != nil || !errors.Is(err, shamir.ErrProtocol) {
					t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", reply, err)
				}
			} else if reply == nil || err != nil {
				t.Fatalf("ParseNamedReply = %+v, %v; want success", reply, err)
			}
		})
	}
}

func TestParseNamedReplySkippedNestedResults(t *testing.T) {
	for _, test := range []struct {
		name, alias, malformedValue string
	}{
		{"batch in a batch", "nested", `[]`},
		{"loop in another repository", "loop", `{}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := shamir.NamedJSON(sharedNamedRequest(t, test.name))
			parse := func(result string) (*shamir.Reply, error) {
				text := `{"kind":"batch","response":{"id":1,"results":{"` + test.alias + `":` + result + `},"execution_plan":[],"execution_time_us":0}}`
				return shamir.ParseNamedReply([]byte(text), request)
			}

			reply, err := parse(`{"records":[],"skipped":true}`)
			if err != nil || reply == nil {
				t.Fatalf("skipped result without value: reply=%+v, err=%v", reply, err)
			}
			result := reply.Results.Get(test.alias)
			if result == nil || !result.Skipped {
				t.Fatalf("result = %#v, want public Skipped=true", result)
			}

			for _, malformed := range []struct {
				name, result string
			}{
				{"missing value when not skipped", `{"records":[]}`},
				{"malformed present value when skipped", `{"records":[],"skipped":true,"value":` + test.malformedValue + `}`},
			} {
				t.Run(malformed.name, func(t *testing.T) {
					if got, err := parse(malformed.result); got != nil || !errors.Is(err, shamir.ErrProtocol) {
						t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", got, err)
					}
				})
			}
		})
	}
}

func TestParseNamedReplyEscapedAliasesAndNestedBatches(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"$i64":{"from":"users"},"nested":{"batch":{"id":2,"queries":{"$fn":{"from":"users"}}}},"each":{"over":[1],"bind_row":"row","for_each":{"id":3,"queries":{"$expr":{"from":"users","where":{"op":"gte","field":["age"],"value":{"$param":"row"}}}}}}}}}`)
	text := []byte(`{"kind":"batch","response":{"id":1,"results":{"$map":{"$i64":{"records":[{"name":"Ada"}]},"nested":{"records":[],"value":{"$map":{"$fn":{"records":[{"name":"Bo"}]}}}},"each":{"records":[],"value":[{"$map":{"$expr":{"records":[{"name":"Cy"}]}}}]}}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err := shamir.ParseNamedReply(text, request)
	if err != nil {
		t.Fatal(err)
	}
	if got := reply.Results.Get("$i64").Rows[0].Fields["name"]; got != "Ada" {
		t.Errorf("escaped root alias row name = %#v, want Ada", got)
	}
	if got := reply.Results.Get("nested").Results.Get("$fn").Rows[0].Fields["name"]; got != "Bo" {
		t.Errorf("escaped nested alias row name = %#v, want Bo", got)
	}
	if got := reply.Results.Get("each").Turns[0].Get("$expr").Rows[0].Fields["name"]; got != "Cy" {
		t.Errorf("escaped loop alias row name = %#v, want Cy", got)
	}
}

func TestParseNamedReplyPlainRecordValuesAndMalformedRecords(t *testing.T) {
	call := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"called":{"call":"people.audit","repo":"main"}}}}`)
	reply, err := shamir.ParseNamedReply([]byte(`{"kind":"batch","response":{"id":1,"results":{"called":{"records":[{"$i64":"9007199254740993"}]}},"execution_plan":[],"execution_time_us":0}}`), call)
	if err != nil {
		t.Fatal(err)
	}
	if got := reply.Results.Get("called").Value; got != int64(9007199254740993) {
		t.Errorf("single plain result = %#v, want %d", got, int64(9007199254740993))
	}
	text := []byte(`{"kind":"batch","response":{"id":1,"results":{"called":{"records":["first",{"$u64":"18446744073709551615"}]}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err = shamir.ParseNamedReply(text, call)
	if err != nil {
		t.Fatal(err)
	}
	if got := reply.Results.Get("called").Value; !reflect.DeepEqual(got, []any{"first", uint64(math.MaxUint64)}) {
		t.Errorf("multiple plain results = %#v", got)
	}
	read := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"people":{"from":"users"}}}}`)
	for _, records := range []string{`null`, `{}`, `1`, `"not an array"`} {
		text := `{"kind":"batch","response":{"id":1,"results":{"people":{"records":` + records + `}},"execution_plan":[],"execution_time_us":0}}`
		if reply, err := shamir.ParseNamedReply([]byte(text), read); reply != nil || !errors.Is(err, shamir.ErrProtocol) {
			t.Errorf("records %s: reply=%+v err=%v", records, reply, err)
		}
	}
	for _, corrupt := range []string{`null`, `{}`, `1`, `"not an array"`, `[1]`, `[{"table":5,"id":"8C2kCzsB2fJy9MiZos1mS"}]`, `[{"table":"users","id":5}]`, `[{"table":"users","id":"not-an-id"}]`} {
		text := `{"kind":"batch","response":{"id":1,"results":{"people":{"records":[],"corrupt_records":` + corrupt + `}},"execution_plan":[],"execution_time_us":0}}`
		if reply, err := shamir.ParseNamedReply([]byte(text), read); reply != nil || !errors.Is(err, shamir.ErrProtocol) {
			t.Errorf("corrupt_records %s: reply=%+v err=%v", corrupt, reply, err)
		}
	}
	validCorrupt := []byte(`{"kind":"batch","response":{"id":1,"results":{"people":{"records":[],"corrupt_records":[{"table":"users","id":"8C2kCzsB2fJy9MiZos1mS"}]}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err = shamir.ParseNamedReply(validCorrupt, read)
	if err != nil || reply.Results.Get("people").Corrupt[0].Table != "users" {
		t.Errorf("valid corrupt record = %+v, %v", reply, err)
	}
}

func TestParseNamedReplyTransactionRefusals(t *testing.T) {
	commit := shamir.NamedJSON(`{"op":"tx_commit","query_version":5,"db":"app","tx_handle":41}`)
	write := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"transactional":true,"queries":{"a":{"insert_into":"users","values":[{"name":"Ada"}]}}}}`)
	nestedWrite := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"outer":{"batch":{"id":2,"queries":{"inner":{"insert_into":"users","values":[{"name":"Ada"}]}}}}}}}`)
	loopWrite := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"outer":{"over":[1],"bind_row":"row","for_each":{"id":3,"queries":{"inner":{"insert_into":"users","values":[{"name":"Ada"}]}}}}}}}`)
	openTx := shamir.NamedJSON(`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"a":{"insert_into":"users","values":[{"name":"Ada"}]}}}}`)
	cases := []struct {
		name, reply, place string
		request            shamir.Request
		code               shamir.Code
		outcome            shamir.Outcome
		retryable          bool
		protocol           bool
	}{
		{"abort code version conflict", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"aborted","abort_code":16}}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"rolled back transactional batch conflict", `{"kind":"batch","response":{"id":1,"transaction":{"tx_id":41,"status":"aborted","reason":"tx_conflict"},"results":{},"execution_plan":[],"execution_time_us":0}}`, "$.response.transaction.status", write, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"indeterminate transaction without reason", `{"kind":"batch","response":{"id":1,"transaction":{"tx_id":41,"status":"indeterminate"},"results":{},"execution_plan":[],"execution_time_us":0}}`, "$.response.transaction.status", write, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"aborted without reason or code", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"aborted"}}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"future status is indeterminate", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"prepared"}}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"missing status", `{"kind":"tx_committed","transaction":{"tx_id":41}}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"nontext status", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":7}}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"malformed transaction", `{"kind":"tx_committed","transaction":7}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"malformed transaction id with aborted status", `{"kind":"tx_committed","transaction":{"tx_id":"41","status":"aborted"}}`, "$.transaction.status", commit, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"missing tx_id aborted Rust receipt", `{"kind":"batch","response":{"results":{"a":{"records":[],"receipt":{"status":"aborted"}}}}}`, `$.response.results["a"].receipt.status`, write, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"uncommitted receipt", `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"receipt":{"tx_id":41,"status":"aborted"}}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["a"].receipt.status`, write, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"malformed receipt", `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"receipt":7}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["a"].receipt.status`, write, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"uncommitted nested receipt", `{"kind":"batch","response":{"id":1,"results":{"outer":{"records":[],"value":{"inner":{"records":[],"receipt":{"tx_id":41,"status":"indeterminate"}}}}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["outer"].value["inner"].receipt.status`, nestedWrite, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"uncommitted loop receipt", `{"kind":"batch","response":{"id":1,"results":{"outer":{"records":[],"value":[{"inner":{"records":[],"receipt":{"tx_id":41,"status":"aborted"}}}]}},"execution_plan":[],"execution_time_us":0}}`, `$.response.results["outer"].value[0]["inner"].receipt.status`, loopWrite, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
		{"open transaction is not committed", `{"kind":"tx_batch","response":{"id":1,"transaction":{"tx_id":41,"status":"aborted","reason":"tx_conflict"},"results":{},"execution_plan":[],"execution_time_us":0}}`, "$.response.transaction.status", openTx, shamir.ErrProtocol, shamir.OutcomeUnknown, false, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply([]byte(test.reply), test.request)
			var failure *shamir.Error
			if reply != nil || !errors.As(err, &failure) {
				t.Fatalf("ParseNamedReply = %+v, %v", reply, err)
			}
			if test.protocol != errors.Is(err, shamir.ErrProtocol) {
				t.Errorf("protocol error = %t, want %t: %v", errors.Is(err, shamir.ErrProtocol), test.protocol, err)
			}
			if failure.Code != test.code || failure.Outcome != test.outcome || failure.Retryable != test.retryable {
				t.Errorf("code/outcome/retryable = %q/%v/%t, want %q/%v/%t", failure.Code, failure.Outcome, failure.Retryable, test.code, test.outcome, test.retryable)
			}
			if test.place != "" && failure.Place != test.place {
				t.Errorf("failure.Place = %q, want %q (err %v)", failure.Place, test.place, err)
			}
		})
	}
}

func TestParseNamedReplyDoesNotTreatNestedUserValuesAsTransactions(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"from":"users"}}}}`)
	text := []byte(`{"kind":"batch","response":{"id":1,"results":{"a":{"records":[{"transaction":{"tx_id":41,"status":"aborted","reason":"tx_conflict"},"receipt":{"tx_id":41,"status":"aborted"}}]}},"execution_plan":[],"execution_time_us":0}}`)
	if reply, err := shamir.ParseNamedReply(text, request); err != nil || reply == nil {
		t.Fatalf("ParseNamedReply = %+v, %v; nested user data must remain data", reply, err)
	}
}

func TestParseNamedReplyDoesNotTreatFunctionValuesAsReceipts(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"call":"people.audit","repo":"main"}}}}`)
	for _, order := range []string{
		`{"receipt":{"status":"draft"}}`,
		`{"records":[],"receipt":{"status":"draft"}}`,
		`{"receipt":{"tx_id":7,"status":"draft"}}`,
	} {
		text := `{"kind":"batch","response":{"id":1,"results":{"a":{"records":[],"value":{"order":` + order + `}}},"execution_plan":[],"execution_time_us":0}}`
		if reply, err := shamir.ParseNamedReply([]byte(text), request); err != nil || reply == nil {
			t.Errorf("function value %s: ParseNamedReply = %+v, %v", order, reply, err)
		}
	}
}

func TestParseNamedReplyRequiresOnlyCommittedTransactionStatus(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"tx_commit","query_version":5,"db":"app","tx_handle":41}`)
	for _, test := range []struct {
		name, reply string
		wantError   bool
	}{
		{"valid committed receipt", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"committed"}}`, false},
		{"valid committed receipt with abort code", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"committed","abort_code":16}}`, false},
		{"invalid abort code type", `{"kind":"tx_committed","transaction":{"tx_id":41,"status":"committed","abort_code":"not-used"}}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply([]byte(test.reply), request)
			if test.wantError {
				if reply != nil || !errors.Is(err, shamir.ErrProtocol) {
					t.Fatalf("ParseNamedReply = %+v, %v; want protocol error", reply, err)
				}
			} else if reply == nil || err != nil {
				t.Fatalf("ParseNamedReply = %+v, %v; want valid committed receipt", reply, err)
			}
		})
	}
}

func TestParseNamedReplyTransactionRowsRemainUnknownWithoutCommit(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"outer":{"batch":{"id":2,"queries":{"inner":{"from":"users"}}}}}}}`)
	text := []byte(`{"kind":"tx_batch","response":{"id":1,"results":{"outer":{"records":[],"value":{"inner":{"records":[{"age":42}]}}}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err := shamir.ParseNamedReply(text, request)
	if err != nil {
		t.Fatal(err)
	}
	type wrongAge struct {
		Age string `shamir:"age"`
	}
	_, err = shamir.Decode[wrongAge](reply.Results.Get("outer").Results.Get("inner"))
	var failure *shamir.Error
	if !errors.As(err, &failure) || failure.Outcome != shamir.OutcomeUnknown {
		t.Fatalf("decode error = %v, want OutcomeUnknown for an uncommitted tx row", err)
	}
}

func TestParseNamedReplyCursorPageDecodesRows(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"create_cursor","query_version":5,"db":"app","query":{"from":"users"},"page_size":10}`)
	text := []byte(`{"kind":"cursor_page","cursor_id":5,"page":{"records":[{"age":42}]},"has_more":false}`)
	reply, err := shamir.ParseNamedReply(text, request)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Page == nil || len(reply.Page.Rows) != 1 {
		t.Fatalf("cursor page = %#v, want one row", reply.Page)
	}
	type user struct {
		Age int64 `shamir:"age"`
	}
	got, err := shamir.Decode[user](reply.Page)
	if err != nil || got.Age != 42 {
		t.Fatalf("cursor row decode = %#v, %v; want age 42", got, err)
	}
}

func TestParseNamedReplyTxCallValueRemainsUserDataAndUnknownOutcome(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"called":{"call":"people.audit","repo":"main"}}}}`)
	text := []byte(`{"kind":"tx_batch","response":{"id":1,"results":{"called":{"records":[],"value":{"receipt":{"tx_id":41,"status":"aborted"}}}},"execution_plan":[],"execution_time_us":0}}`)
	reply, err := shamir.ParseNamedReply(text, request)
	if err != nil {
		t.Fatal(err)
	}
	called := reply.Results.Get("called")
	if called == nil || called.Receipt != nil || called.Value == nil {
		t.Fatalf("function return value = %#v; function data must not be treated as a transaction receipt", called)
	}
	type userData struct {
		Receipt map[string]any `shamir:"receipt"`
	}
	got, err := shamir.Decode[userData](called)
	if err != nil || got.Receipt["status"] != "aborted" {
		t.Fatalf("function value decode = %#v, %v; want returned user data", got, err)
	}

	type wrongReceipt struct {
		Receipt string `shamir:"receipt"`
	}
	_, err = shamir.Decode[wrongReceipt](called)
	var failure *shamir.Error
	if !errors.As(err, &failure) || failure.Outcome != shamir.OutcomeUnknown {
		t.Fatalf("incompatible function value decode = %v, want OutcomeUnknown", err)
	}
}

func TestParseNamedReplyAcceptsAsOfVisibilityTimeout(t *testing.T) {
	requests := []struct {
		name string
		text string
	}{
		{"single execute", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"users":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}`},
		{"mixed execute with as-of second", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"ordinary":{"from":"accounts"},"as_of":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}`},
		{"nested batch", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"outer":{"batch":{"id":2,"queries":{"inner":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}}}}`},
		{"loop", `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"outer":{"over":[1],"bind_row":"row","for_each":{"id":2,"queries":{"inner":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}}}}`},
		{"single tx_execute", `{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"users":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}`},
		{"mixed tx_execute with as-of second", `{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"ordinary":{"from":"accounts"},"as_of":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}`},
		{"nested tx_execute", `{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"outer":{"batch":{"id":2,"queries":{"inner":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}}}}`},
	}
	text := []byte(`{"kind":"as_of_visibility_timeout","code":"internal","message":"Internal error","requested":1,"visible_through":0,"blocking_version":1}`)
	for _, test := range requests {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply(text, shamir.NamedJSON(test.text))
			var failure *shamir.Error
			if reply != nil || !errors.As(err, &failure) {
				t.Fatalf("ParseNamedReply = %+v, %v; want a refusal", reply, err)
			}
			if failure.Code != shamir.Code("internal") || failure.Requested != 1 || failure.VisibleThrough != 0 || failure.BlockingVersion != 1 {
				t.Errorf("visibility refusal = %#v, want code internal and versions 1/0/1", failure)
			}
		})
	}
}

func TestParseNamedReplyChecksTheRequestedVersionOfATimeout(t *testing.T) {
	request := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"users":{"from":"users","temporal":{"kind":"as_of","at":{"version":1}}}}}}`)
	for _, requested := range []string{`"invalid"`, `-1`, `1.5`, `null`} {
		text := `{"kind":"as_of_visibility_timeout","code":"internal","requested":` + requested + `,"visible_through":0,"blocking_version":1}`
		_, err := shamir.ParseNamedReply([]byte(text), request)
		var failure *shamir.Error
		if !errors.As(err, &failure) || failure.Code != shamir.ErrProtocol || failure.Place != "$.requested" {
			t.Errorf("requested %s: %v, want a protocol error at $.requested", requested, err)
		}
	}
	// The server may leave out all three positions.
	_, err := shamir.ParseNamedReply([]byte(`{"kind":"as_of_visibility_timeout","code":"internal"}`), request)
	var failure *shamir.Error
	if !errors.As(err, &failure) || failure.Code != "internal" || failure.Requested != 0 {
		t.Errorf("a timeout without positions: %v", err)
	}
}

func TestParseNamedReplyRejectsAsOfTimeoutWithoutAsOfRead(t *testing.T) {
	for _, requestText := range []string{
		`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"users":{"from":"users"}}}}`,
		`{"op":"tx_execute","query_version":5,"db":"app","tx_handle":41,"batch":{"id":1,"queries":{"users":{"from":"users"}}}}`,
	} {
		if reply, err := shamir.ParseNamedReply([]byte(`{"kind":"as_of_visibility_timeout","code":"internal","message":"Internal error","requested":1,"visible_through":0,"blocking_version":1}`), shamir.NamedJSON(requestText)); reply != nil || !errors.Is(err, shamir.ErrProtocol) {
			t.Errorf("timeout accepted for request %s: reply=%+v err=%v", requestText, reply, err)
		}
	}
}

func TestParseNamedReplyRejectsMismatchAndHostileText(t *testing.T) {
	read := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"people":{"from":"users"}}}}`)
	write := shamir.NamedJSON(`{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"add":{"insert_into":"users","values":[{"name":"Ada"}]}}}}`)
	depthRequest := shamir.NamedJSON(`{"op":"ping"}`)
	cases := []struct {
		name    string
		text    []byte
		request shamir.Request
		outcome shamir.Outcome
	}{
		{"wrong alias", []byte(`{"kind":"batch","response":{"id":1,"results":{"other":{"records":[]}},"execution_plan":[],"execution_time_us":0}}`), read, shamir.OutcomeUnknown},
		{"missing results", []byte(`{"kind":"batch","response":{"id":1}}`), read, shamir.OutcomeUnknown},
		{"truncated", []byte(`{"kind":"batch","response":`), read, shamir.OutcomeUnknown},
		{"depth", []byte(`{"kind":"pong","extra":` + strings.Repeat("[", 257) + `0` + strings.Repeat("]", 257) + `}`), depthRequest, shamir.OutcomeUnknown},
		{"oversize", []byte(`{"kind":"pong","extra":"` + strings.Repeat("x", 16<<20) + `"}`), depthRequest, shamir.OutcomeUnknown},
		{"write truncated", []byte(`{"kind":"batch","response":`), write, shamir.OutcomeUnknown},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			reply, err := shamir.ParseNamedReply(test.text, test.request)
			var failure *shamir.Error
			if reply != nil || !errors.As(err, &failure) || !errors.Is(err, shamir.ErrProtocol) {
				t.Fatalf("ParseNamedReply = %+v, %v", reply, err)
			}
			if failure.Outcome != test.outcome {
				t.Errorf("protocol outcome = %v, want %v", failure.Outcome, test.outcome)
			}
		})
	}
}
