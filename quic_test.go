package shamir_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	endpoint "github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// These are tests of what the client does with the connections of a dialer. This module has no
// QUIC, so the TLS of these is real, and TCP is under it. QUIC itself is tested in the module
// quic.

// overTCP is what a dialer gives. aborted counts the connections that the client has given up.
type overTCP struct {
	*tls.Conn
	aborted *atomic.Int32
}

func (c overTCP) Abort() {
	c.aborted.Add(1)
	_ = c.NetConn().Close()
}

// dialer opens such connections. change does to the configuration what a dialer must not do.
func dialer(aborted *atomic.Int32, change func(config *tls.Config)) shamir.QUICDialer {
	return func(ctx context.Context, address string, config *tls.Config) (shamir.QUICConn, error) {
		raw, err := new(net.Dialer).DialContext(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		if change != nil {
			change(config)
		}
		conn := tls.Client(raw, config)
		if err := conn.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return overTCP{conn, aborted}, nil
	}
}

func inTime(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), peer.Patience)
	t.Cleanup(cancel)
	return ctx
}

func wantCode(t *testing.T, what string, err error, code shamir.Code, outcome shamir.Outcome) *shamir.Error {
	t.Helper()
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, code) || failure.Outcome != outcome {
		t.Errorf("%s: got %v, want %s, %v", what, err, code, outcome)
		return &shamir.Error{}
	}
	return failure
}

// quicServer returns a server, its address and what logs in there.
func quicServer(t *testing.T) (server *peer.Server, addr string, key shamir.Credentials, pin shamir.Option) {
	t.Helper()
	server = peer.NewServer(t)
	// The reply to a ping.
	server.Handle = func(s *peer.Session, r peer.Request) error { return s.Reply(r.ID, []byte{0}) }
	l := peer.Listen(t, endpoint.QUIC)
	server.Serve(t, l)
	return server, l.Endpoint.String(), shamir.Key(peer.Account, peer.KeyID, server.Signer()), shamir.WithPin(shamir.Pin(server.Pin()))
}

// nothing is what a dialer gives by mistake: a pointer that is nil, in an interface that is not.
type nothing struct{ shamir.QUICConn }

