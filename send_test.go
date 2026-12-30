package shamir

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/dictionary"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

func parse(t *testing.T, text string) *named.Request {
	t.Helper()
	request, err := named.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// A request without a deadline gets one that is later than that of the server.
func TestTheBoundOfARequest(t *testing.T) {
	batch := func(limits, operation string) string {
		return `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, ` + limits + `"queries": {"a": ` + operation + `}}}`
	}
	const read, index = `{"from": "users"}`, `{"create_index": "by_name", "table": "users", "fields": [["name"]]}`
	for _, test := range []struct {
		name, request string
		limit         time.Duration
		want          time.Duration
	}{
		{"a batch", batch("", read), 0, 35 * time.Second},
		{"a batch that asks for more", batch(`"limits": {"max_execution_time_secs": 50}, `, read), 0, 55 * time.Second},
		{"a batch that asks for less", batch(`"limits": {"max_execution_time_secs": 1}, `, read), 0, 35 * time.Second},
		{"a batch that asks for ever", batch(`"limits": {"max_execution_time_secs": {"$u64": "18446744073709551615"}}, `, read), 0, time.Hour + 5*time.Second},
		{"a bound of the program", batch("", read), time.Second, time.Second},
		{"both", batch(`"limits": {"max_execution_time_secs": 50}, `, read), time.Second, 55 * time.Second},
		{"no bound", batch("", read), -1, 0},
		{"the build of an index", batch("", index), 0, 0},
		{"the build of an index with a bound", batch("", index), time.Minute, time.Minute},
		{"another request", `{"op": "ping"}`, 0, 35 * time.Second},
	} {
		c := &Client{limits: Limits{Request: test.limit}}
		began := time.Now()
		ctx, cancel := c.bounded(context.Background(), parse(t, test.request))
		cancel()
		deadline, bounded := ctx.Deadline()
		// The clock runs between the two moments, but not for long.
		if got := deadline.Sub(began); bounded != (test.want > 0) || bounded && (got < test.want || got > test.want+time.Minute) {
			t.Errorf("%s: the bound is %v, want %v", test.name, got, test.want)
		}
	}
	own, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	c := &Client{}
	if ctx, _ := c.bounded(own, parse(t, `{"op": "ping"}`)); ctx != own {
		t.Error("the deadline of the caller was changed")
	}
}

func TestCursorsThatNobodyEnds(t *testing.T) {
	var c cursors
	opened := make([]*sent, maxCursors+1)
	for i := range opened {
		opened[i] = &sent{}
		c.keep(uint64(i+1), opened[i])
		// The first one is used all the time.
		if c.get(1) != opened[0] {
			t.Fatalf("after %d cursors the first one is gone", i+1)
		}
	}
	if len(c.byID) != maxCursors || c.order.Len() != maxCursors {
		t.Errorf("%d cursors are kept, %d in their order", len(c.byID), c.order.Len())
	}
	if c.get(2) != nil || c.get(3) != opened[2] || c.get(maxCursors+1) != opened[maxCursors] {
		t.Error("another one than the oldest was given up")
	}
	c.drop(3)
	c.drop(3)
	c.keep(1, opened[1])
	if c.get(3) != nil || c.get(1) != opened[1] || c.order.Len() != len(c.byID) {
		t.Error("the cursors are in disorder")
	}
	c.clear()
	if c.get(1) != nil || c.order.Len() != 0 {
		t.Error("a cursor is left")
	}
}

// Every error has a code and says something, wherever it comes from.
func TestErrorsOfTheLayersBelow(t *testing.T) {
	writes := outcome.Of(parse(t, `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"call": "f", "params": []}}}}`))
	unknown := func(err error) error { return &link.RequestError{Outcome: link.Unknown, Err: err} }
	silent := fault.New(fault.Transport, exchange.CodeSilent, "", "the connection was given up: the server did not answer a ping")
	broken := fault.New(fault.Transport, fault.CodeIO, "", "reading failed")
	rotated := &fault.Error{Kind: fault.Identity, Code: fault.CodePinMismatch, Server: &fault.Server{PresentedPin: [32]byte{1}, Rotation: &fault.Rotation{}}}
	for _, test := range []struct {
		name    string
		err     error
		code    Code
		outcome Outcome
		again   bool
		says    string
	}{
		{"a silent server", unknown(silent), ErrConnection, OutcomeUnknown, false, "did not answer a ping"},
		{"a connection that was not there", broken, ErrConnection, NotApplied, true, "reading failed"},
		{"a closed client", unknown(link.ErrClosed), ErrClosed, OutcomeUnknown, false, "closed"},
		{"the end of a context", unknown(context.Canceled), ErrCanceled, OutcomeUnknown, false, "nobody waits"},
		{"a key that the old one has signed", rotated, ErrPinRotated, NotApplied, false, Pin{1}.String()},
		// The names may be registered or not, and to ask for them again changes nothing.
		{"a registration without an answer", &dictionary.Error{Repo: "main", Names: []string{"age"}, Err: failed(unknown(broken), writes, NotApplied)},
			ErrConnection, NotApplied, true, `"age"`},
		{"anything else", errors.New("something else"), ErrProtocol, NotApplied, false, "something else"},
	} {
		got := failed(test.err, writes, NotApplied)
		if got.Code != test.code || got.Outcome != test.outcome || got.Retryable != test.again || !strings.Contains(got.Message, test.says) {
			t.Errorf("%s: got %+v", test.name, got)
		}
	}
}

// All that the server has said of a refusal stands in the error.
func TestDetailsOfARefusal(t *testing.T) {
	number := func(n uint64) *uint64 { return &n }
	for _, test := range []struct {
		name  string
		fault naming.Fault
		place string
		says  string
	}{
		{"a field of another repository", naming.Fault{Code: "type_mismatch", Repo: "second", Path: []string{"a", "b"}, Row: number(3)},
			`record 3, field "a.b", repository "second"`, "words"},
		{"a field of main", naming.Fault{Code: "type_mismatch", Repo: "main", Path: []string{"a"}}, `field "a"`, "words"},
		{"a repository", naming.Fault{Code: "dictionary_mismatch", Repo: "main"}, `repository "main"`, "words"},
		{"a member that the server could not read", naming.Fault{Code: "invalid_request", GrammarMember: number(13)}, "member 13 of the wire dictionary", "words"},
		{"numbers without a name", naming.Fault{Code: "ambiguous_output", RepoSlot: number(7), OperationSlots: []uint64{1, 9}, ColumnSlot: number(5)},
			"the repository 7, the operation [1 9], the column 5", "words"},
		{"nothing but the code", naming.Fault{Code: "validation"}, "", "words: a rule of the table"},
		{"nothing but another code", naming.Fault{Code: "tx_conflict"}, "", "words"},
	} {
		got := refusalOf(&naming.Refusal{Fault: &test.fault, Message: "words"})
		if got.Place != test.place || !strings.HasPrefix(got.Message, test.says) || (got.Message == "words") != (test.says == "words") {
			t.Errorf("%s: got %q at %q", test.name, got.Message, got.Place)
		}
	}
}

func TestRequestsThatAreNotSent(t *testing.T) {
	request := parse(t, `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {
		"a": {"batch": {"id": 1, "queries": {"b": {"create_repo": "new"}}}},
		"c": {"insert_into": ["new", "t"], "values": [{"name": 1}]}
	}}}`)
	var failure *Error
	if err := sendable(request); !errors.As(err, &failure) || failure.Code != ErrInvalid || !strings.Contains(failure.Message, `"new"`) {
		t.Errorf("names of a repository that the batch makes: %v", err)
	}
}
