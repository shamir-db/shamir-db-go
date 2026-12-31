// Package login runs the exchanges that open a session: with a password, with
// a key, and the reconnect. It has no network, no clock and no goroutine of
// its own: frames go in, frames come out.
//
// # What the caller owes
//
// The package checks what it can see. The rest is the caller's part:
//
//  1. Ask Limit before every frame and read no more than that. A WebSocket
//     message has four bytes more, the length prefix.
//  2. Set one deadline for the whole exchange. Give its context to Next and
//     call Abort when it passes.
//  3. Call Abort on every way out of an exchange that is not Done, or Lost
//     when reading or writing failed.
//  4. Put an identity.EndWatch under TLS and tell Lost what it saw.
//  5. Take the binding from the connection that carries the login.
//  6. Bound the logins with a password that run at once: Argon2id takes 128 MiB
//     each by default, 256 MiB at most, and does not stop once begun.
//  7. A Signer that several logins share must stand parallel calls. The
//     authority of a login with a key is exactly what was dialled.
//  8. An error of identity.Store.Pin is not an unknown server: do not log in.
//     Save the pin only after Done, with the pin of Trust as the previous one;
//     after identity.ErrStoreChanged close the connection.
//  9. After fault.ErrReconnectRefused, or a transport error before the proof (a
//     full server closes even before TLS), try again after a pause, a few
//     times, then log in. The server takes 10 connections per second and
//     subnet, fewer in the first minute after its start. Call Forget on the
//     state when you give up: until then it keeps the key of the session.
//  10. After a reconnect call Wipe on the old Session: it holds the same key.
//  11. Call End after a logout and after a password change, and Invalidated when
//     the server answers session_expired or session_invalidated.
//  12. Clear a sent frame that held secrets: the first one of a reconnect and the
//     body of a password change. Session.Send clears its own.
package login

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// Audience is what every session of the database is for.
const Audience = "shamir-db"

// Handshake is one exchange with the server. Send what Start returns, then
// give every frame of the server to Next and send what it returns, if
// anything, until Done. After any error the exchange is over and its secrets
// are wiped: close the connection. It is for one goroutine, except Abort.
type Handshake struct {
	begin func() ([]byte, error)
	next  func(context.Context, []byte) ([]byte, error)
	limit int
	// refusal is what it means when the server closes instead of the next frame.
	refusal *fault.Error
	wipe    func()
	session *Session

	mu         sync.Mutex
	running    bool
	over       bool
	aborted    bool
	accepted   bool
	proofCheck func() error
}

// Start returns the first frame.
func (h *Handshake) Start() ([]byte, error) {
	if err := h.enter(); err != nil {
		return nil, err
	}
	begin := h.begin
	h.begin = nil
	if begin == nil {
		return h.leave(nil, fault.New(fault.Local, fault.CodeWrongState, "", "the exchange has begun already"))
	}
	return h.leave(begin())
}

// Next takes a frame of the server and returns the answer, or nil when the
// server speaks again first. It may wait for Argon2id or for a signer.
func (h *Handshake) Next(ctx context.Context, in []byte) ([]byte, error) {
	if err := h.enter(); err != nil {
		return nil, err
	}
	next := h.next
	h.next = nil
	if next == nil {
		return h.leave(nil, fault.New(fault.Protocol, fault.CodeWrongState, "", "no frame of the server is due"))
	}
	return h.leave(next(ctx, in))
}

// BeforeProof is checked while the exchange is claimed, before proof construction
// returns to the transport for writing.
func (h *Handshake) BeforeProof() error {
	if err := h.enter(); err != nil {
		return err
	}
	h.mu.Lock()
	check := h.proofCheck
	h.mu.Unlock()
	if check != nil {
		if err := check(); err != nil {
			_, err = h.leave(nil, err)
			return err
		}
	}
	_, err := h.leave(nil, nil)
	return err
}

func (h *Handshake) setProofCheck(check func() error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.proofCheck = check
}

// Limit is the largest payload the server may send next: give it to
// frame.Read. The readers behind Next refuse a longer one by themselves.
func (h *Handshake) Limit() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.limit
}

// Lost ends the exchange after frame.Read, frame.Message or a write failed
// with err, and returns what that means. The server refuses a login without a
// word: an announced close (fault.ErrClosed), or an end of the stream
// (fault.ErrEnded) that was not cut, is its refusal. cut is EndWatch.Cut of a
// connection with TLS and false for one without, where nobody else can end it.
func (h *Handshake) Lost(err error, cut bool) error {
	if err == nil {
		err = fault.New(fault.Transport, fault.CodeEnded, "", "the connection is gone")
	}
	if h.enter() != nil {
		return err
	}
	closed := errors.Is(err, fault.ErrClosed) || errors.Is(err, fault.ErrEnded) && !cut
	if closed && h.next != nil && h.refusal != nil {
		err = h.refusal
	}
	_, err = h.leave(nil, err)
	return err
}

