package client_test

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

func inserted() query.InsertOp { return query.Insert("users", map[string]any{"name": "Ada"}) }

// inBatch gives requests that take effect in different ways.
var inBatch = map[string]query.Batch{
	"read":        query.NewBatch().Add("a", users("name")),
	"write":       query.NewBatch().Add("a", inserted()),
	"writes":      query.NewBatch().Add("a", inserted()).Add("b", inserted()),
	"transaction": query.NewBatch().Transactional().Add("a", inserted()).Add("b", inserted()),
	"function":    query.NewBatch().Add("a", query.Call("pay")),
}

// What each class of codes proves, for each way to take effect.
func TestOutcomesOfRefusals(t *testing.T) {
	const (
		unknown = shamir.OutcomeUnknown
		none    = shamir.NotApplied
	)
	var code atomic.Int64
	d := newDatabase("name")
	d.answer = func(a *asked) error { return a.reply(refusal(int(code.Load()))) }
	client, _ := start(t, d)
	for _, test := range []struct {
		request string
		code    int
		name    shamir.Code
		outcome shamir.Outcome
		again   bool
	}{
		{"read", faultInternal, "internal", none, false},
		{"read", faultBusy, shamir.ErrServerBusy, none, true},
		{"write", faultUnique, shamir.ErrUniqueViolation, none, false},
		{"write", faultInternal, "internal", unknown, false},
		{"write", faultReopen, "wal_requires_reopen", unknown, false},
		{"write", faultConflict, shamir.ErrTransactionConflict, none, true},
		{"writes", faultUnique, shamir.ErrUniqueViolation, unknown, false},
		{"writes", faultConflict, shamir.ErrTransactionConflict, unknown, false},
		{"writes", 79, shamir.ErrPermissionDenied, none, false},
		{"transaction", faultUnique, shamir.ErrUniqueViolation, none, false},
		{"transaction", faultConflict, shamir.ErrTransactionConflict, none, true},
		{"transaction", faultReopen, "wal_requires_reopen", unknown, false},
		{"function", faultUnique, shamir.ErrUniqueViolation, unknown, false},
		{"write", 31, "write_committed_visibility_pending", shamir.Applied, false},
		// A code of a newer server.
		{"write", 900, "unknown_fault(900)", unknown, false},
		{"read", 900, "unknown_fault(900)", none, false},
	} {
		code.Store(int64(test.code))
		_, err := client.Execute(patient(t), "app", inBatch[test.request])
		failure := wantError(t, test.request+" refused with "+string(test.name), err, test.name, test.outcome)
		if failure.Retryable != test.again {
			t.Errorf("%s refused with %s: retryable is %v", test.request, test.name, failure.Retryable)
		}
		if failure.Fault == nil || failure.Fault.Code != test.name {
			t.Errorf("%s refused with %s: the fault is %+v", test.request, test.name, failure.Fault)
		}
	}
	// The server sends a code alone where it has no more to say. The words of the client say
	// then what may be meant and where the reason stands.
	code.Store(faultValidation)
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	failure := wantError(t, "a refusal without a detail", err, shamir.ErrValidation, none)
	for _, words := range []string{"a rule of the table", "a limit of the batch", "its log has the reason"} {
		if !strings.Contains(failure.Message, words) {
			t.Errorf("the message does not say %q: %q", words, failure.Message)
		}
	}
}

// The server answers a transaction that was rolled back like a success.
func TestATransactionThatWasRolledBack(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		transaction := m(0, 9, 1, 1, 2, m(0, faultUnique, 2, 0, 3, []any{d.id("name")}), 5, 41)
		return a.reply(m(replyBatch, m(0, m(0, 1, 1, m(), 2, []any{}, 4, 5, 5, transaction))))
	}
	client, _ := start(t, d)
	_, err := client.Execute(patient(t), "app", inBatch["transaction"])
	failure := wantError(t, "a transaction that was rolled back", err, shamir.ErrUniqueViolation, shamir.NotApplied)
	if failure.Place != `field "name"` {
		t.Errorf("the place is %q", failure.Place)
	}
	if got := failure.Transaction; got == nil || got.ID != 9 || got.Status != "aborted" || got.SnapshotVersion != 41 {
		t.Errorf("the transaction is %+v", got)
	}
	text, err := client.DoNamed(patient(t), []byte(`{
		"op": "execute", "query_version": 5, "db": "app",
		"batch": {"id": 1, "transactional": true, "queries": {"a": {"insert_into": "users", "values": [{"name": "Ada"}]}}}
	}`))
	wantError(t, "the same as a text", err, shamir.ErrUniqueViolation, shamir.NotApplied)
	const want = `{"kind":"error","code":"unique_violation","message":"Unique violation","outcome":"not_applied","retryable":false,` +
		`"details":[{"code":"unique_violation","repo":"main","path":["name"]}],` +
		`"fault":{"code":"unique_violation","repo":"main","path":["name"]},` +
		`"transaction":{"tx_id":9,"status":"aborted","reason":"unique_violation","snapshot_version":41}}`
	if string(text) != want {
		t.Errorf("got  %s\nwant %s", text, want)
	}
}

