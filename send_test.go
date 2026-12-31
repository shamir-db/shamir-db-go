package shamir

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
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
	"github.com/shamir-db/shamir-db-go/query"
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

func TestEverySessionFaultMapsToAPublicCode(t *testing.T) {
	writes := outcome.Of(parse(t, `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"call": "f", "params": []}}}}`))
	// Every code of the session layer stands in the table, and the guide tells of what it becomes.
	unseen := constantsOf(t, "internal/session/fault/fault.go", "Code")
	names := constantsOf(t, "errors.go", "Err")
	guide, err := os.ReadFile("docs/program/errors.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		kind  fault.Kind
		code  string
		want  Code
		retry bool
		late  bool
	}{
		{"input", fault.Local, fault.CodeInput, ErrInvalid, false, false},
		{"account", fault.Local, fault.CodeAccount, ErrInvalidUsername, false, false},
		{"password", fault.Local, fault.CodePassword, ErrInvalidPassword, false, false},
		{"environment", fault.Local, fault.CodeEnvironment, ErrEnvironment, false, false},
		{"signer", fault.Local, fault.CodeSigner, ErrSigner, false, false},
		{"canceled", fault.Local, fault.CodeCanceled, ErrCanceled, false, false},
		{"wrong state", fault.Local, fault.CodeWrongState, ErrInvalid, false, false},
		{"wrong state in protocol", fault.Protocol, fault.CodeWrongState, ErrProtocol, false, false},
		{"closed connection", fault.Transport, fault.CodeClosed, ErrConnection, true, false},
		{"ended connection", fault.Transport, fault.CodeEnded, ErrConnection, true, false},
		{"I/O", fault.Transport, fault.CodeIO, ErrConnection, true, false},
		{"truncated frame", fault.Protocol, fault.CodeTruncated, ErrProtocol, false, false},
		{"truncated transport frame", fault.Transport, fault.CodeTruncated, ErrConnection, true, false},
		{"large local frame", fault.Local, fault.CodeTooLarge, ErrFrameTooLarge, false, false},
		{"large protocol frame", fault.Protocol, fault.CodeTooLarge, ErrProtocol, false, false},
		{"layout", fault.Protocol, fault.CodeLayout, ErrProtocol, false, false},
		{"KDF", fault.Protocol, fault.CodeKDF, ErrProtocol, false, false},
		{"wrong clock", fault.Protocol, fault.CodeExpired, ErrChallengeExpired, false, false},
		{"late proof", fault.Protocol, fault.CodeExpired, ErrChallengeExpired, true, true},
		{"session mismatch", fault.Protocol, fault.CodeMismatch, ErrProtocol, false, false},
		{"query version", fault.Protocol, fault.CodeQueryVersion, ErrQueryVersionIncompatible, false, false},
		{"sequence", fault.Local, fault.CodeSequence, ErrProtocol, false, false},
		{"login refused", fault.Refused, fault.CodeLoginRefused, ErrLoginRefused, false, false},
		{"primary login", fault.Refused, fault.CodePrimaryLogin, ErrPrimaryLoginRequired, true, false},
		{"reconnect refused", fault.Refused, fault.CodeReconnect, ErrReconnectRefused, true, false},
		{"reconnect in progress", fault.Local, fault.CodeReconnectBusy, ErrReconnectRefused, true, false},
		{"pin mismatch", fault.Identity, fault.CodePinMismatch, ErrPinMismatch, false, false},
		{"identity signature", fault.Identity, fault.CodeSignature, ErrIdentitySignature, false, false},
		{"server authentication", fault.Identity, fault.CodeServerProof, ErrServerAuthentication, false, false},
		{"unknown server", fault.Identity, fault.CodeUnknownServer, ErrUnknownServer, false, false},
		{"pin store changed", fault.Identity, fault.CodePinStoreChange, ErrPinChanged, false, false},
	} {
		cause := errors.New("underlying cause")
		sessionFault := fault.Wrap(test.kind, test.code, "test", "fault detail", cause)
		sessionFault.Late = test.late
		got := failed(sessionFault, writes, NotApplied)
		if got.Code != test.want || !errors.Is(got, test.want) || got.Retryable != test.retry ||
			!errors.Is(got, sessionFault) || !errors.Is(got, cause) {
			t.Errorf("%s (%s, %s): got %+v", test.name, test.kind, test.code, got)
		}
		delete(unseen, test.code)
		if name := names[string(test.want)]; !strings.Contains(string(guide), "`"+name+"`") {
			t.Errorf("%s: docs/program/errors.md does not name %q", test.name, name)
		}
	}
	if len(unseen) != 0 {
		t.Errorf("codes of the session layer without a row: %v", unseen)
	}
}

