package link

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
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
	// DefaultInFlight is how many requests the server takes from one connection
	// at once. It reads no further then, and a write that waits runs out of time.
	DefaultInFlight = 32
	// DefaultFarewell is how long Close may take to tell the server.
	DefaultFarewell = time.Second
)

// Config says how links to one server are opened.
type Config struct {
	Endpoint address.Endpoint
	Channel  channel.Options
	Trust    Trust
	// Push gets what the server sends for subscriptions, in the order it comes.
	// The goroutine that reads the connection calls it: while it runs, no reply
	// arrives and no WebSocket ping is answered. It must not wait for this link,
	// neither for Do nor for Close. Without it pushes are dropped.
	Push func(frame.Push)

	// LoginTimeout bounds the opening of the channel and the login together.
	LoginTimeout time.Duration
	// WriteTimeout bounds the write of one request; a large one gets more.
	WriteTimeout time.Duration
	Farewell     time.Duration
	InFlight     int

	// Now is the clock of the login, time.Now when nil. Random is crypto/rand when nil.
	Now    func() time.Time
	Random io.Reader
}

// Trust says which server is accepted and where its pin is kept.
type Trust struct {
	// Pins has the pin of a known server and gets the one of a new server. The
	// first pin comes from outside: save it here under Server, or set AcceptNew.
	Pins identity.Store
	// Server is the name in Pins; the authority of the endpoint when empty.
	Server string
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
	c.WriteTimeout = cmp.Or(c.WriteTimeout, DefaultWriteTimeout)
	c.Farewell = cmp.Or(c.Farewell, DefaultFarewell)
	c.InFlight = cmp.Or(c.InFlight, DefaultInFlight)
	if c.LoginTimeout < 0 || c.WriteTimeout < 0 || c.Farewell < 0 || c.InFlight < 0 {
		return c, fault.New(fault.Local, fault.CodeInput, "open", "a limit is negative")
	}
	if c.Now == nil {
		c.Now = time.Now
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
	// StageLogin: the server had answered.
	StageLogin
)

// OpenError is why a link did not open. The cause, a *fault.Error, says the rest:
// for a server that is not the pinned one also the pin it showed and, if the
// old key signed it, the change.
type OpenError struct {
	Stage Stage
	Err   error
}

// Error describes the cause.
func (e *OpenError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *OpenError) Unwrap() error { return e.Err }

// derivations bounds the logins with a password of the whole process: each takes
// 128 MiB by default and 256 MiB at most while Argon2id runs.
var derivations = make(chan struct{}, 2)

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
	known, err := c.Trust.Pins.Pin(ctx, c.Trust.Server)
	if err != nil {
		// Not the same as an unknown server: nobody is trusted now.
		return nil, &OpenError{Stage: StageOpen, Err: storeFailed("the pin of the server can not be read", err)}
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
	trust := identity.Trust{Pin: known, AcceptNew: c.Trust.AcceptNew, AcceptRotation: c.Trust.AcceptRotation}
	ch, session, err := enter(ctx, c, derived, func(binding identity.Binding) (*login.Handshake, error) {
		return with.handshake(c, binding, trust)
	})
	if err != nil {
		return nil, err
	}
	if pin := session.Pin(); known == nil || !known.Equal(pin) {
		if err := c.Trust.Pins.Save(ctx, c.Trust.Server, known, pin); err != nil {
			ch.Close(c.Farewell)
			session.Wipe()
			return nil, &OpenError{Stage: StageLogin, Err: storeFailed("the pin of the server can not be saved", err)}
		}
	}
	return start(c, ch, session, false), nil
}

// Resume continues the session of state on a new connection. The old one is
// closed by the server, and what ran there is lost. Every error is an *OpenError.
func Resume(ctx context.Context, c Config, state *login.ResumeState) (*Link, error) {
	c, err := c.withDefaults()
	if err != nil {
		return nil, &OpenError{Stage: StageOpen, Err: err}
	}
	ch, session, err := enter(ctx, c, func() {}, func(binding identity.Binding) (*login.Handshake, error) {
		return login.NewResume(login.ResumeConfig{State: state, Binding: binding, Now: c.Now, Random: c.Random})
	})
	if err != nil {
		return nil, err
	}
	return start(c, ch, session, true), nil
}

// enter opens a channel and runs one exchange on it, within one deadline. It
// calls derived once the first answer of the server is worked up: only that step
// runs Argon2id.
func enter(ctx context.Context, c Config, derived func(), prepare func(identity.Binding) (*login.Handshake, error)) (channel.Channel, *login.Session, error) {
	within, cancel := context.WithTimeout(ctx, c.LoginTimeout)
	defer cancel()
	fail := func(stage Stage, err error) error {
		if ctx.Err() == nil && within.Err() != nil && errors.Is(err, within.Err()) {
			err = fault.Wrap(fault.Transport, fault.CodeIO, "login", fmt.Sprintf("the login took longer than %v", c.LoginTimeout), within.Err())
		}
		return &OpenError{Stage: stage, Err: err}
	}
	ch, err := channel.Open(within, c.Endpoint, c.Channel)
	if err != nil {
		return nil, nil, fail(StageOpen, err)
	}
	h, err := prepare(ch.Binding())
	if err != nil {
		ch.Close(0)
		return nil, nil, fail(StageOpen, err)
	}
	session, heard, err := exchange(within, ch, h, derived)
	if err != nil {
		ch.Close(0)
		if heard {
			return nil, nil, fail(StageLogin, err)
		}
		return nil, nil, fail(StageSilent, err)
	}
	return ch, session, nil
}

// exchange runs h over ch. heard says that the server has sent a frame.
func exchange(ctx context.Context, ch channel.Channel, h *login.Handshake, derived func()) (session *login.Session, heard bool, err error) {
	// Nothing for an exchange that is over or done.
	defer h.Abort()
	out, err := h.Start()
	for err == nil {
		if out != nil {
			// The first frame of a reconnect has the handle of the session in it.
			err = ch.Write(ctx, out)
			clear(out)
			if err != nil {
				return nil, heard, h.Lost(err, ch.Cut())
			}
		}
		if session = h.Session(); session != nil {
			return session, heard, nil
		}
		var in []byte
		if in, err = ch.Read(ctx, h.Limit()); err != nil {
			return nil, heard, h.Lost(err, ch.Cut())
		}
		heard = true
		out, err = h.Next(ctx, in)
		derived()
		// The last frame has the secrets of the session.
		clear(in)
	}
	return nil, heard, err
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