func TestThePlaceOfAFault(t *testing.T) {
	d := newDatabase("address", "city")
	d.answer = func(a *asked) error {
		// Two fields of the third record: {0: validation, 5: 2, 10: [...]}.
		missing := m(0, 86, 2, 0, 3, []any{uint64(1), uint64(2)})
		long := m(0, 92, 2, 0, 3, []any{uint64(1)})
		return a.reply(m(replyError, m(0, 6, 5, 2, 10, []any{missing, long})))
	}
	client, _ := start(t, d)
	_, err := client.Run(patient(t), "app", query.Insert("users", map[string]any{"address": map[string]any{"city": "Paris"}}))
	failure := wantError(t, "two refused fields", err, shamir.ErrValidation, shamir.NotApplied)
	const message = `Validation failed: missing_required (field "address.city"), too_long (field "address")`
	if failure.Place != "record 2" || failure.Message != message {
		t.Errorf("the place is %q, the message %q", failure.Place, failure.Message)
	}
	if !errors.Is(err, shamir.Code("too_long")) || strings.Contains(err.Error(), "Paris") {
		t.Errorf("the error is %v", err)
	}
}

func TestACutAtEachMoment(t *testing.T) {
	for name, test := range map[string]struct {
		request string
		cut     func(a *asked) error
		outcome shamir.Outcome
		again   bool
	}{
		"before the reply to a write": {"write", func(a *asked) error { a.Cut(); return errCut }, shamir.OutcomeUnknown, false},
		"before the reply to a read":  {"read", func(a *asked) error { a.Cut(); return errCut }, shamir.NotApplied, true},
		"within the reply to a write": {"write", func(a *asked) error {
			// The length of a frame, and not all of it.
			_ = a.WriteRaw(append(binary.BigEndian.AppendUint32(nil, 100), 0x93, 0x01))
			a.Cut()
			return errCut
		}, shamir.OutcomeUnknown, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			var requests atomic.Int32
			d.answer = func(a *asked) error {
				if requests.Add(1) == 1 {
					return test.cut(a)
				}
				return a.reply(batch(m(1, []any{})))
			}
			client, server := start(t, d)
			_, err := client.Execute(patient(t), "app", inBatch[test.request])
			failure := wantError(t, name, err, shamir.ErrConnection, test.outcome)
			if failure.Retryable != test.again {
				t.Errorf("retryable is %v", failure.Retryable)
			}
			if sent := requests.Load(); sent != 1 {
				t.Errorf("the request was sent %d times", sent)
			}
			// The next one opens another connection and continues the session.
			if _, err := client.Execute(patient(t), "app", inBatch[test.request]); err != nil {
				t.Fatal(err)
			}
			if got := server.Events(); len(got) != 2 || got[1] != "reconnect" {
				t.Errorf("the server saw %q", got)
			}
			// The names are those of before.
			wantSeen(t, d, "read main")
		})
	}
}

var errCut = errors.New("cut")

