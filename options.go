package shamir

import (
	"context"
	"crypto/x509"
	"fmt"
	"sync"
	"time"

	username "github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/internal/transport/pinfile"
)

// Credentials prove who the user is: Password or Key. The zero value is none.
// A value made with Password retains its password for future logins. Each Client keeps its own
// copy until Close or SetCredentials.
type Credentials struct {
	account string
	// make gives credentials of its own to each client, and how to wipe them.
	make func(account string) (link.Credentials, func())
}

// Password logs in with a password. The account may be left to the address,
// shamir+tcp://alice@db.example.com: then it is empty here.
//
// The server counts wrong passwords and locks the account, so a password that it refuses is
// not sent again: every further call fails with ErrLoginRefused until SetCredentials. When
// the connection broke before the server had answered, nobody knows; then the password is
// sent once more, but not before Error.NotBefore.
func Password(account, password string) Credentials {
	secret := crypto.NewSecret([]byte(password))
	return Credentials{account: account, make: func(account string) (link.Credentials, func()) {
		own := secret.Clone()
		return link.Password{Account: account, Secret: own}, own.Wipe
	}}
}

// Signer is an Ed25519 login key: in memory, in an agent or in a hardware module.
type Signer interface {
	// PublicKey gives the raw public key.
	PublicKey() [32]byte
	// Sign signs the message exactly as given. It may wait, until ctx ends.
	Sign(ctx context.Context, message []byte) ([]byte, error)
}

// NewSigner keeps a login key in memory. seed has the 32 bytes that an Ed25519 key is made
// of; the caller clears them afterwards.
func NewSigner(seed []byte) (Signer, error) {
	key, err := credential.NewEd25519(seed)
	if err != nil {
		return nil, invalid("the seed of a login key has 32 bytes", err)
	}
	return key, nil
}

// Key logs in with a key that was enrolled for the account; id is the name that the server
// has given it. The pin of the server has to be known before.
func Key(account, id string, signer Signer) Credentials {
	return Credentials{account: account, make: func(account string) (link.Credentials, func()) {
		return link.Key{Account: account, ID: id, Signer: signer}, func() {}
	}}
}

// Format shows the account and nothing else, whatever the verb is.
func (c Credentials) Format(state fmt.State, _ rune) {
	_, _ = fmt.Fprintf(state, "shamir.Credentials{account: %q}", c.account)
}

// of makes the credentials for the account of the address, or for their own.
func (c Credentials) of(account string) (link.Credentials, func(), error) {
	switch {
	case c.make == nil:
		return nil, nil, invalid("the credentials are missing: use Password or Key", nil)
	case account == "":
		account = c.account
	case c.account != "" && !isSameAccount(c.account, account):
		return nil, nil, invalid("the address and the credentials name different accounts", nil)
	}
	if account == "" {
		return nil, nil, invalid("neither the address nor the credentials name the account", nil)
	}
	with, wipe := c.make(account)
	return with, wipe, nil
}

// isSameAccount compares names as the server does, for which Alice and alice are one account.
func isSameAccount(one, other string) bool {
	first, err := username.Normalize(one)
	second, also := username.Normalize(other)
	// The login refuses a name that can be none.
	return one == other || err == nil && also == nil && first == second
}

// Pin is SHA-256 of the public key of a server. A login proves possession of that key; with TLS,
// the proof is bound to the TLS connection. A pin does not encrypt plain=1: a live relay can read
// or change traffic. On a shared host use TLS, or a local socket in a directory only the server's
// user can write.
type Pin [32]byte

// String is the pin in hexadecimal.
func (p Pin) String() string { return identity.Pin(p).String() }

// ParsePin reads a pin in hexadecimal or in base64url.
func ParsePin(text string) (Pin, error) {
	pin, err := address.ParsePin(text)
	if err != nil {
		return Pin{}, invalid("a pin is 32 bytes in hexadecimal or base64url", err)
	}
	return Pin(*pin), nil
}

