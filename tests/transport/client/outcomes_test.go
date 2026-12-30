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
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Retries: 2}))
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