// A connection that has broken before the request is no concern of it: another one is
// opened. One that breaks while the request is written leaves its outcome unknown.
func TestACutBeforeAndWithinTheWrite(t *testing.T) {
	d := newDatabase("name")
	var gone atomic.Bool
	reached, writing := make(chan struct{}, 1), make(chan struct{})
	d.answer = func(a *asked) error {
		if gone.Load() {
			return a.reply(batch(m(1, []any{})))
		}
		reached <- struct{}{}
		peer.Held(writing)
		// The client is in the middle of a request that is larger than what the systems
		// keep for both sides.
		err := a.ReadPart(1 << 20)
		gone.Store(true)
		a.Cut()
		return errors.Join(err, errCut)
	}
	client, server := start(t, d)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := client.Execute(patient(t), "app", inBatch["write"])
		first <- err
	}()
	peer.Soon(t, "the first write at the server", reached)
	go func() {
		large := query.Insert("users", map[string]any{"name": make([]byte, 15<<20)})
		_, err := client.Run(patient(t), "app", large)
		second <- err
	}()
	close(writing)
	wantError(t, "a write that is at work", peer.Soon(t, "the error of the first write", first), shamir.ErrConnection, shamir.OutcomeUnknown)
	wantError(t, "a write that was not written to its end", peer.Soon(t, "the error of the second write", second), shamir.ErrConnection, shamir.OutcomeUnknown)
	// The connection is gone when the next request comes.
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Errorf("a write after the cut: %v", err)
	}
	if got := server.Events(); len(got) != 2 || got[1] != "reconnect" {
		t.Errorf("the server saw %q", got)
	}
}

// The reply is there and has an id of another writer, and the connection breaks while its
// name is read. The write is in effect all the same.
func TestACutWhileTheReplyIsNamed(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		return a.reply(batch(m(1, []any{row(someID, uint64(1), "Ada", d.id("age"), 37)})))
	}
	reads := 0
	d.before = func(a *asked, _ string) error {
		if reads++; reads == 1 {
			return nil
		}
		a.Cut()
		return errCut
	}
	client, _ := start(t, d)
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	failure := wantError(t, "a reply without its names", err, shamir.ErrConnection, shamir.Applied)
	if failure.Retryable {
		t.Error("a write that is in effect must not be sent again")
	}
	if !strings.Contains(failure.Message, "field names") {
		t.Errorf("the error does not say what was cut: %q", failure.Message)
	}
}

// Bytes that no server sends: the client says what it knows of the request, and works on.
func TestADamagedReply(t *testing.T) {
	d := newDatabase("name")
	body := []byte{0xc1}
	d.answer = func(a *asked) error { return a.Reply(a.id, body) }
	client, server := start(t, d)
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	wantError(t, "a reply that is no MessagePack", err, shamir.ErrProtocol, shamir.OutcomeUnknown)
	_, err = client.Execute(patient(t), "app", inBatch["read"])
	wantError(t, "the same for a read", err, shamir.ErrProtocol, shamir.NotApplied)
	d.swap(nil)
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Errorf("the next request: %v", err)
	}
	// A frame that says that it is larger than any other ends the connection.
	d.swap(func(a *asked) error { return a.WriteRaw(binary.BigEndian.AppendUint32(nil, 1<<30)) })
	_, err = client.Execute(patient(t), "app", inBatch["write"])
	wantError(t, "a reply without a limit", err, shamir.ErrProtocol, shamir.OutcomeUnknown)
	d.swap(nil)
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Errorf("the request after it: %v", err)
	}
	if got := server.Events(); len(got) != 2 {
		t.Errorf("the server saw %q", got)
	}
}

// A connection that breaks while the names are learned leaves nothing of the request.
func TestACutWhileLearning(t *testing.T) {
	d := newDatabase("name")
	var cut atomic.Bool
	d.before = func(a *asked, _ string) error {
		if cut.Swap(true) {
			return nil
		}
		a.Cut()
		return errCut
	}
	d.answer = func(a *asked) error {
		d.note("request")
		return a.reply(batch(m(1, []any{})))
	}
	client, _ := start(t, d)
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	failure := wantError(t, "a cut while the names are read", err, shamir.ErrConnection, shamir.NotApplied)
	if !failure.Retryable || !strings.Contains(failure.Message, `"main"`) {
		t.Errorf("the error is %+v", failure)
	}
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d, "read main", "request")
}

// The connection breaks while two requests wait for the same names: neither was sent, and
// both may be sent again.
func TestACutWhileTwoWaitForNames(t *testing.T) {
	d := newDatabase("name")
	release := make(chan struct{})
	var cut atomic.Bool
	d.before = func(a *asked, _ string) error {
		if cut.Swap(true) {
			return nil
		}
		peer.Held(release)
		a.Cut()
		return errCut
	}
	client, _ := start(t, d)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := client.Execute(patient(t), "app", inBatch["write"])
			errs <- err
		}()
	}
	wantWaiting(t, waitsForNames, 2)
	close(release)
	for range 2 {
		err := peer.Soon(t, "the error of a write", errs)
		if failure := wantError(t, "a write whose names were cut off", err, shamir.ErrConnection, shamir.NotApplied); !failure.Retryable {
			t.Errorf("another try is of use: %v", failure)
		}
	}
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Errorf("the next request: %v", err)
	}
}

