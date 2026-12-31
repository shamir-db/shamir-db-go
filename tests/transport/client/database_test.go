// Package client_test runs the public client against a server within the test.
package client_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of wire-dictionary.json.
const (
	requestExecute      = 2
	requestCreateCursor = 17
	requestFetchNext    = 18

	replyBatch = 3
	replyError = 14

	opFrom      = 0
	opInsert    = 1
	opDump      = 60
	opTouch     = 61
	recordNames = 21
	recordFull  = 22

	faultInvalid       = 0
	faultUnknownID     = 1
	faultDictionary    = 2
	faultValidation    = 6
	faultDenied        = 3
	faultUnique        = 7
	faultInternal      = 10
	faultConflict      = 15
	faultReopen        = 17
	faultCursorExpired = 34
	faultBusy          = 70
)

// pong is the reply to a ping, and pingBody the ping.
var (
	pong     = []byte{0x00}
	pingBody = []byte{0x00}
)

func m(pairs ...any) msgpack.Map {
	out := msgpack.Map{}
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, msgpack.Entry{Key: unsigned(pairs[i]), Value: unsigned(pairs[i+1])})
	}
	return out
}

// unsigned lets a test write 3 for the uint64 that the wire has.
func unsigned(v any) any {
	if number, ok := v.(int); ok {
		return uint64(number)
	}
	return v
}

func member(v any, number int) any {
	entries, _ := v.(msgpack.Map)
	for _, entry := range entries {
		if entry.Key == any(uint64(number)) {
			return entry.Value
		}
	}
	return nil
}

// repository is one instance of a repository.
type repository struct {
	incarnation [16]byte
	names       []string
}

func (r *repository) id(name string) uint64 { return uint64(slices.Index(r.names, name) + 1) }

// register gives the id of a name, as a new writer would get it.
func (r *repository) register(name string) uint64 {
	if r.id(name) == 0 {
		r.names = append(r.names, name)
	}
	return r.id(name)
}

// database plays the dictionaries of one database, `app`, and leaves the rest to answer.
type database struct {
	// answer gives the reply to what is no operation of a dictionary. It runs on the
	// goroutine of the connection.
	answer func(a *asked) error
	// before, if it is set, runs before an operation of a dictionary. An error ends the
	// connection.
	before func(a *asked, event string) error

	mu    sync.Mutex
	repos map[string]*repository
	// refuse is the fault of every registration, when it is not zero.
	refuse int
	events []string
	made   byte
}

// asked is one request.
type asked struct {
	*peer.Session
	id   uint32
	kind uint64
	// members are those of the request.
	members any
	db      *database
}

func newDatabase(names ...string) *database {
	d := &database{repos: map[string]*repository{}}
	d.replace("main", names...)
	return d
}

// replace puts another instance in the place of a repository.
func (d *database) replace(name string, names ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.made++
	d.repos[name] = &repository{incarnation: [16]byte{15: d.made}, names: names}
}

func (d *database) note(event string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, event)
}

// seen are the events so far: "read main", "register main a b", and what the answers note.
func (d *database) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.events)
}

// id gives the id of a name in `main`.
func (d *database) id(name string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.repos["main"].register(name)
}

func (d *database) refuseNames(fault int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refuse = fault
}

// Handle is for peer.Server.
func (d *database) Handle(s *peer.Session, r peer.Request) error {
	if string(r.Body) == string(pingBody) {
		d.note("ping")
		return s.Reply(r.ID, pong)
	}
	decoded, err := wire.DecodeRequest(r.Body)
	if err != nil {
		return err
	}
	entries, _ := decoded.(msgpack.Map)
	if len(entries) != 1 {
		return fmt.Errorf("a request without members: %v", decoded)
	}
	a := &asked{Session: s, id: r.ID, kind: entries[0].Key.(uint64), members: entries[0].Value, db: d}
	if a.kind == requestExecute {
		queries, _ := member(a.batch(), 7).(msgpack.Map)
		if len(queries) == 1 {
			operation, _ := member(queries[0].Value, 0).(msgpack.Map)
			if kind := operation[0].Key; kind == any(uint64(opDump)) || kind == any(uint64(opTouch)) {
				return d.ofNames(a, kind == any(uint64(opTouch)), operation[0].Value)
			}
		}
	}
	if stale := d.stale(a); stale != nil {
		return a.reply(stale)
	}
	d.mu.Lock()
	answer := d.answer
	d.mu.Unlock()
	if answer == nil {
		return a.reply(batch(m(1, []any{})))
	}
	return answer(a)
}