// PinStore keeps the pins of known servers, by the name of the server: host:port, or the
// local address. Its methods are called by several goroutines.
type PinStore interface {
	// Pin gives the pin of a server, or nil for one that was never saved. An error is not
	// the same: then the client does not connect.
	Pin(ctx context.Context, server string) (*Pin, error)
	// Save puts pin in the place of previous. When another one than previous is stored, and
	// not pin itself, it changes nothing and returns ErrPinChanged.
	Save(ctx context.Context, server string, previous *Pin, pin Pin) error
}

// ErrPinChanged says that the stored pin is not the one the caller has started from.
const ErrPinChanged Code = "pin_store_changed"

// pins gives a public store the types of the login.
type pins struct{ store PinStore }

func (p pins) Pin(ctx context.Context, server string) (*identity.Pin, error) {
	pin, err := p.store.Pin(ctx, server)
	return (*identity.Pin)(pin), err
}

func (p pins) Save(ctx context.Context, server string, previous *identity.Pin, pin identity.Pin) error {
	return p.store.Save(ctx, server, (*Pin)(previous), Pin(pin))
}

// asked is a store that only a function answers for.
type asked func(ctx context.Context, server string) (*Pin, error)

func (f asked) Pin(ctx context.Context, server string) (*identity.Pin, error) {
	pin, err := f(ctx, server)
	return (*identity.Pin)(pin), err
}

// Save is never reached: such a client accepts neither a new server nor another key.
func (asked) Save(context.Context, string, *identity.Pin, identity.Pin) error {
	return invalid("a function can not keep the pin of a server", nil)
}

// Limits are the deadlines and numbers of a client. Zero is the default of each.
type Limits struct {
	// Connect bounds opening the connection, 10 seconds by default. Login bounds the login
	// before writing the password proof, 30 seconds by default. A separate 45-second deadline
	// starts before that write and covers it and the server's response. Answer below is only for
	// ping replies.
	Connect, Login time.Duration
	// Request bounds a request whose context has no deadline, 35 seconds by default: 5
	// seconds more than the server gives a batch that says nothing. A batch that asks for
	// more with query.MaxExecutionTime gets that time and 5 seconds. A negative one is no
	// bound. By default an operation that the server runs to its end whatever it takes, such
	// as the build of an index or a migration, has none; a bound that is set here holds for
	// it too.
	Request time.Duration
	// Write bounds the writing of one request, 30 seconds by default.
	Write time.Duration
	// Quiet is how long the server may say nothing before the client asks whether it is
	// there, a minute by default, and Answer how long it may take to answer, 20 seconds by
	// default. A connection without an answer is given up. A negative Quiet asks never;
	// then the server ends a client that is idle.
	Quiet, Answer time.Duration
	// Requests is how many requests the server takes from one connection at once, 32 by
	// default and at least 2. One of them is kept for the ping and the logout, so that a
	// connection full of long requests is not taken for a dead one; so 31 of this program
	// run at once, and the others wait here. Change it together with the setting of the
	// server.
	Requests int
	// Retries is how often a request is sent again that certainly was not carried out and
	// can succeed later, see Error.Retryable: 0 by default, and the caller decides. The
	// pauses begin with a tenth of a second and grow. A request that may have run is never
	// repeated. What the server refuses because the session sends more requests than it takes in
	// a second is not counted: that is sent again in any case, until the context ends.
	Retries int
}

const (
	// margin is what a request may take beside the time that the server gives a batch.
	margin         = 5 * time.Second
	defaultRequest = 30*time.Second + margin

	defaultRequests = link.DefaultInFlight
)

// Option changes how a client works.
type Option func(*options)

type options struct {
	limits Limits
	// stores and pins count how often a store and a pin were given.
	store          identity.Store
	stores, pins   int
	pin            *Pin
	acceptNew      bool
	acceptRotation bool
	roots          *x509.CertPool
	serverName     string
	quic           channel.QUICDialer
	err            error
}

func (o *options) fail(err error) {
	if o.err == nil {
		o.err = err
	}
}

func (o *options) keep(store identity.Store) {
	o.store = store
	o.stores++
}