func TestTheEndOfAContext(t *testing.T) {
	d := newDatabase("name")
	reached, release := make(chan struct{}, 2), make(chan struct{})
	d.answer = func(a *asked) error {
		if a.batchID() == 1 {
			reached <- struct{}{}
			peer.Held(release)
		}
		return a.reply(batch(m(1, []any{})))
	}
	client, server := start(t, d)
	// Learned before, so that the request itself is what waits.
	if _, err := client.Execute(patient(t), "app", inBatch["read"].ID(2)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(patient(t))
	failed := make(chan error, 1)
	go func() {
		_, err := client.Execute(ctx, "app", inBatch["write"])
		failed <- err
	}()
	peer.Soon(t, "the write at the server", reached)
	cancel()
	err := peer.Soon(t, "the error of the write", failed)
	wantError(t, "a write that nobody waits for", err, shamir.ErrCanceled, shamir.OutcomeUnknown)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the cause is lost: %v", err)
	}
	// The same connection goes on, and the late reply hurts nobody.
	close(release)
	if _, err := client.Execute(patient(t), "app", inBatch["read"].ID(2)); err != nil {
		t.Fatal(err)
	}
	if got := server.Events(); len(got) != 1 {
		t.Errorf("the server saw %q", got)
	}
	_, err = client.Execute(ctx, "app", inBatch["write"])
	wantError(t, "a context that has ended", err, shamir.ErrCanceled, shamir.NotApplied)
}

// A request without a deadline gets the one of the client.
func TestTheDeadlineOfTheClient(t *testing.T) {
	d := newDatabase("name")
	reached := make(chan struct{}, 1)
	d.answer = func(a *asked) error {
		if a.batchID() == 1 {
			// It is never answered.
			reached <- struct{}{}
			return nil
		}
		return a.reply(batch(m(1, []any{})))
	}
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Request: 100 * time.Millisecond}))
	// Learned before, so that the request itself is what waits.
	if _, err := client.Execute(patient(t), "app", inBatch["write"].ID(2)); err != nil {
		t.Fatal(err)
	}
	_, err := client.Execute(context.Background(), "app", inBatch["write"])
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, shamir.ErrCanceled) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a request that takes too long: %v", err)
	}
	if failure.Outcome == shamir.OutcomeUnknown {
		peer.Soon(t, "the request at the server", reached)
	} else if failure.Outcome != shamir.NotApplied {
		t.Errorf("the outcome is %v", failure.Outcome)
	}
}

func TestRetries(t *testing.T) {
	d := newDatabase("name")
	var requests atomic.Int32
	d.answer = func(a *asked) error {
		switch requests.Add(1) {
		case 1:
			return a.reply(refusal(faultBusy))
		case 2:
			return a.Refuse(a.id, "rate_limited")
		}
		return a.reply(batch(m(1, []any{})))
	}
	// One for the server that is busy. A second without room is not counted.
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Retries: 1}))
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Fatal(err)
	}
	if sent := requests.Load(); sent != 3 {
		t.Errorf("the request was sent %d times", sent)
	}
	// The default is no second try.
	requests.Store(0)
	client, _ = start(t, d)
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	if failure := wantError(t, "a server that is busy", err, shamir.ErrServerBusy, shamir.NotApplied); !failure.Retryable {
		t.Error("the error does not say that another try may help")
	}
	if sent := requests.Load(); sent != 1 {
		t.Errorf("the request was sent %d times", sent)
	}
}

// A request that may have run is not sent again, whatever Retries says.
func TestNoRetryOfWhatMayHaveRun(t *testing.T) {
	d := newDatabase("name")
	var requests atomic.Int32
	d.answer = func(a *asked) error {
		requests.Add(1)
		return a.reply(refusal(faultConflict))
	}
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Retries: 5}))
	_, err := client.Execute(patient(t), "app", inBatch["writes"])
	wantError(t, "two writes, one of which was refused", err, shamir.ErrTransactionConflict, shamir.OutcomeUnknown)
	if sent := requests.Load(); sent != 1 {
		t.Errorf("the request was sent %d times", sent)
	}
}