// swap changes how requests are answered while the server is at work.
func (d *database) swap(answer func(a *asked) error) (before func(a *asked) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	before, d.answer = d.answer, answer
	return before
}

// ofNames answers an operation of a dictionary.
func (d *database) ofNames(a *asked, registers bool, operation any) error {
	name, _ := member(operation, 0).(string)
	event, names := "read "+name, []any(nil)
	if registers {
		event = "register " + name
		names, _ = member(operation, 1).([]any)
		for _, name := range names {
			event += " " + name.(string)
		}
	}
	if d.before != nil {
		if err := d.before(a, event); err != nil {
			return err
		}
	}
	return a.reply(d.answerNames(event, registers, name, names, operation))
}

func (d *database) answerNames(event string, registers bool, name string, names []any, operation any) any {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, event)
	repo := d.repos[name]
	if repo == nil {
		return refusal(faultInvalid)
	}
	if fence, given := member(operation, 2).([]byte); given && string(fence) != string(repo.incarnation[:]) {
		return refusal(faultDictionary)
	}
	entries, kind := []any{}, opDump
	switch since, isDelta := member(operation, 1).(uint64); {
	case registers && d.refuse != 0:
		return refusal(d.refuse)
	case registers:
		kind = opTouch
		for _, name := range names {
			entries = append(entries, repo.register(name.(string)))
		}
	default:
		for i, name := range repo.names {
			if id := uint64(i + 1); !isDelta || id > since {
				entries = append(entries, []any{id, name})
			}
		}
	}
	return batch(m(1, []any{m(recordNames, m(0, kind, 1, repo.incarnation[:], 2, len(repo.names), 3, entries))}))
}

// stale refuses a request with the dictionary of a former instance, before anything runs.
func (d *database) stale(a *asked) any {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, item := range a.scopes() {
		scope := item.([]any)
		repo := d.repos[scope[0].(string)]
		if repo == nil || string(scope[1].([]byte)) != string(repo.incarnation[:]) {
			d.events = append(d.events, "stale "+scope[0].(string))
			return refusal(faultDictionary)
		}
	}
	return nil
}

func (a *asked) batch() any { return member(a.members, 2) }

func (a *asked) scopes() []any {
	var scopes any
	switch a.kind {
	case requestExecute:
		scopes = member(a.batch(), 13)
	case requestCreateCursor:
		scopes = member(a.members, 4)
	}
	list, _ := scopes.([]any)
	return list
}

// batchID tells the requests of one test apart.
func (a *asked) batchID() uint64 {
	id, _ := member(a.batch(), 0).(uint64)
	return id
}

func (a *asked) reply(tree any) error {
	body, err := msgpack.Encode(tree)
	if err != nil {
		// An error would only end the connection, and the test would take that for a cut.
		panic(fmt.Sprintf("the test makes a reply that can not be written: %v", err))
	}
	return a.Reply(a.id, body)
}

// batch is the reply to a batch with one result for each of its operations.
func batch(results ...any) any {
	bySlot, plan := msgpack.Map{}, []any{}
	for i, result := range results {
		bySlot = append(bySlot, msgpack.Entry{Key: uint64(i), Value: result})
		plan = append(plan, uint64(i))
	}
	return m(replyBatch, m(0, m(0, 1, 1, bySlot, 2, []any{plan}, 4, 5)))
}

func refusal(code int) any { return m(replyError, m(0, code)) }

const someID = "8C2kCzsB2fJy9MiZos1mS"

// row is a stored record: {id of a field: value}.
func row(id string, fields ...any) any {
	record := msgpack.Map{}
	for i := 0; i < len(fields); i += 2 {
		record = append(record, msgpack.Entry{Key: ids.FieldKey(fields[i].(uint64)), Value: unsigned(fields[i+1])})
	}
	return m(recordFull, m(0, msgpack.Packed{Value: record}, 1, id))
}

// patience is how long a test waits for what must happen. It passes only when something is
// broken.
const patience = 20 * time.Second

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	return ctx
}

