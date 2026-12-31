// Package channel opens connections that carry frames: TCP with TLS 1.3, TCP
// without TLS on loopback, the native WebSocket endpoint, Unix sockets and named
// pipes, and QUIC with a dialer of another module. A channel knows nothing of
// sessions but what the login is bound to.
package channel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"reflect"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

// Channel is an open connection. One goroutine may read while another writes;
// Close may come from any. After an error of Read or Write, and after a ctx that
// ended during one of them, the channel is over: Close it. When this side ended
// it, the other call at work gets that cause, never an end of the server.
type Channel interface {
	// Binding is what the login is bound to, taken from this very connection.
	Binding() identity.Binding
	// Read returns the payload of the next frame, of at most limit bytes.
	Read(ctx context.Context, limit int) ([]byte, error)
	// Write sends payload as one frame and keeps nothing of it. ctx is the
	// deadline: a peer that stops reading would hold the call for ever.
	Write(ctx context.Context, payload []byte) error
	// Cut reports, after Read failed, that the connection ended without a word of
	// the server, so that anyone on the path may have ended it.
	Cut() bool
	// Close ends the connection and every call at work. If farewell is not zero,
	// it tells the server first and takes at most that long.
	Close(farewell time.Duration)
}

// DefaultTimeout bounds the opening of a channel, as in the other clients.
const DefaultTimeout = 10 * time.Second

// Options say how a channel is opened. The zero value is right for most.
type Options struct {
	// Timeout bounds the opening; DefaultTimeout when zero.
	Timeout time.Duration
	// Roots, if it is set, are the authorities that must have signed the TLS
	// certificate, which must also name the host. When nil the certificate is not
	// checked: the login itself proves the server, over the exporter of this very
	// TLS connection and against the pin (TRANSPORT_TCP.md, 3.3). The clients for
	// Rust and Node do the same; the one for TypeScript checks the certificate
	// unless it is told not to.
	Roots *x509.CertPool
	// ServerName is the name in TLS where it is not the host that is dialled.
	ServerName string
	// QUIC opens the connections to endpoints of that kind, which need one.
	QUIC QUICDialer
}

// QUICDialer opens a QUIC connection to address, host:port, with this configuration of TLS.
type QUICDialer func(ctx context.Context, address string, config *tls.Config) (QUICConn, error)

// QUICConn is a QUIC connection with its one stream. shamir.QUICConn says what it has to
// keep.
type QUICConn interface {
	io.ReadWriteCloser
	ConnectionState() tls.ConnectionState
	Abort()
}

// ALPN is the application protocol of the native profile (TRANSPORT_QUIC.md, 1).
const ALPN = "shamir/1"

// CodeCertificate is the code of a certificate that Options.Roots do not vouch for.
const CodeCertificate = "certificate_rejected"

const step = "open"

// Open connects to e. A connection that failed is a fault of the kind Transport,
// one that ctx gave up Local.
func Open(ctx context.Context, e address.Endpoint, o Options) (Channel, error) {
	limit := o.Timeout
	if limit == 0 {
		limit = DefaultTimeout
	}
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	c, err := open(within, e, o)
	if err == nil {
		return c, nil
	}
	if ctx.Err() != nil {
		return nil, fault.Wrap(fault.Local, fault.CodeCanceled, step, "nobody waits for the connection", ctx.Err())
	}
	var known *fault.Error
	if errors.As(err, &known) && known.Kind != fault.Transport && !errors.Is(err, context.DeadlineExceeded) {
		// A server has answered. That another address of its name was silent changes nothing.
		return nil, err
	}
	if within.Err() != nil {
		detail := "the server did not answer in time"
		if e.Kind() == address.QUIC {
			// Whatever stops UDP on the way says nothing about it.
			detail += "; check that its UDP port can be reached"
		}
		return nil, fault.Wrap(fault.Transport, fault.CodeIO, step, detail, within.Err())
	}
	return nil, err
}