func mustBegin(t *testing.T, client *shamir.Client, options ...shamir.TxOption) *shamir.Tx {
	t.Helper()
	tx, err := client.Begin(patient(t), "app", options...)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// From Begin to Commit, and what is left to do with a transaction after that.
func TestATransaction(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	var isolation, wait any
	l.commit = func(a *asked) (any, error) {
		wait = member(a.members, 1)
		return m(replyCommitted, m(0, committed(1, m(1, m(0, 40, 1, 41, 2, 0))))), nil
	}
	d.answer = func(a *asked) error {
		if a.kind == requestBegin {
			l.mu.Lock()
			isolation = member(a.members, 3)
			l.mu.Unlock()
		}
		return l.answer(a)
	}
	client, _ := start(t, d)
	tx := mustBegin(t, client, shamir.TxIsolation(query.Serializable), shamir.TxWaitVisibleFor(50*time.Millisecond))
	if tx.ID() != 1 || tx.SnapshotVersion() != 40 {
		t.Errorf("the transaction is %d at %d", tx.ID(), tx.SnapshotVersion())
	}
	if _, err := tx.Execute(patient(t), inBatch["write"]); err != nil {
		t.Fatal(err)
	}
	result, err := tx.Run(patient(t), users("name"))
	if err != nil || len(result.Rows) != 1 || result.Rows[0].Fields["name"] != "Ada" {
		t.Errorf("read %+v, %v", result, err)
	}
	// A commit that new readers do not see yet is no failure.
	done, err := tx.Commit(patient(t))
	if err != nil || done.Status != "committed" || done.CommitVersion != 41 || !done.Pending || done.PendingReason != "timeout" || done.VisibleThrough != 40 {
		t.Errorf("the commit is %+v, %v", done, err)
	}
	l.mu.Lock()
	if isolation != any(uint64(1)) || member(member(wait, 1), 0) != any(uint64(50)) {
		t.Errorf("the server was asked for the isolation %v and the wait %v", isolation, wait)
	}
	l.mu.Unlock()

	if err := tx.Rollback(patient(t)); err != nil {
		t.Errorf("a rollback after the commit: %v", err)
	}
	_, err = tx.Execute(patient(t), inBatch["write"])
	wantError(t, "a batch after the commit", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	_, err = tx.Commit(patient(t))
	wantError(t, "a second commit", err, shamir.ErrTransactionNotFound, shamir.Applied)
	wantSeen(t, d, "begin 1", "read main", "batch in 1", "batch in 1", "commit 1")
}

func TestARollback(t *testing.T) {
	d := newDatabase("name")
	playTransactions(d)
	client, _ := start(t, d)
	tx := mustBegin(t, client)
	// Mostly the end of the context is the reason for a rollback.
	ended, cancel := context.WithCancel(patient(t))
	cancel()
	for range 2 {
		if err := tx.Rollback(ended); err != nil {
			t.Error(err)
		}
	}
	_, err := tx.Commit(patient(t))
	wantError(t, "a commit after the rollback", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "rollback 1", "begin 2", "rollback 2")
}

// The server allows one open transaction for each session, so the client begins one after
// the other.
func TestTwoTransactionsAtOnce(t *testing.T) {
	d := newDatabase("name")
	playTransactions(d)
	client, _ := start(t, d)
	first := mustBegin(t, client)
	type begun struct {
		tx  *shamir.Tx
		err error
	}
	second := make(chan begun, 1)
	go func() {
		tx, err := client.Begin(patient(t), "app")
		second <- begun{tx, err}
	}()
	soon, cancel := context.WithTimeout(patient(t), 20*time.Millisecond)
	defer cancel()
	_, err := client.Begin(soon, "app")
	wantError(t, "a transaction that waits too long for the first one", err, shamir.ErrCanceled, shamir.NotApplied)
	if _, err := first.Commit(patient(t)); err != nil {
		t.Error(err)
	}
	next := arrives(t, "the second transaction", second)
	if next.err != nil {
		t.Fatal(next.err)
	}
	if err := next.tx.Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "commit 1", "begin 2", "rollback 2")
}

// Only a proven conflict with another transaction lets all of it be done again.
func TestConflicts(t *testing.T) {
	create := query.NewBatch().Add("a", ddl.CreateTable("new"))
	for name, test := range map[string]struct {
		before  *query.Batch
		fault   int
		inBatch bool
		code    shamir.Code
		outcome shamir.Outcome
		restart bool
	}{
		"at the commit":                         {fault: faultConflict, code: shamir.ErrTransactionConflict, outcome: shamir.NotApplied, restart: true},
		"in a batch":                            {fault: faultLockTimeout, inBatch: true, code: shamir.ErrLockTimeout, outcome: shamir.NotApplied, restart: true},
		"a value that is there already":         {fault: faultUnique, code: shamir.ErrUniqueViolation, outcome: shamir.NotApplied},
		"behind an operation that is in effect": {before: &create, fault: faultConflict, code: shamir.ErrTransactionConflict, outcome: shamir.NotApplied},
		"an end that the server does not know":  {fault: faultReopen, code: "wal_requires_reopen", outcome: shamir.OutcomeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			client, _ := start(t, d)
			tx := mustBegin(t, client)
			if test.before != nil {
				if _, err := tx.Execute(patient(t), *test.before); err != nil {
					t.Fatal(err)
				}
			}
			l.mu.Lock()
			refused := func(*asked) (any, error) { return refusal(test.fault), nil }
			switch {
			case test.inBatch:
				l.batch = refused
			case test.outcome == shamir.OutcomeUnknown:
				l.commit = refused
			default:
				l.commit = func(*asked) (any, error) { return aborted(1, test.fault), nil }
			}
			l.mu.Unlock()
			_, err := tx.Execute(patient(t), inBatch["write"])
			if !test.inBatch {
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Commit(patient(t))
			}
			failure := wantError(t, name, err, test.code, test.outcome)
			if failure.Restart != test.restart || failure.Retryable {
				t.Errorf("restart is %v, retryable %v", failure.Restart, failure.Retryable)
			}
		})
	}
}