// constantsOf gives the names of the string constants of a file that begin with prefix, by their values.
func constantsOf(t *testing.T, path, prefix string) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if i < len(spec.Values) && strings.HasPrefix(name.Name, prefix) {
				if literal, ok := spec.Values[i].(*ast.BasicLit); ok {
					value, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					found[value] = name.Name
				}
			}
		}
		return true
	})
	return found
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
		if errors.Is(got, ErrRateLimited) {
			t.Errorf("%s: the server has refused nothing: %v", test.name, got)
		}
	}

	for _, test := range []struct {
		name   string
		stage  link.Stage
		code   Code
		again  bool
		detail string
	}{
		{"silent close", link.StageSilent, ErrLoginSilent, true, "authority can be wrong, or the account locked"},
		{"accepted admission ended", link.StageAccepted, ErrLoginFull, true, "server shutdown after acceptance"},
		{"answered before proof", link.StageAnswered, ErrLoginRefused, false, "no proof was judged"},
		{"rejected password proof", link.StageProof, ErrLoginRefused, false, "wrong account or password"},
	} {
		refused := &link.OpenError{Stage: test.stage, Err: fault.New(fault.Refused, fault.CodeLoginRefused, "login", test.detail)}
		got := failed(refused, outcome.Effects{}, NotApplied)
		if got.Code != test.code || got.Retryable != test.again || got.Outcome != NotApplied ||
			!strings.Contains(got.Message, test.detail) || !errors.Is(got, refused.Err) {
			t.Errorf("%s: got %+v", test.name, got)
		}
	}

	keyFull := &link.OpenError{Stage: link.StageProof, Err: fault.New(fault.Refused, fault.CodeLoginRefused, "key grant", "too many sessions")}
	if got := failed(keyFull, outcome.Effects{}, NotApplied); got.Code != ErrLoginRefused || got.Retryable || !strings.Contains(got.Message, "too many sessions") {
		t.Errorf("a key proof refused for capacity: got %+v", got)
	}

	// Identity pins are exposed only for keys whose identity proof succeeded.
	unproved := failed(fault.New(fault.Identity, fault.CodeSignature, "challenge", "bad signature"), outcome.Effects{}, NotApplied)
	provedCause := &fault.Error{Kind: fault.Identity, Code: fault.CodePinMismatch, Server: &fault.Server{PresentedPin: [32]byte{1}}}
	proved := failed(provedCause, outcome.Effects{}, NotApplied)
	wantPin := Pin{1}
	if unproved.ServerPin != nil || proved.ServerPin == nil || *proved.ServerPin != wantPin {
		t.Errorf("pin proof boundary: unproved=%v proved=%v", unproved.ServerPin, proved.ServerPin)
	}

	expired := failed(fault.New(fault.Protocol, fault.CodeExpired, "challenge", "challenge clock detail"), outcome.Effects{}, NotApplied)
	if expired.Code != ErrChallengeExpired || expired.Retryable || !strings.Contains(expired.Message, "challenge clock detail") {
		t.Errorf("expired challenge maps to %+v", expired)
	}

	// The same behind a refusal for the number of requests, whatever has ended the waiting.
	for _, test := range []struct {
		err   error
		code  Code
		again bool
	}{
		{context.Canceled, ErrCanceled, true},
		{broken, ErrConnection, true},
		{link.ErrClosed, ErrClosed, false},
	} {
		got := failed(&link.RequestError{Err: test.err, Outcome: link.NotApplied, Refusal: fault.New(fault.Refused, "rate_limited", "", "")}, writes, NotApplied)
		if got.Code != test.code || got.Outcome != NotApplied || got.Retryable != test.again || got.Fault != nil ||
			!errors.Is(got, ErrRateLimited) || !errors.Is(got, test.code) || !errors.Is(got, test.err) || !strings.Contains(got.Message, "(rate_limited)") {
			t.Errorf("%s while the server has no room: got %+v", test.code, got)
		}
	}
}

func TestCanceledNameFailurePreservesOutcome(t *testing.T) {
	writes := outcome.Of(parse(t, `{"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"a":{"create_repo":"new"}}}}`))
	for _, left := range []Outcome{NotApplied, Applied, OutcomeUnknown} {
		failure := failed(&dictionary.Error{Repo: "main", Names: []string{"field"}, Err: context.Canceled}, writes, left)
		if failure.Code != ErrCanceled || failure.Outcome != left {
			t.Errorf("canceled name failure with %s left: %+v", left, failure)
		}
	}
}

