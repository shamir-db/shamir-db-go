// Package channel opens connections that carry frames: TCP with TLS 1.3, TCP
// without TLS on loopback, the native WebSocket endpoint, Unix sockets and named
// pipes. A channel knows nothing of sessions but what the login is bound to.
package channel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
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
}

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
	if within.Err() != nil {
		return nil, fault.Wrap(fault.Transport, fault.CodeIO, step, "the server did not answer in time", within.Err())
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
	default:
		return nil, fault.New(fault.Local, fault.CodeInput, step, "there is no address")
	}
}

// secured puts TLS on raw, and WebSocket on that where e asks for it.
func secured(ctx context.Context, raw net.Conn, e address.Endpoint, o Options) (Channel, error) {
	name := o.ServerName
	if name == "" {
		name = e.Host()
	}
	watch := identity.Watch(raw)
	conn := tls.Client(watch, &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: name,
		RootCAs:    o.Roots,
		// The proof of the server is the signature of its own key over the
		// exporter, which the login checks; see Options.Roots.
		InsecureSkipVerify: o.Roots == nil,
	})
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

// failed says who is at fault when a connection did not open.
func failed(err error) error {
	var known *fault.Error
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case errors.As(err, &known):
		return known
	case errors.As(err, &certificate):
		return fault.Wrap(fault.Identity, CodeCertificate, step, "the certificate is not one of the given authorities", err)
	case errors.As(err, &record):
		return fault.Wrap(fault.Protocol, fault.CodeLayout, step, "the server does not speak TLS here", err)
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