// Transact repeats a transaction after a conflict, as often as it may and never else.
func TestTransact(t *testing.T) {
	const cutAtCommit = -1
	broken := errors.New("the program has changed its mind")
	for name, test := range map[string]struct {
		// commits are the faults of the commits, 0 for a success.
		commits []int
		repeats int
		own     error
		runs    int
		code    shamir.Code
		outcome shamir.Outcome
	}{
		"at once":                    {commits: []int{0}, repeats: 3, runs: 1},
		"after two conflicts":        {commits: []int{faultConflict, faultConflict, 0}, repeats: 2, runs: 3},
		"a conflict too many":        {commits: []int{faultConflict, faultConflict}, repeats: 1, runs: 2, code: shamir.ErrTransactionConflict, outcome: shamir.NotApplied},
		"by default not once more":   {commits: []int{faultConflict}, runs: 1, code: shamir.ErrTransactionConflict, outcome: shamir.NotApplied},
		"no conflict":                {commits: []int{faultUnique}, repeats: 3, runs: 1, code: shamir.ErrUniqueViolation, outcome: shamir.NotApplied},
		"a commit without an answer": {commits: []int{cutAtCommit}, repeats: 3, runs: 1, code: shamir.ErrConnection, outcome: shamir.OutcomeUnknown},
		"an error of the program":    {repeats: 3, own: broken, runs: 1},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			commits := test.commits
			l.commit = func(a *asked) (any, error) {
				fault := commits[0]
				commits = commits[1:]
				switch fault {
				case 0:
					return nil, nil
				case cutAtCommit:
					a.Cut()
					return nil, errCut
				}
				return aborted(l.open, fault), nil
			}
			client, _ := start(t, d)
			runs := 0
			done, err := client.Transact(patient(t), "app", func(ctx context.Context, tx *shamir.Tx) error {
				runs++
				if _, err := tx.Execute(ctx, inBatch["write"]); err != nil {
					return err
				}
				return test.own
			}, shamir.TxRepeats(test.repeats))
			if runs != test.runs {
				t.Errorf("the function has run %d times, want %d", runs, test.runs)
			}
			switch {
			case test.own != nil:
				if err != broken {
					t.Errorf("got %v", err)
				}
				wantSeen(t, d, "begin 1", "read main", "batch in 1", "rollback 1")
			case test.code != "":
				wantError(t, name, err, test.code, test.outcome)
			case err != nil || done.CommitVersion != 41:
				t.Errorf("got %+v, %v", done, err)
			}
			if test.code != "" && test.outcome == shamir.NotApplied || test.own != nil {
				// The session is free for the next one.
				if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
					t.Error(err)
				}
			}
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

func TestAPanicInATransaction(t *testing.T) {
	d := newDatabase("name")
	playTransactions(d)
	client, _ := start(t, d)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic is lost")
			}
		}()
		_, _ = client.Transact(patient(t), "app", func(context.Context, *shamir.Tx) error { panic("at the disco") })
	}()
	wantSeen(t, d, "begin 1", "rollback 1")
}