// Abort ends the exchange, for example when its deadline passes. It may come
// from another goroutine and does not wait: a Next at work fails when it
// returns. A session that is Done stays.
func (h *Handshake) Abort() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.aborted = true
	if !h.running && h.session == nil {
		h.finish()
	}
}

// Done reports whether the session is open.
func (h *Handshake) Done() bool { return h.Session() != nil }

// Accepted reports that the server has accepted the password or the key and proved
// itself in turn. It stays so when the exchange fails after that, for example on a
// change of the server's key: the credentials are right.
func (h *Handshake) Accepted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted
}

func (h *Handshake) accept() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.accepted = true
}

// Session returns the session once Done, else nil.
func (h *Handshake) Session() *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session
}

// enter claims the exchange for one call.
func (h *Handshake) enter() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.over || h.running {
		return fault.New(fault.Local, fault.CodeWrongState, "", "the exchange is over or at work")
	}
	h.running = true
	return nil
}

// leave ends the call. After an error, or an Abort meanwhile, it wipes what
// the call left behind.
func (h *Handshake) leave(out []byte, err error) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running = false
	if err == nil && h.aborted {
		err = errAborted()
	}
	if err != nil {
		clear(out)
		if h.session != nil {
			h.session.Wipe()
			h.session = nil
		}
		h.finish()
		return nil, err
	}
	h.over = h.session != nil
	return out, nil
}

// finish needs the mutex.
func (h *Handshake) finish() {
	h.over = true
	h.begin, h.next, h.limit, h.proofCheck = nil, nil, 0, nil
	h.wipe()
}

func errAborted() error {
	return fault.New(fault.Local, fault.CodeCanceled, "", "the exchange was aborted")
}

// stopped returns an error when nobody waits for the answer any more. A step
// asks before it does what can not be taken back.
func (h *Handshake) stopped(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fault.Wrap(fault.Local, fault.CodeCanceled, "", "nobody waits for the answer", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.aborted {
		return errAborted()
	}
	return nil
}

// await names the next frame of the server.
func (h *Handshake) await(next func(context.Context, []byte) ([]byte, error), limit int, refusal *fault.Error) {
	h.next, h.limit, h.refusal = next, limit, refusal
}

// open ends the exchange with a session.
func (h *Handshake) open(s *Session) {
	h.wipe()
	h.session, h.limit = s, frame.MaxAfterLogin
}

func loginRefused(step, detail string) *fault.Error {
	return fault.New(fault.Refused, fault.CodeLoginRefused, step, detail)
}

// ownTrust copies the pin: the caller may change its own meanwhile.
func ownTrust(t identity.Trust) identity.Trust {
	if t.Pin != nil {
		pin := *t.Pin
		t.Pin = &pin
	}
	return t
}

// clock is the clock the caller passed in.
type clock func() time.Time

func (c clock) nowNS() (uint64, error) {
	now := c()
	if now.Before(time.Unix(0, 0)) || now.After(time.Unix(0, math.MaxInt64)) {
		return 0, fault.New(fault.Local, fault.CodeEnvironment, "", "the clock is out of range")
	}
	return uint64(now.UnixNano()), nil
}

// The windows of the server for a proof, less slack: it starts to count before the client does.
const (
	slack = time.Second
	// keyWindow is that of a login with a key.
	keyWindow = 15*time.Second - slack
)

// passwordWindow is the server's handshake budget for the Argon2id time of the account.
func passwordWindow(kdfTime uint32) time.Duration {
	return max(15*time.Second, time.Duration(kdfTime)*5*time.Second) - slack
}

// stopwatch measures by the monotonic clock, time.Since when nil.
type stopwatch func(start time.Time) time.Duration

func (s stopwatch) of(start time.Time) time.Duration {
	if s == nil {
		return time.Since(start)
	}
	return s(start)
}

// expired: the server's window for the proof is over by the measured time, so another try can
// come in time.
func expired(step string) error {
	err := fault.New(fault.Protocol, fault.CodeExpired, step, "the challenge has expired: the proof was not ready in time")
	err.Late = true
	return err
}

// ahead: by the clock of this computer the challenge is over, although it did not come late.
func ahead(step string) error {
	return fault.New(fault.Protocol, fault.CodeExpired, step,
		"the challenge has expired by the clock of this computer, which is ahead of that of the server or was set: set it right")
}

func (c clock) check() error {
	if c == nil {
		return fault.New(fault.Local, fault.CodeInput, "", "a clock is missing")
	}
	return nil
}

// at names the step of an error that has none.
func at(step string, err error) error {
	if f, ok := err.(*fault.Error); ok && f.Step == "" {
		named := *f
		named.Step = step
		return &named
	}
	return err
}