// serve starts a server with these answers, over TCP without TLS.
func serve(t testing.TB, d *database, change ...func(s *peer.Server)) (*peer.Server, string) {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = d.Handle
	for _, change := range change {
		change(server)
	}
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	return server, l.Endpoint.String()
}

// open connects with the login key: no Argon2id for each test.
func open(t testing.TB, server *peer.Server, addr string, options ...shamir.Option) *shamir.Client {
	t.Helper()
	options = append([]shamir.Option{shamir.WithPin(shamir.Pin(server.Pin()))}, options...)
	client, err := shamir.Open(patient(t), addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()), options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })
	return client
}

func start(t testing.TB, d *database, options ...shamir.Option) (*shamir.Client, *peer.Server) {
	t.Helper()
	server, addr := serve(t, d)
	return open(t, server, addr, options...), server
}

func wantSeen(t testing.TB, d *database, want ...string) {
	t.Helper()
	if got := d.seen(); !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

// wantError checks the code and the outcome of an error, and that it says something.
func wantError(t testing.TB, what string, err error, code shamir.Code, outcome shamir.Outcome) *shamir.Error {
	t.Helper()
	var failure *shamir.Error
	switch {
	case !errors.As(err, &failure):
		t.Errorf("%s: got %v, want a *shamir.Error with %s", what, err, code)
		return &shamir.Error{Code: "none", Message: "there was no *shamir.Error"}
	case !errors.Is(err, code) || failure.Outcome != outcome:
		t.Errorf("%s: got %v, want %s with the outcome %s", what, err, code, outcome)
	case failure.Code == "" || failure.Message == "":
		t.Errorf("%s: the error says nothing: %#v", what, failure)
	}
	return failure
}

// Numbers of what belongs to a session: transactions, cursors, the journal, subscriptions.
const (
	requestBegin    = 4
	requestInTx     = 5
	requestCommit   = 6
	requestRollback = 7
	requestCancel   = 19

	replyOpened     = 15
	replyInTx       = 16
	replyCommitted  = 17
	replyRolledBack = 18
	replyPage       = 22
	replyClosed     = 23

	opChanges     = 64
	opSubscribe   = 68
	opUnsubscribe = 69

	faultUnsupported  = 9
	faultUnknownTable = 40
	faultTxNotFound   = 72
	faultLockTimeout  = 76
	faultTxOpen       = 103
	faultRollbackOnly = 111
)

// arrives waits for a word that has to come. When it does not, the test ends and says so.
func arrives[T any](t testing.TB, what string, from <-chan T) T {
	t.Helper()
	select {
	case got := <-from:
		return got
	case <-time.After(patience):
		t.Fatalf("waited in vain for %s", what)
		panic("not reached")
	}
}

// operation is the one operation of a batch: its number and its members.
func (a *asked) operation() (number uint64, members any) {
	queries, _ := member(a.batch(), 7).(msgpack.Map)
	if len(queries) != 1 {
		return 0, nil
	}
	operation, _ := member(queries[0].Value, 0).(msgpack.Map)
	if len(operation) != 1 {
		return 0, nil
	}
	number, _ = operation[0].Key.(uint64)
	return number, operation[0].Value
}

// ledger plays the transactions of a session, which has one at a time. The database notes
// what it was asked: "begin 1", "batch in 1", "commit 1", "rollback 1".
type ledger struct {
	d *database
	// begin, batch, commit and rollback answer in its place, unless they give nil. An error
	// ends the connection, and a transaction that is open stays so.
	begin, batch, commit, rollback func(a *asked) (any, error)
	// occupied runs before a transaction is refused because of another one.
	occupied func()

	mu         sync.Mutex
	last, open uint64
}

func playTransactions(d *database) *ledger {
	l := &ledger{d: d}
	d.answer = l.answer
	return l
}

func (l *ledger) answer(a *asked) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	number := func(at int) uint64 {
		handle, _ := member(a.members, at).(uint64)
		return handle
	}
	var own func(a *asked) (any, error)
	var handle uint64
	var word string
	var reply any
	switch a.kind {
	case requestBegin:
		if l.open != 0 {
			if l.d.note("begin refused"); l.occupied != nil {
				l.occupied()
			}
			return a.reply(refusal(faultTxOpen))
		}
		l.last++
		l.open = l.last
		handle, word, own = l.open, "begin", l.begin
		reply = m(replyOpened, m(0, l.open, 1, 40, 2, "snapshot"))
	case requestInTx:
		handle, word, own = number(2), "batch in", l.batch
		reply = m(replyInTx, m(0, m(0, 1, 1, m(0, m(1, []any{row(someID, uint64(1), "Ada")})), 2, []any{[]any{uint64(0)}}, 4, 5)))
	case requestCommit:
		handle, word, own = number(3), "commit", l.commit
		reply = m(replyCommitted, m(0, committed(handle, 0)))
	case requestRollback:
		handle, word, own = number(1), "rollback", l.rollback
		reply = m(replyRolledBack, m(0, handle))
	default:
		return a.reply(batch(m(1, []any{})))
	}
	l.d.note(fmt.Sprintf("%s %d", word, handle))
	if handle != l.open {
		return a.reply(refusal(faultTxNotFound))
	}
	if own != nil {
		if other, err := own(a); err != nil {
			return err
		} else if other != nil {
			reply = other
		}
	}
	if (a.kind == requestCommit || a.kind == requestRollback) && !isRefused(reply, faultRollbackOnly) {
		l.open = 0
	}
	return a.reply(reply)
}

