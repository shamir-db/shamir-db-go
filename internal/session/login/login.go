// Package login runs the exchanges that open a session: with a password, with
// a key, and the reconnect. It has no network, no clock and no goroutine of
// its own: frames go in, frames come out.
package login

import (
	"context"
	"math"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

// Audience is what every session of the database is for.
const Audience = "shamir-db"

// Handshake is one exchange with the server. Send what Start returns, then
// give every frame of the server to Next and send what it returns, if
// anything, until Done. After any error the exchange is over and its secrets
// are wiped: close the connection. It is not safe for several goroutines.
type Handshake struct {
	begin func() ([]byte, error)
	next  func(context.Context, []byte) ([]byte, error)
	limit int
	// refusal is what it means when the server closes instead of the next frame.
	refusal *fault.Error
	// refused runs when that happens.
	refused func()
	wipe    func()
	session *Session
}

// Start returns the first frame.
func (h *Handshake) Start() ([]byte, error) {
	begin := h.begin
	h.begin = nil
	if begin == nil {
		return nil, h.end(fault.New(fault.Local, fault.CodeWrongState, "", "the exchange has begun or is over"))
	}
	out, err := begin()
	if err != nil {
		return nil, h.end(err)
	}
	return out, nil
}

// Next takes a frame of the server and returns the answer, or nil when the
// server speaks again first. It may wait for Argon2id or for a signer.
func (h *Handshake) Next(ctx context.Context, in []byte) ([]byte, error) {
	next := h.next
	h.next = nil
	if next == nil {
		return nil, h.end(fault.New(fault.Protocol, fault.CodeWrongState, "", "no frame of the server is due"))
	}
	out, err := next(ctx, in)
	if err != nil {
		return nil, h.end(err)
	}
	return out, nil
}

// Limit is the largest payload the server may send next: give it to
// frame.Read. The readers behind Next refuse a longer one by themselves.
func (h *Handshake) Limit() int { return h.limit }

// Closed ends the exchange after the server closed the connection cleanly and
// returns what that means: the server refuses logins without a word.
func (h *Handshake) Closed() error {
	if h.next == nil {
		return h.end(fault.New(fault.Transport, fault.CodeClosed, "", "the server closed the connection"))
	}
	if h.refused != nil {
		h.refused()
	}
	return h.end(h.refusal)
}

// Abort ends the exchange after a failure outside of it, such as a timeout.
func (h *Handshake) Abort() { _ = h.end(nil) }

// Done reports whether the session is open.
func (h *Handshake) Done() bool { return h.session != nil }

// Session returns the session once Done, else nil.
func (h *Handshake) Session() *Session { return h.session }

func (h *Handshake) end(err error) error {
	h.begin, h.next, h.session = nil, nil, nil
	h.limit = 0
	h.wipe()
	return err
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

// clock is the clock the caller passed in.
type clock func() time.Time

func (c clock) nowNS() (uint64, error) {
	now := c()
	if now.Before(time.Unix(0, 0)) || now.After(time.Unix(0, math.MaxInt64)) {
		return 0, fault.New(fault.Local, fault.CodeEnvironment, "", "the clock is out of range")
	}
	return uint64(now.UnixNano()), nil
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