// WithLimits sets the deadlines and numbers of a client, all of them: what is zero in limits is
// the default, also when an option before has set it.
func WithLimits(limits Limits) Option {
	return func(o *options) {
		if min(limits.Connect, limits.Login, limits.Write, limits.Answer) < 0 || min(limits.Requests, limits.Retries) < 0 {
			o.fail(invalid("a limit is negative: only Request and Quiet can be, for none", nil))
		}
		if limits.Requests == 1 {
			o.fail(invalid("Requests is at least 2: one place is kept for the ping and the logout", nil))
		}
		o.limits = limits
	}
}

// WithPin sets the expected pin of the server. Every connection must prove that key, or its
// verified rotation when TrustRotation is set. It can stand in the address too: ?pin=...
// A pin authenticates the server but does not encrypt plain=1: a live relay can read or change
// traffic. On a shared host use TLS, or a local socket in a directory only the server's user can
// write.
//
// Beside WithPinFile or WithPins it is the expected pin when the store has none. The store gets
// the pin the login proves: this one, or its verified rotation with TrustRotation. Another pin
// in the store is ErrPinMismatch, and nothing is changed there.
func WithPin(pin Pin) Option {
	return func(o *options) {
		o.pin = &pin
		o.pins++
	}
}

// WithPinFile keeps the pins of servers in a file, which several programs may share. Whoever
// can write it chooses which server is trusted, so on Unix a file or a directory is refused
// that others may write; on Windows put it where only its user may write.
func WithPinFile(path string) Option {
	return func(o *options) {
		store, err := pinfile.New(path)
		if err != nil {
			o.fail(invalid("the file for pins needs a path", err))
			return
		}
		o.keep(store)
	}
}

// WithPins keeps the pins of servers in a store of the caller.
func WithPins(store PinStore) Option {
	return func(o *options) {
		if store == nil {
			o.fail(invalid("the store of pins is nil", nil))
			return
		}
		o.keep(pins{store})
	}
}

// WithPinFunc asks a function for the pin of a server. It returns nil for a server that it
// does not know, which is refused then: a function can not keep a new pin.
func WithPinFunc(pin func(ctx context.Context, server string) (*Pin, error)) Option {
	return func(o *options) {
		if pin == nil {
			o.fail(invalid("the function for pins is nil", nil))
			return
		}
		o.keep(asked(pin))
	}
}

// TrustNewServer accepts whatever server answers while there is no pin of it, and saves its
// pin. The first connection is not protected against somebody who answers in its place. It
// needs WithPinFile or WithPins: without a memory every start of the program would be the
// first one.
func TrustNewServer() Option { return func(o *options) { o.acceptNew = true } }

// TrustRotation follows a change of the key of the server that its old key has signed, and
// saves the new pin where WithPinFile or WithPins keep it; without one of them it is
// forgotten when the program ends. After a persistent store follows a rotation, remove the old
// WithPin for later starts.
// Whoever has stolen the old key can sign such a change too. Without this option such a
// change is ErrPinRotated.
func TrustRotation() Option { return func(o *options) { o.acceptRotation = true } }

// WithRoots also wants the TLS certificate of the server signed by one of these authorities
// and made for its host. Without it the certificate is not looked at: the pin proves more.
func WithRoots(roots *x509.CertPool) Option { return func(o *options) { o.roots = roots } }

// WithServerName is the name in TLS where it is not the host of the address.
func WithServerName(name string) Option { return func(o *options) { o.serverName = name } }