// committed is the end of a transaction in effect. visibility 0 is `visible`.
func committed(id uint64, visibility any) any {
	return m(0, id, 1, 0, 5, 40, 6, 41, 7, true, 8, visibility)
}

// aborted is the end of a transaction for a fault, as the reply to its commit.
func aborted(id uint64, fault int) any {
	return m(replyCommitted, m(0, m(0, id, 1, 1, 2, m(0, fault), 3, fault)))
}

func isRefused(reply any, fault int) bool {
	return member(member(reply, replyError), 0) == any(uint64(fault))
}

// Callback errors keep the outcome of the operation that made them.
func TestTransactCallbackOutcomes(t *testing.T) {
	applied := &shamir.Error{Code: "external", Message: "external", Outcome: shamir.Applied}
	wrapped := fmt.Errorf("wrapped: %w", applied)
	for _, test := range []struct {
		name    string
		setup   func(*ledger)
		run     func(context.Context, *shamir.Tx) error
		called  bool
		code    shamir.Code
		outcome shamir.Outcome
		exact   error
	}{
		{"malformed begin", func(l *ledger) {
			l.begin = func(*asked) (any, error) { return m(replyOpened, m(0, "bad", 1, 40, 2, "snapshot")), nil }
		}, func(context.Context, *shamir.Tx) error { return nil }, false, shamir.ErrProtocol, shamir.NotApplied, nil},
		{"misfit", nil, func(ctx context.Context, tx *shamir.Tx) error {
			result, err := tx.Run(ctx, users("name"))
			if err != nil {
				return err
			}
			_, err = shamir.Decode[struct {
				Name int `shamir:"name"`
			}](result)
			return err
		}, true, shamir.ErrDecode, shamir.NotApplied, nil},
		{"missing record", func(l *ledger) {
			l.batch = func(*asked) (any, error) {
				return m(replyInTx, m(0, m(0, 1, 1, m(0, m(1, []any{})), 2, []any{[]any{uint64(0)}}, 4, 5))), nil
			}
		}, func(ctx context.Context, tx *shamir.Tx) error {
			result, err := tx.Run(ctx, users("name"))
			if err != nil {
				return err
			}
			_, err = shamir.Decode[struct{}](result)
			return err
		}, true, shamir.ErrNotFound, shamir.NotApplied, nil},
		{"missing alias", nil, func(ctx context.Context, tx *shamir.Tx) error {
			results, err := tx.Execute(ctx, query.NewBatch().Add("a", users("name")))
			if err != nil {
				return err
			}
			_, err = shamir.Decode[struct{}](results.Get("missing"))
			return err
		}, true, shamir.ErrDecode, shamir.OutcomeUnknown, nil},
		{"admin", nil, func(ctx context.Context, tx *shamir.Tx) error {
			result, err := tx.Run(ctx, ddl.CreateTable("new"))
			if err != nil {
				return err
			}
			_, err = shamir.Decode[int](result)
			return err
		}, true, shamir.ErrDecode, shamir.Applied, nil},
		{"mixed", func(l *ledger) { l.batch = func(*asked) (any, error) { return m(replyInTx, m(0, "bad")), nil } }, func(ctx context.Context, tx *shamir.Tx) error {
			_, err := tx.Execute(ctx, query.NewBatch().Add("admin", ddl.CreateTable("new")).Add("write", query.Insert("users", map[string]any{"name": "Ada"})))
			return err
		}, true, shamir.ErrProtocol, shamir.OutcomeUnknown, nil},
		{"external applied", nil, func(context.Context, *shamir.Tx) error { return applied }, true, "", shamir.OutcomeUnknown, applied},
		{"wrapped external", nil, func(context.Context, *shamir.Tx) error { return wrapped }, true, "", shamir.OutcomeUnknown, wrapped},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			if test.setup != nil {
				test.setup(l)
			}
			client, _ := start(t, d)
			called := false
			_, err := client.Transact(patient(t), "app", func(ctx context.Context, tx *shamir.Tx) error { called = true; return test.run(ctx, tx) })
			if called != test.called {
				t.Errorf("callback ran %v, want %v", called, test.called)
			}
			if test.exact != nil {
				if err != test.exact {
					t.Errorf("got %v, want the same error %v", err, test.exact)
				}
				return
			}
			wantError(t, test.name, err, test.code, test.outcome)
		})
	}
}

