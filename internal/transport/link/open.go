package link

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
)

// Defaults of Config, as in the other clients.
const (
	DefaultLoginTimeout = 30 * time.Second
	DefaultWriteTimeout = 30 * time.Second
	// DefaultAnswerTimeout is more than the 30 seconds for which the server holds
	// back its refusal of a password after many wrong ones. Whoever gives up
	// before takes a refusal for a slow network and sends the password again.
	DefaultAnswerTimeout = 45 * time.Second
	// DefaultLinger is more than the 5 seconds the server gives the requests at
	// work when their session ends, and the second it waits for the client then.
	DefaultLinger = 7 * time.Second
	// DefaultInFlight is how many requests the server takes from one connection
	// at once. It reads no further then, and a write that waits runs out of time.
	// The server does not announce it: change it here with the server's setting. One of
	// these places is kept for a ping or a logout.
	DefaultInFlight = 32
	// DefaultFarewell is how long Close may take to tell the server.
	DefaultFarewell = time.Second
)

// Config says how links to one server are opened.
type Config struct {
	Endpoint address.Endpoint
	Channel  channel.Options
	Trust    Trust
	// Push gets what the server sends for subscriptions on l, in the order it
	// comes; the numbers of subscriptions begin anew on every link. The goroutine
	// that reads the connection calls it: while it runs, no reply arrives, no
	// WebSocket ping is answered, and l.Close waits for it. One that waits, for
	// example for room in a queue, has to stop when l.Over is closed. It must not
	// call Do, Close, LogOut or EndSession of l, nor Link or Close of its keeper.
	// Without it pushes are dropped.
	//
	// The order is that of one link. When the server ends a session, the old link
	// reads on for a while and the next one works already: both may call Push at the
	// same time, each on its own goroutine.
	Push func(l *Link, p frame.Push)

	// LoginTimeout bounds the opening of the channel and the login, up to the proof
	// of a password. AnswerTimeout bounds what comes after that.
	LoginTimeout  time.Duration
	AnswerTimeout time.Duration
	// WriteTimeout bounds the write of one request; a large one over WebSocket gets
	// more.
	WriteTimeout time.Duration
	// Linger is how long requests may still be answered after the server has said
	// that the session is over.
	Linger   time.Duration
	Farewell time.Duration
	InFlight int

	// Now is the clock of the login, time.Now when nil. Random is crypto/rand when nil. After ends
	// a pause of the requests, for tests; it is time.After when nil.
	Now    func() time.Time
	Random io.Reader
	After  func(d time.Duration) <-chan time.Time
}

// Trust says which server is accepted and where its pin is kept.
type Trust struct {
	// Pins has the pin of a known server and gets the one of a new server. The
	// first pin comes from outside: it is First, or set AcceptNew.
	Pins identity.Store
	// Server is the name in Pins; the authority of the endpoint when empty.
	Server string
	// First is the pin the program demands. While no login has proved one, it is the expected pin;
	// the one that proves it saves it in Pins.
	First *identity.Pin
	// Proved keeps the pin that the last login of a client has proved, for all its links. It
	// is then the expected one in the place of First, and a lost entry of Pins is written again.
	// Without it Pins alone is remembered.
	Proved *atomic.Pointer[identity.Pin]
	// AcceptNew takes whatever server answers while Pins has none, and saves its pin.
	AcceptNew bool
	// AcceptRotation follows a change of the key that the old key signed, and
	// saves the new pin. Without it the login fails with the change in the error.
	AcceptRotation bool
}