func open(ctx context.Context, e address.Endpoint, o Options) (Channel, error) {
	switch e.Kind() {
	case address.Local:
		conn, err := dialLocal(ctx, e.Path())
		if err != nil {
			return nil, failed(err)
		}
		return newStream(conn, conn, nil, identity.LocalSocket()), nil
	case address.Plain:
		dialer := net.Dialer{ControlContext: loopbackOnly}
		conn, err := dialer.DialContext(ctx, "tcp", e.DialAddress())
		if err != nil {
			return nil, failed(err)
		}
		binding, err := plainBinding(conn)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return newStream(conn, conn, nil, binding), nil
	case address.TLS, address.WebSocket:
		var dialer net.Dialer
		raw, err := dialer.DialContext(ctx, "tcp", e.DialAddress())
		if err != nil {
			return nil, failed(err)
		}
		c, err := secured(ctx, raw, e, o)
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		return c, nil
	case address.QUIC:
		return overQUIC(ctx, e, o)
	default:
		return nil, fault.New(fault.Local, fault.CodeInput, step, "there is no address")
	}
}

// config is that of TLS for every transport which has it.
func config(e address.Endpoint, o Options) *tls.Config {
	name := o.ServerName
	if name == "" {
		name = e.Host()
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: name,
		RootCAs:    o.Roots,
		// The proof of the server is the signature of its own key over the
		// exporter, which the login checks; see Options.Roots.
		InsecureSkipVerify: o.Roots == nil,
	}
}

// secured puts TLS on raw, and WebSocket on that where e asks for it.
func secured(ctx context.Context, raw net.Conn, e address.Endpoint, o Options) (Channel, error) {
	watch := identity.Watch(raw)
	conn := tls.Client(watch, config(e, o))
	if err := conn.HandshakeContext(ctx); err != nil {
		return nil, failed(err)
	}
	if e.Kind() == address.TLS {
		binding, err := identity.TLS(conn.ConnectionState())
		if err != nil {
			return nil, err
		}
		return newStream(conn, raw, watch, binding), nil
	}
	binding, err := identity.WebSocketTLS(conn.ConnectionState())
	if err != nil {
		return nil, err
	}
	return upgrade(ctx, conn, raw, watch, e.Authority(), binding)
}

// overQUIC takes a connection of the dialer. The value that the login is bound to and
// everything else that TLS has to have proven comes from its state, not from its word.
func overQUIC(ctx context.Context, e address.Endpoint, o Options) (Channel, error) {
	if o.QUIC == nil {
		return nil, fault.New(fault.Local, fault.CodeInput, step,
			"QUIC is a module of its own: give the option quic.Transport() of github.com/shamir-db/shamir-db-go/quic")
	}
	wanted := config(e, o)
	wanted.NextProtos = []string{ALPN}
	conn, err := o.QUIC(ctx, e.DialAddress(), wanted.Clone())
	if err != nil {
		return nil, failed(err)
	}
	if held := reflect.ValueOf(conn); !held.IsValid() || held.Kind() == reflect.Pointer && held.IsNil() {
		return nil, fault.New(fault.Local, fault.CodeInput, step, "the dialer of QUIC gave neither a connection nor an error")
	}
	state := conn.ConnectionState()
	binding, err := identity.QUICTLS(state)
	if err == nil {
		err = proven(state, wanted)
	}
	if err != nil {
		conn.Abort()
		return nil, err
	}
	// The end of a QUIC connection is encrypted like all of it, so there is nothing to
	// watch: whoever cuts it can only bring silence.
	return newStream(foreign{conn}, aborter{conn}, nil, binding), nil
}