// trust decides which server is accepted.
func (o *options) trust(ctx context.Context, target address.Target) (link.Trust, error) {
	trust := link.Trust{AcceptNew: o.acceptNew || target.AcceptNew, AcceptRotation: o.acceptRotation, Pins: o.store}
	pin := (*identity.Pin)(o.pin)
	if target.Pin != nil {
		o.pins++
		pin = target.Pin
	}
	if o.stores > 1 || o.pins > 1 {
		return trust, invalid("the pin of the server, or the store for it, is given more than once", nil)
	}
	if _, isFunction := o.store.(asked); isFunction && (trust.AcceptNew || trust.AcceptRotation || pin != nil) {
		return trust, invalid("a function can not keep a new pin: use WithPins or WithPinFile", nil)
	}
	if trust.AcceptNew && trust.Pins == nil {
		return trust, invalid("to trust a new server needs a store for its pin: WithPinFile, or WithPins with one of your own. "+
			"Without it every start of the program would trust whoever answers", nil)
	}
	if trust.Pins == nil {
		// It lasts as long as the client: after a reconnect it is the same server.
		trust.Pins = identity.NewMemoryStore()
	}
	server := target.Endpoint.Authority()
	if pin == nil {
		if _, isFunction := o.store.(asked); !isFunction {
			trust.Pins = &pinBoundStore{
				store: trust.Pins, acceptNew: trust.AcceptNew, rotation: trust.AcceptRotation,
			}
		}
		return trust, nil
	}
	trust.First = pin
	stored, err := trust.Pins.Pin(ctx, server)
	if err != nil {
		return trust, fault.Wrap(fault.Local, fault.CodeEnvironment, "pin", "the pin of the server can not be read", err)
	} else if stored != nil && !stored.Equal(*pin) {
		return trust, &Error{Code: ErrPinMismatch, Message: fmt.Sprintf("the store has the pin %s of the server %s, and the program expects %s: "+
			"when the server has changed its key, leave out the older one", stored, server, pin), Outcome: NotApplied}
	}
	initial := (*identity.Pin)(nil)
	if stored != nil {
		copy := *stored
		initial = &copy
	}
	trust.Pins = &pinBoundStore{
		store: trust.Pins, pin: *pin, bound: true, remember: stored != nil,
		rotation: trust.AcceptRotation, initialRead: true, initial: initial,
	}
	return trust, nil
}

type pinBoundStore struct {
	mu          sync.Mutex
	store       identity.Store
	pin         identity.Pin
	bound       bool
	remember    bool
	acceptNew   bool
	rotation    bool
	initialRead bool
	initial     *identity.Pin
	fallback    *identity.Pin
	lostPins    map[*identity.Pin]struct{}
}

func (s *pinBoundStore) Pin(ctx context.Context, server string) (*identity.Pin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var stored *identity.Pin
	if s.initialRead {
		stored, s.initialRead, s.initial = s.initial, false, nil
	} else {
		var err error
		stored, err = s.store.Pin(ctx, server)
		if err != nil {
			return nil, err
		}
	}
	if stored == nil {
		if s.remember {
			if s.fallback == nil || *s.fallback != s.pin {
				pin := s.pin
				s.fallback = &pin
				if s.lostPins == nil {
					s.lostPins = make(map[*identity.Pin]struct{})
				}
				s.lostPins[s.fallback] = struct{}{}
			}
			return s.fallback, nil
		}
		return nil, nil
	}
	if s.bound && !stored.Equal(s.pin) {
		return nil, fault.New(fault.Identity, fault.CodePinMismatch, "pin", "the stored pin no longer matches WithPin or its verified rotation")
	}
	s.pin, s.bound, s.remember = *stored, true, true
	copy := *stored
	return &copy, nil
}

func (s *pinBoundStore) Save(ctx context.Context, server string, previous *identity.Pin, pin identity.Pin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bound {
		if !pin.Equal(s.pin) && !s.rotation {
			return fault.New(fault.Identity, fault.CodePinMismatch, "pin", "the server no longer matches WithPin or its verified rotation")
		}
	} else if !s.acceptNew && !s.rotation {
		return fault.New(fault.Identity, fault.CodePinMismatch, "pin", "the server has no proven previous pin for a rotation")
	}
	if previous != nil && (!s.bound || !previous.Equal(s.pin)) {
		return fault.New(fault.Identity, fault.CodePinMismatch, "pin", "the stored pin no longer matches WithPin")
	}
	actual := previous
	var lostPin *identity.Pin
	if previous != nil {
		if _, lost := s.lostPins[previous]; lost {
			actual, lostPin = nil, previous
		}
	}
	if err := s.store.Save(ctx, server, actual, pin); err != nil {
		return err
	}
	if lostPin != nil {
		delete(s.lostPins, lostPin)
	}
	s.pin, s.bound, s.remember = pin, true, true
	s.fallback = nil
	return nil
}
