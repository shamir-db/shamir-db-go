package replies_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/receipt"
)

// memberLists are the names of the administrative replies that travel as their values alone.
type memberLists struct {
	Replies     map[string][][]string
	JournalHold []string `json:"journal_hold"`
}

func readMemberLists(t *testing.T) memberLists {
	t.Helper()
	content, err := os.ReadFile(contract + "crates/query/shamir-query-types/test-vectors/admin_reply_members.json")
	if err != nil {
		t.Fatal(err)
	}
	var lists memberLists
	if err := json.Unmarshal(content, &lists); err != nil {
		t.Fatal(err)
	}
	if len(lists.Replies) < 48 || len(lists.JournalHold) == 0 {
		t.Fatalf("only %d operations", len(lists.Replies))
	}
	return lists
}

// numbered are so many values, and the object that has them by these names.
func numbered(members []string) (values []any, text string) {
	written := make([]string, len(members))
	for i, name := range members {
		values = append(values, i)
		written[i] = fmt.Sprintf("%q:%d", name, i)
	}
	return values, "{" + strings.Join(written, ",") + "}"
}

// A reply of values alone gets the names of the server's list, in its order. One that fits no
// list is refused, and an operation without a list gives its values as they are.
func TestMembersOfTheAdministrativeReplies(t *testing.T) {
	lists := readMemberLists(t)
	vectors := readCorpus(t)
	asked := map[string]bool{}
	names, err := vectors.names("full")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range vectors.Vectors {
		if r.Kind != "request" || r.Dictionary != "" && r.Dictionary != "full" {
			continue
		}
		request, err := named.Parse(r.Named)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		operations := request.Operations()
		if request.Op() != "execute" || len(operations) != 1 {
			continue
		}
		key := operations[0].Name
		if key == "list" {
			key += "_" + operations[0].Detail
		}
		plan, err := planOf(string(r.Named), names.ids())
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		give := func(values []any) (string, error) {
			return tried(plan, names, encode(t, recordsOf(m(24, m(0, list(values...))))))
		}
		of, known := lists.Replies[key]
		asked[key] = true
		for size := 1; size <= 9; size++ {
			at := slices.IndexFunc(of, func(members []string) bool { return len(members) == size })
			members := make([]string, size)
			if at >= 0 {
				members = of[at]
			}
			values, want := numbered(members)
			switch {
			case at >= 0 && key == "list_journal_holds":
				hold, text := numbered(lists.JournalHold)
				values[1], want = list(list(hold...)), `{"repo":0,"journal_holds":[`+text+`]}`
			case at < 0 && !known:
				want = strings.Trim(strings.ReplaceAll(want, `"":`, ""), "{}")
				want = "[" + want + "]"
			}
			text, err := give(values)
			if at < 0 && known {
				if err == nil {
					t.Errorf("%s: %d values are accepted: %s", key, size, text)
				}
				continue
			}
			if err != nil || !strings.Contains(text, `"records":[`+want+`]`) {
				t.Errorf("%s: %d values are %s, %v, not %s", key, size, text, err, want)
			}
		}
		if key == "list_journal_holds" {
			if text, err := give([]any{"main", list(list(1, 2))}); err == nil {
				t.Errorf("a hold of two values is accepted: %s", text)
			}
		}
	}
	for key := range lists.Replies {
		if !asked[key] {
			t.Errorf("no request asks for %s", key)
		}
	}
}

const (
	readLog   = `{"read_log": true}`
	readAudit = `{"read_audit": true}`
	metrics   = `{"server_metrics": true}`
)

// auditOf is the reply to read_audit with one record of these details.
func auditOf(details []byte) any {
	record := m(0, 1, 1, 2, 2, "alter_repo", 3, "tcp", 4, "alice", 5, "", 6, []byte{}, 7, "ok", 8, details)
	return m(36, m(0, list(record), 2, 0, 3, 0, 4, list(), 5, list(), 6, 0))
}

