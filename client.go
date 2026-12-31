package shamir

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/ids/dictionary"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// Client is a session with a server. It is for many goroutines, whose requests share one
// connection and wait for each other only when the server has enough to do, or has got more of
// them than it takes from a session in a second. How long, the context of each says.
//
// When the connection breaks, requests at work fail with an *Error that says what is known
// about them, and the next request opens another connection: it continues the session, or logs
// in again.
type Client struct {
	exchange *exchange.Exchange
	names    *dictionary.Cache
	limits   Limits

	mu     sync.Mutex
	closed bool
	// sessions numbers the session of each link, from 1; begun is the last number.
	sessions map[*link.Link]uint64
	begun    uint64
	// account is that of the session, for SetCredentials.
	account string
	// with is what the next login is made with, and wipe clears it.
	with link.Credentials
	wipe func()
	// awaited are the new passwords of changes whose answer may still come.
	awaited []awaited
	cursors cursors

	transactions transactions
	// changing has room for one, who changes the password.
	changing chan struct{}
}

// Open connects to a server and logs in. The address is one of
//
//	shamir+tcp://alice@db.example.com:7331
//	shamir+ws://db.example.com:7332
//	shamir+quic://db.example.com:7331
//	shamir+tcp://127.0.0.1:7334?plain=1
//	/run/shamir.sock
//	\\.\pipe\shamir
//
// and may have the pin of the server: ?pin=... Without a pin from anywhere the server is
// refused, unless TrustNewServer or ?accept_new_host=1 says otherwise and there is a store
// for the pin; the error has its pin. plain=1 is only for literal loopback IP addresses. It has
// no encryption: a live relay can read or change traffic. On a shared host use TLS, or a local
// socket in a directory only the server's user can write. QUIC needs the option quic.Transport()
// of the module github.com/shamir-db/shamir-db-go/quic.
//
// Every error is an *Error. Close ends the client.
func Open(ctx context.Context, addr string, credentials Credentials, opts ...Option) (*Client, error) {
	var o options
	for _, option := range opts {
		if option != nil {
			option(&o)
		}
	}
	if o.err != nil {
		return nil, o.err
	}
	target, err := address.Parse(addr)
	if err != nil {
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	with, wipe, err := credentials.of(target.Account)
	if err != nil {
		return nil, err
	}
	account := target.Account
	if account == "" {
		account = credentials.account
	}
	trust, err := o.trust(ctx, target)
	if err != nil {
		wipe()
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	c := &Client{
		limits: o.limits, account: account, with: with, wipe: wipe, sessions: map[*link.Link]uint64{},
		changing: make(chan struct{}, 1),
	}
	c.names = dictionary.New(c.control)
	if err = c.start(target.Endpoint, trust, with, o); err == nil {
		_, err = c.exchange.Link(ctx)
	}
	if err != nil {
		// There is no session to end.
		_ = c.Close(ctx)
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	return c, nil
}

func (c *Client) start(endpoint address.Endpoint, trust link.Trust, with link.Credentials, o options) error {
	request, err := named.Parse([]byte(`{"op": "ping"}`))
	if err != nil {
		return err
	}
	ping, err := request.Encode(nil)
	if err != nil {
		return err
	}
	c.exchange, err = exchange.New(exchange.Config{
		Keeper: keeper.Config{
			Credentials: with,
			Link: link.Config{
				Endpoint: endpoint, Trust: trust,
				Channel:      channel.Options{Timeout: o.limits.Connect, Roots: o.roots, ServerName: o.serverName, QUIC: o.quic},
				LoginTimeout: o.limits.Login, WriteTimeout: o.limits.Write, InFlight: cmp.Or(o.limits.Requests, defaultRequests),
			},
		},
		Ping: ping.Body, Quiet: o.limits.Quiet, Answer: o.limits.Answer, Opened: c.opened,
	})
	return err
}

// opened hears of every new connection before a request goes over it.
func (c *Client) opened(l *link.Link) {
	c.names.Apply(l.Session().Dictionaries())
	if !l.Resumed() {
		c.names.AskAgain()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.sessions, func(old *link.Link, _ uint64) bool { return isGone(old) })
	c.awaited = slices.DeleteFunc(c.awaited, func(a awaited) bool {
		if !isGone(a.link) {
			return false
		}
		a.next.drop()
		return true
	})
	if !l.Resumed() {
		c.begun++
		// They have ended with the session that has opened them.
		c.cursors.clear()
	}
	c.sessions[l] = c.begun
}

// isGone reports whether nothing comes over a link any more.
func isGone(l *link.Link) bool {
	select {
	case <-l.Gone():
		return true
	default:
		return false
	}
}

// sessionOf is the number of the session of a link, or 0 when it is long over.
func (c *Client) sessionOf(l *link.Link) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessions[l]
}

// Close logs out, ends the connection and leaves nothing behind. Requests at work fail, those
// that write with an unknown outcome. The error says that the server did not confirm the end:
// it then keeps the session until it runs out. Closing twice is no error.
//
// The logout has the time of ctx, but 2 seconds in any case, also when ctx has ended already,
// as after a signal, or ends meanwhile, and 5 seconds at most when ctx has no deadline.
func (c *Client) Close(ctx context.Context) error {
	c.mu.Lock()
	first := !c.closed
	c.closed = true
	c.mu.Unlock()
	var err error
	if c.exchange != nil {
		err = c.exchange.Close(ctx)
	}
	c.names.Close(errClosed())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wipe()
	for _, a := range c.awaited {
		a.next.drop()
	}
	c.awaited = nil
	if err == nil || !first {
		return nil
	}
	return failed(err, outcome.Effects{}, OutcomeUnknown)
}

// SetCredentials replaces the credentials for the next login, for example with those of a
// login key (LoginKey.Credentials), or after somebody else has changed the password. The
// session at work goes on. The account stays the same. ChangePassword needs no such call.
//
// The client keeps the password or the key that the next login needs, until Close or until this
// call: then it clears the former password as soon as no login at work uses it.
func (c *Client) SetCredentials(credentials Credentials) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errClosed()
	}
	with, wipe, err := credentials.of(c.account)
	if err != nil {
		return err
	}
	if err := c.exchange.SetCredentials(with, c.wipe); err != nil {
		wipe()
		return failed(err, outcome.Effects{}, NotApplied)
	}
	c.with, c.wipe = with, wipe
	return nil
}

func errClosed() *Error {
	return &Error{Code: ErrClosed, Message: "the client was closed", Outcome: NotApplied}
}

func (c *Client) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Ping asks the server for a sign of life.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Do(ctx, NamedJSON(`{"op": "ping"}`))
	return err
}

// Format shows the account, whatever the verb is.
func (c *Client) Format(state fmt.State, _ rune) {
	_, _ = fmt.Fprintf(state, "shamir.Client{account: %q}", c.account)
}