func TestQUICNeedsItsModule(t *testing.T) {
	_, addr, key, pin := quicServer(t)
	for name, option := range map[string]shamir.Option{
		"no dialer":                pin,
		"a dialer that is nil":     shamir.WithQUIC(nil),
		"a dialer without a reply": shamir.WithQUIC(func(context.Context, string, *tls.Config) (shamir.QUICConn, error) { return nil, nil }),
		"a dialer that gives nil": shamir.WithQUIC(func(context.Context, string, *tls.Config) (shamir.QUICConn, error) {
			var conn *nothing
			return conn, nil
		}),
	} {
		_, err := shamir.Open(inTime(t), addr, key, option)
		failure := wantCode(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
		if name == "no dialer" && !strings.Contains(failure.Message, "quic.Transport()") {
			t.Errorf("the error does not say what to do: %v", err)
		}
	}
}

func TestQUICOfADialer(t *testing.T) {
	server, addr, key, pin := quicServer(t)
	var aborted atomic.Int32
	asked := func(config *tls.Config) {
		if config.MinVersion != tls.VersionTLS13 || !slices.Equal(config.NextProtos, []string{"shamir/1"}) || config.ServerName != "127.0.0.1" ||
			config.ClientSessionCache != nil || !config.InsecureSkipVerify {
			t.Errorf("the dialer gets the configuration %+v", config)
		}
	}
	for _, credentials := range []shamir.Credentials{key, shamir.Password(peer.Account, peer.Password)} {
		client, err := shamir.Open(inTime(t), addr, credentials, pin, shamir.WithQUIC(dialer(&aborted, asked)))
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Ping(inTime(t)); err != nil {
			t.Error(err)
		}
		if err := client.Close(inTime(t)); err != nil {
			t.Error(err)
		}
	}
	if got, want := server.Events(), []string{"key", "logout", "password", "logout"}; !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

// stranger is a connection with the TLS state of another one.
type stranger struct {
	shamir.QUICConn
	state tls.ConnectionState
}

func (s stranger) ConnectionState() tls.ConnectionState { return s.state }

// A dialer that asks less of the server than the client wants is noticed, and the connection
// given up before the client has said anything that somebody could use.
func TestWhatADialerCanNotLeaveOut(t *testing.T) {
	server, addr, key, pin := quicServer(t)
	var aborted atomic.Int32
	other := peer.Listen(t, endpoint.QUIC)
	otherServer := peer.NewServer(t)
	otherServer.Serve(t, other)
	plain := dialer(&aborted, nil)
	// with gives the connection a state that is not its own.
	with := func(state func(ctx context.Context, config *tls.Config) tls.ConnectionState) shamir.QUICDialer {
		return func(ctx context.Context, address string, config *tls.Config) (shamir.QUICConn, error) {
			conn, err := plain(ctx, address, config)
			if err != nil {
				return nil, err
			}
			return stranger{conn, state(ctx, config)}, nil
		}
	}
	memory := tls.NewLRUClientSessionCache(1)
	var isResumed atomic.Bool
	remembering := func(ctx context.Context, address string, config *tls.Config) (shamir.QUICConn, error) {
		config.ClientSessionCache = memory
		conn, err := plain(ctx, address, config)
		if err == nil {
			isResumed.Store(conn.ConnectionState().DidResume)
		}
		return conn, err
	}
	first, err := shamir.Open(inTime(t), addr, key, pin, shamir.WithQUIC(remembering))
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(inTime(t)); err != nil {
		t.Error(err)
	}
	blind := dialer(&aborted, func(config *tls.Config) { config.RootCAs, config.InsecureSkipVerify = nil, true })

	for name, test := range map[string]struct {
		dial    shamir.QUICDialer
		option  shamir.Option
		refusal shamir.Code
	}{
		"no protocol": {dialer(&aborted, func(config *tls.Config) { config.NextProtos = nil }), nil, shamir.ErrProtocol},
		"no state": {with(func(context.Context, *tls.Config) tls.ConnectionState { return tls.ConnectionState{} }), nil,
			shamir.ErrInvalid},
		"no exporter": {with(func(context.Context, *tls.Config) tls.ConnectionState {
			return tls.ConnectionState{Version: tls.VersionTLS13, HandshakeComplete: true, NegotiatedProtocol: "shamir/1"}
		}), nil, shamir.ErrInvalid},
		"the state of another connection": {with(func(ctx context.Context, config *tls.Config) tls.ConnectionState {
			conn, err := plain(ctx, other.Endpoint.DialAddress(), config.Clone())
			if err != nil {
				t.Error(err)
				return tls.ConnectionState{}
			}
			defer conn.Abort()
			return conn.ConnectionState()
		}), nil, "identity_sig_invalid"},
		"an earlier session":                 {remembering, nil, shamir.ErrInvalid},
		"a certificate of another authority": {blind, shamir.WithRoots(x509.NewCertPool()), shamir.ErrCertificate},
	} {
		given := aborted.Load()
		_, err := shamir.Open(inTime(t), addr, key, pin, test.option, shamir.WithQUIC(test.dial))
		wantCode(t, name, err, test.refusal, shamir.NotApplied)
		if aborted.Load() == given {
			t.Errorf("%s: the connection was left open", name)
		}
	}
	if !isResumed.Load() {
		t.Error("no connection has continued an earlier session of TLS, so nothing was tried with one")
	}
	events := server.Events()
	if count := len(slices.DeleteFunc(events, func(event string) bool { return event != "key" })); count != 1 {
		t.Errorf("%d logins went through, want the first one only", count)
	}
	// The same dialer passes when the certificate is right.
	client, err := shamir.Open(inTime(t), addr, key, pin, shamir.WithRoots(peer.Roots(t)), shamir.WithQUIC(blind))
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(inTime(t)); err != nil {
		t.Error(err)
	}
}

func TestErrorsOfADialer(t *testing.T) {
	_, addr, key, pin := quicServer(t)
	const unknownProtocol tls.AlertError = 120
	for name, test := range map[string]struct {
		err  error
		code shamir.Code
	}{
		"no connection":       {errors.New("the network is unreachable"), shamir.ErrConnection},
		"another protocol":    {fmt.Errorf("the handshake: %w", unknownProtocol), shamir.ErrProtocol},
		"another alert":       {fmt.Errorf("the handshake: %w", tls.AlertError(40)), shamir.ErrConnection},
		"a wrong certificate": {fmt.Errorf("the handshake: %w", &tls.CertificateVerificationError{Err: errors.New("unknown")}), shamir.ErrCertificate},
	} {
		_, err := shamir.Open(inTime(t), addr, key, pin, shamir.WithQUIC(func(context.Context, string, *tls.Config) (shamir.QUICConn, error) {
			return nil, test.err
		}))
		failure := wantCode(t, name, err, test.code, shamir.NotApplied)
		if !errors.Is(err, test.err) || failure.Retryable != (test.code == shamir.ErrConnection) {
			t.Errorf("%s: %+v", name, failure)
		}
	}
}

// One address of a name has answered and is not the right server, another one says nothing. That
// the time is over then changes nothing of the answer.
func TestARefusalAtTheEndOfTheTime(t *testing.T) {
	_, addr, key, pin := quicServer(t)
	refusal := &tls.CertificateVerificationError{Err: errors.New("unknown")}
	_, err := shamir.Open(inTime(t), addr, key, pin, shamir.WithLimits(shamir.Limits{Connect: 20 * time.Millisecond}), shamir.WithQUIC(
		func(ctx context.Context, _ string, _ *tls.Config) (shamir.QUICConn, error) {
			<-ctx.Done()
			return nil, refusal
		}))
	if failure := wantCode(t, "a refusal", err, shamir.ErrCertificate, shamir.NotApplied); failure.Retryable {
		t.Errorf("another try is of no use: %+v", failure)
	}
}

// dying is a connection that ends without a word to the reader. The error of a write is
// net.ErrClosed, as that of the QUIC libraries is whoever has ended the connection.
type dying struct {
	shamir.QUICConn
	isDead *atomic.Bool
}

func (d dying) Write(p []byte) (int, error) {
	if d.isDead.Load() {
		return 0, fmt.Errorf("no recent network activity: %w", net.ErrClosed)
	}
	return d.QUICConn.Write(p)
}

// Only the write knows that the connection is gone, and the request must not wait for the
// reader.
func TestAWriteOnADeadConnection(t *testing.T) {
	_, addr, key, pin := quicServer(t)
	var aborted atomic.Int32
	var isDead atomic.Bool
	plain := dialer(&aborted, nil)
	client, err := shamir.Open(inTime(t), addr, key, pin, shamir.WithQUIC(
		func(ctx context.Context, address string, config *tls.Config) (shamir.QUICConn, error) {
			conn, err := plain(ctx, address, config)
			if err != nil {
				return nil, err
			}
			return dying{conn, &isDead}, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	isDead.Store(true)
	done := make(chan error, 1)
	go func() { done <- client.Ping(context.Background()) }()
	wantCode(t, "a request on a dead connection", peer.Soon(t, "the error of the request", done), shamir.ErrConnection, shamir.NotApplied)
	isDead.Store(false)
	if err := client.Ping(inTime(t)); err != nil {
		t.Errorf("a request on the next connection: %v", err)
	}
	if err := client.Close(inTime(t)); err != nil {
		t.Error(err)
	}
}

// unheard is a connection whose server reads no further and never says that it has ended. Its
// writes fail once so many have gone through.
type unheard struct {
	channel.QUICConn
	left *atomic.Int32
}

func (u unheard) Write(p []byte) (int, error) {
	if u.left.Add(-1) < 0 {
		return 0, io.EOF
	}
	return u.QUICConn.Write(p)
}

// A write that fails leaves the word to the reader. When that hears nothing, the wait for it has
// an end all the same: that of the login, and after it the time for the last replies.
func TestAWriteWhoseReaderHearsNothing(t *testing.T) {
	server := peer.NewServer(t)
	l := peer.Listen(t, endpoint.QUIC)
	server.Serve(t, l)
	var aborted, left atomic.Int32
	plain := dialer(&aborted, nil)
	c := link.Config{
		Endpoint: l.Endpoint, Trust: link.Trust{Pins: identity.NewMemoryStore(), First: new(server.Pin())},
		Channel: channel.Options{QUIC: func(ctx context.Context, address string, config *tls.Config) (channel.QUICConn, error) {
			conn, err := plain(ctx, address, config)
			if err != nil {
				return nil, err
			}
			return unheard{conn, &left}, nil
		}},
		Linger: 50 * time.Millisecond,
	}
	key := link.Key{Account: peer.Account, ID: peer.KeyID, Signer: server.Signer()}

	// The login writes two frames.
	left.Store(2)
	opened, err := link.Open(inTime(t), c, key)
	if err != nil {
		t.Fatal(err)
	}
	_, err = opened.Do(inTime(t), []byte("a"))
	var refused *link.RequestError
	if !errors.As(err, &refused) || refused.Outcome != link.Unknown || !errors.Is(err, fault.ErrTransport) {
		t.Errorf("a request that was not written: %v", err)
	}
	peer.Soon(t, "the end of the link", opened.Gone())

	left.Store(1)
	c.LoginTimeout = 500 * time.Millisecond
	_, err = link.Open(inTime(t), c, key)
	var opening *link.OpenError
	if !errors.As(err, &opening) || opening.Stage != link.StageProof || !errors.Is(err, fault.ErrTransport) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a login whose proof was not written: %v", err)
	}
}