func TestANameRefusalAfterAPauseIsNotRateLimited(t *testing.T) {
	writes := outcome.Of(parse(t, `{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {"a": {"call": "f", "params": []}}}}`))
	refusal := fault.New(fault.Refused, "access_denied", "", "the user may not register names")
	failure := failed(&dictionary.Error{Repo: "main", Names: []string{"secret"}, Refused: "access_denied", Err: refusal}, writes, NotApplied)
	holdCanceledNameFailure(failure)
	if failure.Code != ErrAccessDenied || errors.Is(failure, ErrRateLimited) || failure.Retryable {
		t.Errorf("a refused name after a pause: %+v", failure)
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

// A read that goes on behind a key is refused only where the server is certain to refuse it.
// TestPagesOfAServer of tests/live asks a server about the same shapes.
func TestPagesThatAreNotSent(t *testing.T) {
	name := query.Field("name")
	page := query.From("users").OrderBy(name.Asc()).After("Ada")
	right := page.Limit(1)
	wrong := map[string]struct {
		read query.Query
		says string
	}{
		"a condition":      {right.Where(name.Eq("Bo")), "answers no Where"},
		"two fields":       {right.OrderBy(query.Field("age").Asc()).After("Ada", 1), "has one field"},
		"the record id":    {query.From("users").OrderBy(query.Identity().Asc()).After("8DfbjXLth7APvt3qQPgtf").Limit(1), "none of the record id"},
		"no limit":         {page, "as far as a Limit says"},
		"a limit of zero":  {page.Limit(0), "as far as a Limit says"},
		"a count":          {right.CountTotal(), "gives no CountTotal"},
		"a search in text": {right.Where(query.Field("text").FTS("fox")), "answers no Where"},
	}
	alone := func(read query.Query, options ...query.AddOption) query.Batch {
		return query.NewBatch().Add("next", read, options...)
	}
	ask := func(what string, batch query.Batch) error {
		t.Helper()
		request, err := lower(query.ExecuteRequest("app", batch))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return sendable(request)
	}
	wantRefused := func(what string, err error, place, says string) {
		t.Helper()
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != ErrInvalid || failure.Outcome != NotApplied || failure.Place != place ||
			!strings.Contains(failure.Message, says) || !strings.Contains(failure.Message, "Transactional") {
			t.Errorf("%s: %v", what, err)
		}
	}
	for what, test := range wrong {
		read := test.read
		wantRefused(what, ask(what, alone(read)), `operation "next"`, test.says)
		wantRefused(what+" in a batch inside", ask(what, query.NewBatch().Add("outer", query.SubBatch(alone(read)))), `operation "outer.next"`, test.says)
		// Here the server takes it, or may never come to it.
		other := query.From("users").Limit(1)
		for where, batch := range map[string]query.Batch{
			"a transaction":                   alone(read).Transactional(),
			"a batch inside of a transaction": query.NewBatch().Transactional().Add("outer", query.SubBatch(alone(read))),
			"a transaction inside":            query.NewBatch().Add("outer", query.SubBatch(alone(read).Transactional())),
			"a loop":                          query.NewBatch().Add("outer", query.ForEach([]any{1}, "turn", alone(read))),
			"a condition":                     alone(read, query.When(query.Literal(1).Eq(1))),
			"a condition around":              query.NewBatch().Add("outer", query.SubBatch(alone(read)), query.When(query.Literal(1).Eq(1))),
			"an order of the operations":      query.NewBatch().Add("first", other).Add("next", read, query.DependsOn("first")),
			"a plan":                          alone(read.Explain()),
		} {
			if err := ask(what, batch); err != nil {
				t.Errorf("%s in %s: %v", what, where, err)
			}
		}
	}
	for what, read := range map[string]query.Query{
		"the right one": right, "another version of it": right.WithVersion(), "one without a key": query.From("users").Where(name.Eq("Bo")).CountTotal(),
		"an earlier moment": page.OrderBy(query.Field("age").Asc()).After("Ada", 1).AsOf(query.AtVersion(3)).CountTotal(),
		"a nested field":    query.From("users").OrderBy(query.Path("address", "city").Asc()).After("Paris").Limit(1),
	} {
		if err := ask(what, alone(read)); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// What a reference leads to may be left out, and then what needs it is left out too.
	if err := ask("a reference", query.NewBatch().Add("some", query.From("users"), query.When(query.Literal(1).Eq(2))).
		Add("next", right.Where(name.In(query.Result("some").Column(name))))); err != nil {
		t.Errorf("a condition with a reference: %v", err)
	}
	// A text says the same in other words, and a batch of an open transaction is one of its own.
	const text = `{"op": %q, "query_version": 5, "db": "app", %s"batch": {"id": 1, "queries": {"@next": {
		"from": "users", "where": null, "order_by": {"items": [{"field": "name", "direction": "asc"}]},
		"pagination": {"mode": "After", "key": %s, "limit": {"$u64": %q}}, "temporal": {"kind": "latest"}
	}}}}`
	wantRefused("a text", sendable(parse(t, fmt.Sprintf(text, "execute", "", `["Ada"]`, "0"))), `operation "next"`, "as far as a Limit says")
	wantRefused("a text without a key", sendable(parse(t, fmt.Sprintf(text, "execute", "", `[]`, "5"))), `operation "next"`, "has one field")
	for what, request := range map[string]string{
		"a right text":           fmt.Sprintf(text, "execute", "", `["Ada"]`, "5"),
		"a batch in transaction": fmt.Sprintf(text, "tx_execute", `"tx_handle": 7, `, `["Ada"]`, "0"),
	} {
		if err := sendable(parse(t, request)); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}