// The details of an audit record have their own names, whatever the dictionary says, and what is
// not exactly one value stays bytes: the other records are worth reading.
func TestDetailsOfAnAuditRecord(t *testing.T) {
	deep := func(levels int) string { return strings.Repeat("91", levels) + "c0" }
	for _, test := range []struct{ name, hex, want string }{
		{"nil", "c0", `null`},
		{"a text", "a27573", `"us"`},
		{"names, not those of the dictionary", "82a47265706fa46d61696ea361676507", `{"repo": "main", "age": 7}`},
		{"a list", "81a16193cb3ff8000000000000ffc40101", `{"a": [1.5, -1, {"$bin": "AQ"}]}`},
		{"a large number", "cfffffffffffffffff", `{"$u64": "18446744073709551615"}`},
		{"a short float", "ca3f000000", `0.5`},
		{"a number in more bytes than it needs", "81a161cd0007", `{"a": 7}`},
		{"what would read as an expression", "81a324666e01", `{"$map": {"$fn": 1}}`},
		{"the same further in", "81a16181a324666e01", `{"a": {"$map": {"$fn": 1}}}`},
		{"a name that no field has", "81a001", `{"": 1}`},
		{"as deep as it may be", deep(120), strings.Repeat("[", 120) + "null" + strings.Repeat("]", 120)},
		{"nothing", "", ""},
		{"a byte without a meaning", "c1", ""},
		{"two values", "0102", ""},
		{"a map that is cut off", "81a161", ""},
		{"a number for a key", "810102", ""},
		{"a key twice", "82a16101a16102", ""},
		{"an extension", "d40100", ""},
		{"an extension further in", "81a16191d40100", ""},
		{"no text of Unicode", "81a161a1ff", ""},
		{"a level too deep", deep(121), ""},
		{"300 levels", deep(300), ""},
		{"100000 levels", deep(100_000), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			details := unhex(t, test.hex)
			want := test.want
			if want == "" {
				want = `{"$bin": "` + base64.RawURLEncoding.EncodeToString(details) + `"}`
			}
			same(t, told(t, one(readAudit), auditOf(details)), `{
				"kind": "read_audit",
				"records": [{
					"seq": 1, "time_ns": 2, "event": "alter_repo", "transport": "tcp", "user": "alice", "ip_subnet": "",
					"session_id_prefix": {"$bin": ""}, "result": "ok", "details": `+want+`
				}],
				"damaged_lines": 0, "too_long_lines": 0, "damaged_files": [], "unreadable_files": [], "bytes_read": 0
			}`)
		})
	}
}