// FetchTx decodes the result of an operation in the transaction it is given.
func TestFetchTx(t *testing.T) {
	d := newDatabase("name")
	playTransactions(d)
	client, _ := start(t, d)
	type user struct {
		Name string `shamir:"name"`
	}
	_, err := client.Transact(patient(t), "app", func(ctx context.Context, tx *shamir.Tx) error {
		got, err := shamir.FetchTx[user](ctx, tx, users("name"))
		if err == nil && got.Name != "Ada" {
			t.Errorf("got %+v", got)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d, "begin 1", "read main", "batch in 1", "commit 1")
}

func TestFetchTxWithoutARecordInATransaction(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	l.batch = func(*asked) (any, error) {
		return m(replyInTx, m(0, m(0, 1, 1, m(0, m(1, []any{})), 2, []any{[]any{uint64(0)}}, 4, 5))), nil
	}
	client, _ := start(t, d)
	_, err := client.Transact(patient(t), "app", func(ctx context.Context, tx *shamir.Tx) error {
		_, err := shamir.FetchTx[struct {
			Name string `shamir:"name"`
		}](ctx, tx, users("name"))
		return err
	})
	wantError(t, "a transaction fetch with no record", err, shamir.ErrNotFound, shamir.NotApplied)
	wantSeen(t, d, "begin 1", "read main", "batch in 1", "rollback 1")
}

func TestFetchTxWithAMisfitInATransaction(t *testing.T) {
	d := newDatabase("name")
	playTransactions(d)
	client, _ := start(t, d)
	_, err := client.Transact(patient(t), "app", func(ctx context.Context, tx *shamir.Tx) error {
		_, err := shamir.FetchTx[struct {
			Name int `shamir:"name"`
		}](ctx, tx, users("name"))
		return err
	})
	wantError(t, "a transaction fetch with a misfit", err, shamir.ErrDecode, shamir.NotApplied)
	wantSeen(t, d, "begin 1", "read main", "batch in 1", "rollback 1")
}

// A request about a transaction is refused, or the server fails over it, and mostly nobody waits
// for that any more. What it proves decides how the next transaction begins, and there is a next
// one in any case.
func TestRefusalsAroundATransaction(t *testing.T) {
	refused := func(code string) func(l *ledger, a *asked) error {
		return func(_ *ledger, a *asked) error { return a.Refuse(a.id, code) }
	}
	const noRoom, failure = "rate_limited", "internal_error"
	for name, test := range map[string]struct {
		prior  bool
		kind   uint64
		answer func(l *ledger, a *asked) error
		// code is that of a refusal that its caller still hears.
		code shamir.Code
		// want is what the server sees from the answer on.
		want string
	}{
		"an opening without room": {kind: requestBegin, answer: refused(noRoom), want: "begin 1, rollback 1"},
		"an opening that fails":   {kind: requestBegin, answer: refused(failure), want: "begin 1, rollback 1"},
		"an opening that fails and has opened one": {kind: requestBegin, answer: func(l *ledger, a *asked) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.last, l.open = 1, 1
			times := 0
			l.occupied = func() {
				if times++; times == 2 {
					l.open = 0
				}
			}
			return a.Refuse(a.id, failure)
		}, want: "begin refused, begin refused, begin 2, rollback 2"},
		"still open after a loss": {prior: true, kind: requestBegin, answer: func(_ *ledger, a *asked) error {
			return a.reply(refusal(faultTxOpen))
		}, want: "begin refused, begin 2, rollback 2"},
		"no room after a loss":          {prior: true, kind: requestBegin, answer: refused(noRoom), want: "begin refused, begin 2, rollback 2"},
		"an opening that fails at once": {kind: requestBegin, answer: refused(failure), code: failure, want: "begin 1, rollback 1"},
		"a commit without room":         {kind: requestCommit, answer: refused(noRoom), want: "rollback 1, begin 2, rollback 2"},
		"a commit that fails":           {kind: requestCommit, answer: refused(failure), want: "rollback 1, begin 2, rollback 2"},
		"a commit that fails at once":   {kind: requestCommit, answer: refused(failure), code: failure, want: "rollback 1, begin 2, rollback 2"},
		"a commit that only a rollback can follow": {kind: requestCommit, answer: func(l *ledger, a *asked) error {
			l.commit = func(*asked) (any, error) { return refusal(faultRollbackOnly), nil }
			return l.answer(a)
		}, want: "commit 1, rollback 1, begin 2, rollback 2"},
		"a commit that is carried out":  {kind: requestCommit, answer: (*ledger).answer, want: "commit 1, begin 2, rollback 2"},
		"a rollback without room":       {kind: requestRollback, answer: refused(noRoom), want: "rollback 1, begin 2, rollback 2"},
		"a rollback that fails":         {kind: requestRollback, answer: refused(failure), want: "rollback 1, begin 2, rollback 2"},
		"a rollback that fails at once": {kind: requestRollback, answer: refused(failure), code: failure, want: "rollback 1, begin 2, rollback 2"},
	} {
		t.Run(name, func(t *testing.T) {
			// A rollback has two seconds in any case.
			t.Parallel()
			d := newDatabase("name")
			l := playTransactions(d)
			reached := make(chan struct{}, 1)
			var waiting *asked
			prior := test.prior
			d.answer = func(a *asked) error {
				if prior && a.kind == requestBegin {
					prior = false
					l.mu.Lock()
					l.last, l.open = 1, 1
					l.occupied = func() { l.open = 0 }
					l.mu.Unlock()
					return a.Refuse(a.id, failure)
				}
				switch {
				case a.kind == test.kind && waiting == nil:
					waiting = a
					reached <- struct{}{}
					if test.code != "" {
						return test.answer(l, a)
					}
					return nil
				case a.kind == requestExecute:
					// The word that the late answer can go.
					return errors.Join(test.answer(l, waiting), a.reply(batch(m(1, []any{}))))
				}
				return l.answer(a)
			}
			client, _ := start(t, d)
			if test.prior {
				_, err := client.Begin(patient(t), "app")
				wantError(t, name, err, failure, shamir.NotApplied)
			}
			var tx *shamir.Tx
			if test.kind != requestBegin {
				tx = mustBegin(t, client)
			}
			ctx, cancel := context.WithCancel(patient(t))
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				var err error
				switch test.kind {
				case requestBegin:
					_, err = client.Begin(ctx, "app")
				case requestCommit:
					_, err = tx.Commit(ctx)
				case requestRollback:
					err = tx.Rollback(ctx)
				}
				ended <- err
			}()
			peer.Soon(t, "the request at the server", reached)
			code, outcome := test.code, shamir.NotApplied
			if test.kind == requestCommit {
				outcome = shamir.OutcomeUnknown
			}
			if code == "" {
				code = shamir.ErrCanceled
				cancel()
			}
			wantError(t, name, peer.Soon(t, "the end of the call", ended), code, outcome)
			before := len(d.seen())
			if test.code == "" {
				if _, err := client.Execute(patient(t), "app", inBatch["read"]); err != nil {
					t.Fatal(err)
				}
			}
			if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			seen := slices.DeleteFunc(d.seen()[before:], func(event string) bool { return event == "read main" })
			if got := strings.Join(seen, ", "); got != test.want {
				t.Errorf("the server saw %q, want %q", got, test.want)
			}
		})
	}
}