// A transaction ends with its connection, whatever moment that is. The session may outlive
// both, and then the client ends there what is left before it begins another one.
func TestATransactionWithoutItsConnection(t *testing.T) {
	cut := func(a *asked) (any, error) {
		a.Cut()
		return nil, errCut
	}
	for name, test := range map[string]struct {
		batch, commit func(a *asked) (any, error)
		// lost is the outcome of the call that meets the end, left that of a later commit.
		lost, left shamir.Outcome
	}{
		"during a batch":  {batch: cut, lost: shamir.NotApplied, left: shamir.NotApplied},
		"during a commit": {commit: cut, lost: shamir.OutcomeUnknown, left: shamir.OutcomeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			l.batch, l.commit = test.batch, test.commit
			client, server := start(t, d)
			tx := mustBegin(t, client)
			_, err := tx.Execute(patient(t), inBatch["write"])
			if test.commit != nil {
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Commit(patient(t))
			}
			wantError(t, name, err, shamir.ErrConnection, test.lost)
			_, err = tx.Execute(patient(t), inBatch["write"])
			wantError(t, "a batch after that", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
			_, err = tx.Commit(patient(t))
			wantError(t, "a commit after that", err, shamir.ErrTransactionNotFound, test.left)
			if err := tx.Rollback(patient(t)); err != nil {
				t.Errorf("a rollback after that: %v", err)
			}
			if got := server.Events(); len(got) != 1 {
				t.Errorf("the client has connected for a transaction that is gone: %q", got)
			}
			before := len(d.seen())
			if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			if got := strings.Join(d.seen()[before:], ", "); got != "rollback 1, begin 2, rollback 2" {
				t.Errorf("the server saw %q", got)
			}
		})
	}
}

// When nobody waits for a batch any more, nobody knows what the transaction holds, so it is
// never committed. A batch that only reads leaves nothing behind.
func TestABatchThatNobodyWaitsFor(t *testing.T) {
	for name, test := range map[string]struct {
		batch string
		code  shamir.Code
		want  string
	}{
		"a write": {"write", shamir.ErrTransactionRollbackOnly, "rollback 1"},
		"a read":  {"read", "", "commit 1"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			reached := make(chan struct{}, 1)
			d.answer = func(a *asked) error {
				if a.kind == requestInTx {
					// It is never answered.
					reached <- struct{}{}
					return nil
				}
				return l.answer(a)
			}
			client, _ := start(t, d)
			tx := mustBegin(t, client)
			ctx, cancel := context.WithCancel(patient(t))
			failed := make(chan error, 1)
			go func() {
				_, err := tx.Execute(ctx, inBatch[test.batch])
				failed <- err
			}()
			arrives(t, "the batch at the server", reached)
			cancel()
			wantError(t, name+" that nobody waits for", arrives(t, "the end of the call", failed), shamir.ErrCanceled, shamir.NotApplied)
			_, err := tx.Commit(patient(t))
			if test.code != "" {
				wantError(t, "a commit after that", err, test.code, shamir.NotApplied)
			} else if err != nil {
				t.Error(err)
			}
			if err := tx.Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			if got := d.seen(); got[len(got)-1] != test.want || len(got) != 3 {
				t.Errorf("the server saw %q", got)
			}
		})
	}
}