func (c Config) withDefaults() (Config, error) {
	if c.Endpoint.Kind() == 0 || c.Trust.Pins == nil {
		return c, fault.New(fault.Local, fault.CodeInput, "open", "an address and a store of pins are needed")
	}
	if c.Trust.Server == "" {
		c.Trust.Server = c.Endpoint.Authority()
	}
	c.LoginTimeout = cmp.Or(c.LoginTimeout, DefaultLoginTimeout)
	c.AnswerTimeout = cmp.Or(c.AnswerTimeout, DefaultAnswerTimeout)
	c.Linger = cmp.Or(c.Linger, DefaultLinger)
	c.WriteTimeout = cmp.Or(c.WriteTimeout, DefaultWriteTimeout)
	c.Farewell = cmp.Or(c.Farewell, DefaultFarewell)
	c.InFlight = cmp.Or(c.InFlight, DefaultInFlight)
	if min(c.LoginTimeout, c.AnswerTimeout, c.WriteTimeout, c.Linger, c.Farewell) < 0 || c.InFlight < 2 {
		return c, fault.New(fault.Local, fault.CodeInput, "open", "a limit is negative, or there is no place beside that of the ping")
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.After == nil {
		c.After = time.After
	}
	return c, nil
}

// Credentials log an account in: Password or Key.
type Credentials interface {
	// handshake prepares the exchange. derives says that it runs Argon2id.
	handshake(c Config, binding identity.Binding, trust identity.Trust) (h *login.Handshake, err error)
	derives() bool
}

// Password is a login with a password. The caller owns the secret and wipes it
// when no link will be opened with it any more.
type Password struct {
	Account string
	Secret  crypto.Secret
}

func (p Password) handshake(c Config, binding identity.Binding, trust identity.Trust) (*login.Handshake, error) {
	return login.NewPassword(login.PasswordConfig{
		Account: p.Account, Password: p.Secret, Binding: binding, Trust: trust, Now: c.Now, Random: c.Random,
	})
}

func (Password) derives() bool { return true }

// Key is a login with a key. It needs the pin of the server. The signer may be
// asked from several goroutines when several links use it.
type Key struct {
	Account string
	// ID is the name the server gave the key when it was enrolled.
	ID     string
	Signer credential.Signer
}

func (k Key) handshake(c Config, binding identity.Binding, trust identity.Trust) (*login.Handshake, error) {
	return login.NewKey(login.KeyConfig{
		Account: k.Account, KeyID: k.ID, Signer: k.Signer, Authority: c.Endpoint.Authority(),
		Binding: binding, Trust: trust, Now: c.Now, Random: c.Random,
	})
}

func (Key) derives() bool { return false }

// Stage says how far the opening of a link came.
type Stage uint8

const (
	// StageOpen: there was no connection.
	StageOpen Stage = iota + 1
	// StageSilent: the connection was there, and ended before the first word of
	// the server. Nothing was proved to it yet. So ends a login or a reconnect
	// that the server throttles, and a reconnect of a session it does not know.
	StageSilent
	// StageAnswered: the server had answered, and nothing was proved to it.
	StageAnswered
	// StageProof: the proof was sent or on its way, and the server did not accept
	// it. So ends a login with a wrong password.
	StageProof
	// StageAccepted: the server had accepted the proof, and the session did not
	// come, or the server has a new key nobody agreed to, or it could not be
	// remembered.
	StageAccepted
)

// OpenError is why a link did not open. The cause, a *fault.Error, says the rest:
// for a server that is not the pinned one also the pin it showed and, if the
// old key signed it, the change.
type OpenError struct {
	Stage Stage
	// Spent says that a password was sent and not accepted, whatever that looked
	// like, so that it must not be sent again as if nothing had happened. The server
	// counts wrong ones, by account and network, forgets them after 5 minutes
	// without another, and locks both after 50, also for those who have the right
	// password. Refused keys are not counted, and a refusal may be a passing one: the
	// account has 16 sessions at work.
	Spent bool
	Err   error
}

// Error describes the cause.
func (e *OpenError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *OpenError) Unwrap() error { return e.Err }

// derivations bounds the logins with a password of the whole process: each takes
// 128 MiB by default and 256 MiB at most while Argon2id runs.
var derivations = make(chan struct{}, 2)

// Derive runs work, which runs Argon2id, when there is memory for it. It shares that with the
// logins, so work must not wait for one.
func Derive(ctx context.Context, work func() error) error {
	select {
	case derivations <- struct{}{}:
		defer func() { <-derivations }()
		return work()
	case <-ctx.Done():
		return canceled(ctx.Err())
	}
}

// Open connects, logs in and returns a link at work. Every error is an *OpenError.
// A login with a password that ctx gives up while Argon2id runs returns after it.
func Open(ctx context.Context, c Config, with Credentials) (*Link, error) {
	c, err := c.withDefaults()
	if err != nil {
		return nil, &OpenError{Stage: StageOpen, Err: err}
	}
	if with == nil {
		return nil, &OpenError{Stage: StageOpen, Err: fault.New(fault.Local, fault.CodeInput, "open", "credentials are missing")}
	}
	stored, err := c.Trust.Pins.Pin(ctx, c.Trust.Server)
	if err != nil {
		// Not the same as an unknown server: nobody is trusted now.
		return nil, &OpenError{Stage: StageOpen, Err: storeFailed("the pin of the server can not be read", err)}
	}
	expected, demanded, err := c.Trust.expect(stored)
	if err != nil {
		return nil, &OpenError{Stage: StageOpen, Err: err}
	}
	derived := func() {}
	if with.derives() {
		// Before the connection: the server gives a login a few seconds only.
		select {
		case derivations <- struct{}{}:
			derived = sync.OnceFunc(func() { <-derivations })
			defer derived()
		case <-ctx.Done():
			return nil, &OpenError{Stage: StageOpen, Err: canceled(ctx.Err())}
		}
	}
	trust := identity.Trust{Pin: expected, AcceptNew: c.Trust.AcceptNew, AcceptRotation: c.Trust.AcceptRotation}
	way := exchange{derived: derived}
	if with.derives() {
		way.answer = c.AnswerTimeout
	}
	ch, session, failed := way.enter(ctx, c, func(binding identity.Binding) (*login.Handshake, error) {
		return with.handshake(c, binding, trust)
	})
	if failed != nil {
		failed.Spent = failed.Stage == StageProof && with.derives()
		return nil, failed
	}
	l := start(c, ch, session, false)
	if err := c.remember(ctx, stored, demanded, session.Pin()); err != nil {
		// The session would keep one of the 16 places of the account.
		soon, cancel := context.WithTimeout(context.Background(), c.Farewell)
		defer cancel()
		_ = l.LogOut(soon)
		return nil, &OpenError{Stage: StageAccepted, Err: err}
	}
	return l, nil
}

// expect keeps apart the pin that is expected and the one the store has. demanded, if set, is
// the pin the server has to show beside that.
func (t Trust) expect(stored *identity.Pin) (expected, demanded *identity.Pin, err error) {
	var proved *identity.Pin
	if t.Proved != nil {
		proved = t.Proved.Load()
	}
	held := cmp.Or(proved, t.First)
	switch {
	case held == nil:
		return stored, nil, nil
	case stored == nil || stored.Equal(*held):
		return held, nil, nil
	case t.First == nil:
		// The store decides, and somebody has written there.
		return stored, nil, nil
	case t.AcceptRotation:
		// Only a change that the held key has signed leads there.
		return held, stored, nil
	}
	return nil, nil, fault.New(fault.Identity, fault.CodePinMismatch, "pin", fmt.Sprintf(
		"the store has the pin %s of the server %s, and the program expects %s: when the server has changed its key, leave out the older one",
		stored, t.Server, held))
}

// remember saves the proved pin where the store has none or another one.
func (c Config) remember(ctx context.Context, stored, demanded *identity.Pin, pin identity.Pin) error {
	if demanded != nil && !demanded.Equal(pin) {
		err := fault.New(fault.Identity, fault.CodePinMismatch, "pin", fmt.Sprintf(
			"the server has not the pin %s that the store has for it", demanded))
		err.Server = &fault.Server{PresentedPin: pin}
		return err
	}
	if stored == nil || !stored.Equal(pin) {
		if err := c.Trust.Pins.Save(ctx, c.Trust.Server, stored, pin); err != nil {
			return storeFailed("the pin of the server can not be saved", err)
		}
	}
	if c.Trust.Proved != nil {
		c.Trust.Proved.Store(&pin)
	}
	return nil
}

// Resume continues the session of state on a new connection. The old one is
// closed by the server, and what ran there is lost. Every error is an *OpenError.
func Resume(ctx context.Context, c Config, state *login.ResumeState) (*Link, error) {
	c, err := c.withDefaults()
	if err != nil {
		return nil, &OpenError{Stage: StageOpen, Err: err}
	}
	ch, session, failed := exchange{derived: func() {}}.enter(ctx, c, func(binding identity.Binding) (*login.Handshake, error) {
		return login.NewResume(login.ResumeConfig{State: state, Binding: binding, Now: c.Now, Random: c.Random})
	})
	if failed != nil {
		return nil, failed
	}
	return start(c, ch, session, true), nil
}

// exchange is one way into a session.
type exchange struct {
	// derived is called once the first answer of the server is worked up: only that
	// step runs Argon2id.
	derived func()
	// answer, if it is set, is a deadline of its own for all that follows the proof.
	answer time.Duration
}

// enter opens a channel and runs the exchange that prepare returns on it.
func (x exchange) enter(ctx context.Context, c Config, prepare func(identity.Binding) (*login.Handshake, error)) (channel.Channel, *login.Session, *OpenError) {
	within, cancel := context.WithTimeout(ctx, c.LoginTimeout)
	defer cancel()
	ch, err := channel.Open(within, c.Endpoint, c.Channel)
	if err != nil {
		return nil, nil, &OpenError{Stage: StageOpen, Err: overdue(ctx, within, err)}
	}
	h, err := prepare(ch.Binding())
	if err != nil {
		ch.Close(0)
		return nil, nil, &OpenError{Stage: StageOpen, Err: err}
	}
	session, stage, err := x.run(ctx, within, ch, h)
	if err != nil {
		ch.Close(0)
		return nil, nil, &OpenError{Stage: stage, Err: err}
	}
	return ch, session, nil
}

// run runs h over ch within its deadline, and says how far it came.
func (x exchange) run(ctx, within context.Context, ch channel.Channel, h *login.Handshake) (session *login.Session, stage Stage, err error) {
	// Nothing for an exchange that is over or done.
	defer h.Abort()
	stage = StageSilent
	out, err := h.Start()
	for err == nil {
		if out != nil {
			if stage == StageAnswered {
				// Before the write: also one that fails may have arrived.
				if err = h.BeforeProof(); err != nil {
					clear(out)
					return nil, StageAnswered, err
				}
				stage = StageProof
				if x.answer > 0 {
					var cancel context.CancelFunc
					within, cancel = context.WithTimeout(ctx, x.answer)
					defer cancel()
				}
			}
			// The first frame of a reconnect has the handle of the session in it.
			err = ch.Write(within, out)
			clear(out)
			if errors.Is(err, net.ErrClosed) {
				// The server was faster than this frame. What its end means says the reader, as
				// it does when the frame was faster.
				if _, end := ch.Read(within, h.Limit()); end != nil {
					err = end
				}
			}
			if err != nil {
				return nil, stage, overdue(ctx, within, h.Lost(err, ch.Cut()))
			}
		}
		if session = h.Session(); session != nil {
			return session, stage, nil
		}
		var in []byte
		if in, err = ch.Read(within, h.Limit()); err != nil {
			return nil, stage, overdue(ctx, within, h.Lost(err, ch.Cut()))
		}
		if stage == StageSilent {
			stage = StageAnswered
		}
		out, err = h.Next(within, in)
		x.derived()
		// The last frame has the secrets of the session.
		clear(in)
		if stage == StageProof && (err == nil || h.Accepted()) {
			stage = StageAccepted
		}
	}
	return nil, stage, overdue(ctx, within, err)
}

// overdue makes a fault of the network of an error that only the own deadline
// within has caused. One of the caller's ctx stays what it is.
func overdue(ctx, within context.Context, err error) error {
	if ctx.Err() != nil || within.Err() == nil || !errors.Is(err, within.Err()) {
		return err
	}
	return fault.Wrap(fault.Transport, fault.CodeIO, "login", "the server did not answer in time", within.Err())
}

func canceled(err error) error {
	return fault.Wrap(fault.Local, fault.CodeCanceled, "", "nobody waits for the answer", err)
}

func storeFailed(detail string, err error) error {
	var known *fault.Error
	if errors.As(err, &known) {
		return known
	}
	return fault.Wrap(fault.Local, fault.CodeEnvironment, "pin", detail, err)
}