// proven checks that a dialer has used the configuration wanted. The exporter comes from
// crypto/tls alone, but a configuration of its own may ask less of the server.
func proven(state tls.ConnectionState, wanted *tls.Config) error {
	if state.NegotiatedProtocol != ALPN {
		return noProtocol(nil)
	}
	if state.DidResume {
		// With a memory of earlier sessions comes early data, which can be replayed.
		return fault.New(fault.Local, fault.CodeInput, step, "the TLS connection continues an earlier one")
	}
	if wanted.RootCAs == nil {
		return nil
	}
	if len(state.PeerCertificates) == 0 {
		return untrusted(errors.New("the server has shown none"))
	}
	chain := x509.NewCertPool()
	for _, certificate := range state.PeerCertificates[1:] {
		chain.AddCert(certificate)
	}
	_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{
		Roots: wanted.RootCAs, Intermediates: chain, DNSName: wanted.ServerName,
	})
	if err != nil {
		return untrusted(err)
	}
	return nil
}

func untrusted(err error) error {
	return fault.Wrap(fault.Identity, CodeCertificate, step, "the certificate is not one of the given authorities", err)
}

func noProtocol(err error) error {
	return fault.Wrap(fault.Protocol, fault.CodeLayout, step, "the server does not speak the protocol "+ALPN+" here", err)
}

// loopbackOnly stops a connection before its first packet: the name that was
// dialled may stand for any address.
func loopbackOnly(_ context.Context, _, addr string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(addr)
	if err != nil {
		return err
	}
	_, err = identity.PlainTCP(target.Addr())
	return err
}

func plainBinding(conn net.Conn) (identity.Binding, error) {
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return identity.Binding{}, fault.New(fault.Local, fault.CodeInput, step, "the connection has no address")
	}
	return identity.PlainTCP(remote.AddrPort().Addr())
}

// noApplicationProtocol is the alert of a server that knows no protocol of the client
// (RFC 7301, 3.2). Package tls has no name for it.
const noApplicationProtocol tls.AlertError = 120

// failed says who is at fault when a connection did not open.
func failed(err error) error {
	var known *fault.Error
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	switch {
	case errors.As(err, &known):
		return known
	case errors.As(err, &certificate):
		return untrusted(err)
	case errors.As(err, &record):
		return fault.Wrap(fault.Protocol, fault.CodeLayout, step, "the server does not speak TLS here", err)
	case errors.As(err, &alert) && alert == noApplicationProtocol:
		return noProtocol(err)
	}
	return fault.Wrap(fault.Transport, fault.CodeIO, step, "no connection to the server", err)
}

// ending remembers why this side has closed a channel. The first cause stays.
type ending struct {
	cause atomic.Pointer[fault.Error]
}

func (e *ending) set(cause *fault.Error) { e.cause.CompareAndSwap(nil, cause) }

// of returns the cause of this side, or err when it has not closed the channel:
// what a closed connection says to a call at work is no word of the server.
func (e *ending) of(err error) error {
	if cause := e.cause.Load(); err != nil && cause != nil {
		return cause
	}
	return err
}

// closedHere is the cause of Close. The link knows a better one.
var closedHere = fault.New(fault.Transport, fault.CodeIO, "", "the connection was closed on this side")

// during runs op. When ctx ends before op returns, it gives the channel up with a
// cause that says so to the other call at work.
func during(ctx context.Context, what string, abort func(cause *fault.Error), op func() error) error {
	if err := ctx.Err(); err != nil {
		return givenUp(err)
	}
	stop := context.AfterFunc(ctx, func() { abort(fault.Wrap(fault.Transport, fault.CodeIO, "", what, ctx.Err())) })
	err := op()
	if !stop() {
		return givenUp(ctx.Err())
	}
	return err
}

const (
	readGivenUp  = "a frame did not come in time"
	writeGivenUp = "a frame could not be written in time: the server does not read"
)

func givenUp(err error) error {
	return fault.Wrap(fault.Local, fault.CodeCanceled, "", "nobody waits for the frame", err)
}

// framed adds the length prefix. The caller clears the result.
func framed(payload []byte) ([]byte, error) {
	return frame.Append(nil, payload, frame.MaxAfterLogin)
}