// decoded is a reply as a type of package receipt.
func decoded[T any](t *testing.T, operation string, reply any) T {
	t.Helper()
	named := values(t, one(operation), reply)
	out, err := shamir.Decode[T](&shamir.Reply{Kind: named.Kind, Members: named.Members})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func number(n uint64) *uint64     { return &n }
func fraction(n float64) *float64 { return &n }

func unixNanos(n int64) time.Time { return time.Unix(0, n).UTC() }

// What a Go program gets of the three replies: members that the server leaves out are nil or
// empty.
func TestReceiptsOfTheOperator(t *testing.T) {
	line := func(members ...any) any { return m(append(members, 3, 3, 4, "shamir_server", 5, "full", 6, false)...) }
	log := decoded[receipt.Log](t, readLog, m(35, m(
		0, list(line(0, 7, 2, uint64(1_700_000_000_000_000_001)), line(1, 512)),
		1, "next", 2, uint64(math.MaxUint64), 3, 2, 4, true, 6, 0, 7, 0, 8, 0, 9, true,
	)))
	lineTime := unixNanos(1_700_000_000_000_000_001)
	if want := (receipt.Log{
		Lines: []receipt.LogLine{
			{Seq: number(7), Time: &lineTime, Level: "warn", Target: "shamir_server", Message: "full"},
			{Offset: number(512), Level: "warn", Target: "shamir_server", Message: "full"},
		},
		Continuation: "next", RingID: number(math.MaxUint64), Lost: 2, Restarted: true, Truncated: true,
	}); !reflect.DeepEqual(log, want) {
		t.Errorf("got  %+v\nwant %+v", log, want)
	}
	// The file has changed: no line, and nowhere to go on.
	log = decoded[receipt.Log](t, readLog, m(35, m(0, list(), 3, 0, 4, false, 5, 1, 6, 1, 7, 2, 8, 9, 9, false)))
	if want := (receipt.Log{Lines: []receipt.LogLine{}, FileChange: "unavailable", Damaged: 1, TooLong: 2, BytesRead: 9}); !reflect.DeepEqual(log, want) {
		t.Errorf("got  %+v\nwant %+v", log, want)
	}

	audit := decoded[receipt.Audit](t, readAudit, auditOf(unhex(t, "81a26462a3617070")))
	if want := (receipt.Audit{
		Records: []receipt.AuditRecord{{
			Seq: 1, Time: unixNanos(2), Event: "alter_repo", Transport: "tcp", User: "alice", Session: []byte{}, Result: "ok",
			Details: map[string]any{"db": "app"},
		}},
		DamagedFiles: []string{}, UnreadableFiles: []string{},
	}); !reflect.DeepEqual(audit, want) {
		t.Errorf("got  %+v\nwant %+v", audit, want)
	}
	if audit := decoded[receipt.Audit](t, readAudit, auditOf(unhex(t, "c1"))); !reflect.DeepEqual(audit.Records[0].Details, []byte{0xc1}) {
		t.Errorf("the details are %v", audit.Records[0].Details)
	}

	sample := func(name string, kind int, members ...any) any {
		return m(append([]any{0, name, 1, list(m(0, "op", 1, "read")), 2, kind}, members...)...)
	}
	got := decoded[receipt.Metrics](t, metrics, m(37, m(0, list(
		sample("a", 0, 3, m(0, uint64(math.MaxUint64))),
		sample("b", 1, 3, m(1, math.Inf(1))),
		sample("c", 2, 4, list(m(0, 0.5, 1, 1), m(1, 2)), 5, 1.25, 6, 2),
		sample("d", 3, 5, 1.25, 6, 2, 7, list(m(0, 0.5, 1, 0.25))),
	), 1, 9, 2, true)))
	labels := []receipt.MetricLabel{{Name: "op", Value: "read"}}
	if want := (receipt.Metrics{
		Samples: []receipt.Metric{
			{Name: "a", Labels: labels, Kind: "counter", Value: &receipt.MetricValue{Counter: number(math.MaxUint64)}},
			{Name: "b", Labels: labels, Kind: "gauge", Value: &receipt.MetricValue{Gauge: fraction(math.Inf(1))}},
			{
				Name: "c", Labels: labels, Kind: "histogram", Sum: fraction(1.25), Count: number(2),
				Buckets: []receipt.MetricBucket{{UpperBound: fraction(0.5), Count: 1}, {Count: 2}},
			},
			{
				Name: "d", Labels: labels, Kind: "summary", Sum: fraction(1.25), Count: number(2),
				Quantiles: []receipt.MetricQuantile{{Quantile: 0.5, Value: 0.25}},
			},
		},
		Total: 9, Truncated: true,
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// FuzzNamedReply: whatever stands behind the number of a request, naming it ends in a refusal or
// in a text that can be read, and the form for a Go program ends in the same way.
func FuzzNamedReply(f *testing.F) {
	vectors := readCorpus(f)
	replies := vectors.replies()
	for at, r := range replies {
		f.Add(at, unhex(f, r.Hex))
	}
	for _, details := range []string{"", "82a47265706fa46d61696ea361676507", "82a16101a16102", "81a324666e01"} {
		at := slices.IndexFunc(replies, func(r row) bool { return r.Request == "read_audit" })
		f.Add(at, encode(f, auditOf(unhex(f, details))))
	}
	f.Fuzz(func(t *testing.T, at int, body []byte) {
		if at < 0 || at >= len(replies) {
			return
		}
		plan, names, _, err := vectors.plan(replies[at])
		if err != nil {
			t.Fatal(err)
		}
		opened, err := plan.Open(body)
		if err != nil {
			return
		}
		text, err := textOf(opened, names)
		if err == nil {
			_, err = tree([]byte(text))
			if err != nil {
				t.Fatalf("%x became %s: %v", body, text, err)
			}
		}
		if _, second := opened.Named(names, naming.Values, true); err == nil && second != nil {
			t.Fatalf("%x has the text %s, and no values: %v", body, text, second)
		}
	})
}