// Nobody waits any more for the reply that opens a transaction. It is rolled back all the
// same, and before that no other one begins.
func TestATransactionThatComesLate(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	reached := make(chan struct{}, 1)
	var late *asked
	d.answer = func(a *asked) error {
		switch {
		case a.kind == requestBegin && late == nil:
			late = a
			reached <- struct{}{}
			return nil
		case a.kind == requestExecute:
			// The word that the late reply can go.
			return errors.Join(l.answer(late), a.reply(batch(m(1, []any{}))))
		}
		return l.answer(a)
	}
	client, _ := start(t, d)
	if _, err := client.Do(patient(t), shamir.NamedJSON(`{"op": "ping"}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(patient(t))
	failed := make(chan error, 1)
	begin := func(ctx context.Context) {
		tx, err := client.Begin(ctx, "app")
		if err == nil {
			err = tx.Rollback(ctx)
		}
		failed <- err
	}
	go begin(ctx)
	arrives(t, "the request for a transaction", reached)
	cancel()
	wantError(t, "a transaction that nobody waits for", arrives(t, "the end of the call", failed), shamir.ErrCanceled, shamir.NotApplied)
	go begin(patient(t))
	if _, err := client.Execute(patient(t), "app", inBatch["read"]); err != nil {
		t.Fatal(err)
	}
	if err := arrives(t, "the next transaction", failed); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "ping", "read main", "begin 1", "rollback 1", "begin 2", "rollback 2")
}

// What the refusal of a commit proves when it was the only one that the client has sent.
func TestCommitsThatAreRefused(t *testing.T) {
	for name, test := range map[string]struct {
		fault   int
		code    shamir.Code
		outcome shamir.Outcome
		// events are what the server sees after the commit.
		events string
	}{
		"the server has ended it": {faultTxNotFound, shamir.ErrTransactionNotFound, shamir.NotApplied, ""},
		"no right":                {faultDenied, shamir.ErrAccessDenied, shamir.NotApplied, ""},
		"a batch was refused":     {faultRollbackOnly, shamir.ErrTransactionRollbackOnly, shamir.NotApplied, "rollback 1"},
		"a failure of the server": {faultInternal, "internal", shamir.OutcomeUnknown, ""},
		"visible a little later":  {31, "", shamir.Applied, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			l.commit = func(*asked) (any, error) { return refusal(test.fault), nil }
			client, _ := start(t, d)
			tx := mustBegin(t, client)
			done, err := tx.Commit(patient(t))
			if test.code != "" {
				wantError(t, name, err, test.code, test.outcome)
			} else if err != nil || !done.Pending || done.Status != "committed" {
				t.Errorf("got %+v, %v", done, err)
			}
			if err := tx.Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			if got := strings.Join(d.seen()[2:], ", "); got != test.events {
				t.Errorf("after the commit the server saw %q, want %q", got, test.events)
			}
			if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
				t.Errorf("the next transaction: %v", err)
			}
		})
	}
}

func TestTransactionsThatAreWrong(t *testing.T) {
	d := newDatabase("name")
	playTransactions(d)
	client, _ := start(t, d)
	for name, options := range map[string][]shamir.TxOption{
		"repeats without a function": {shamir.TxRepeats(1)},
		"a negative number":          {shamir.TxRepeats(-1)},
		"a part of a millisecond":    {shamir.TxWaitVisibleFor(time.Microsecond)},
		"no repository":              {shamir.TxRepo("")},
		"an unknown isolation":       {shamir.TxIsolation("dirty")},
	} {
		_, err := client.Begin(patient(t), "app", options...)
		wantError(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
	}
	_, err := client.Transact(patient(t), "app", nil)
	wantError(t, "no function", err, shamir.ErrInvalid, shamir.NotApplied)
	wantSeen(t, d)

	tx := mustBegin(t, client)
	write := inBatch["write"]
	for name, batch := range map[string]query.Batch{
		"an isolation of its own":  write.Isolation(query.Snapshot),
		"a wait of its own":        write.WaitVisible(),
		"a durability of its own":  write.Durability(query.Synced),
		"a mistake of the builder": query.NewBatch().Add("a", query.From("")),
		"a subscription":           query.NewBatch().Add("a", query.Subscribe(query.Watch("users"))),
		"the log of the server":    query.NewBatch().Add("a", admin.ReadLog()),
	} {
		_, err := tx.Execute(patient(t), batch)
		wantError(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
	}
	// None of them has touched the transaction.
	if _, err := tx.Execute(patient(t), write.Transactional()); err != nil {
		t.Error(err)
	}
	if _, err := tx.Commit(patient(t)); err != nil {
		t.Error(err)
	}
}

// Client.Do has carried a batch of a transaction out, and nothing of it is in effect before the
// commit.
func TestADamagedReplyInATransactionByDo(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	l.batch = func(*asked) (any, error) { return m(replyInTx, m(0, "bad")), nil }
	client, _ := start(t, d)
	if _, err := client.Do(patient(t), shamir.NamedJSON(`{"op": "tx_begin", "query_version": 5, "db": "app", "repo": "main"}`)); err != nil {
		t.Fatal(err)
	}
	_, err := client.Do(patient(t), shamir.NamedJSON(`{"op": "tx_execute", "query_version": 5, "db": "app", "tx_handle": 1, `+
		`"batch": {"id": 1, "queries": {"a": {"insert_into": "users", "values": [{"name": "Ada"}]}}}}`))
	wantError(t, "an unreadable reply", err, shamir.ErrProtocol, shamir.OutcomeUnknown)
}
