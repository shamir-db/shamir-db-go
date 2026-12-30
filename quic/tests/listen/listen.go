// Package listen has the server's side of QUIC for the server within a test, which package peer
// of the main module has. It keeps to the crate shamir-transport-quic of the server: one stream
// of the client, no other streams, no tickets, and a Retry for every address.
package listen

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	quicgo "github.com/quic-go/quic-go"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// CodeCut is what Cut closes with. It is no code of the protocol, so for the client the
// connection broke.
const CodeCut quicgo.ApplicationErrorCode = 7

// Options change the listener.
type Options struct {
	// TLS may change the configuration of TLS.
	TLS func(config *tls.Config)
	// Write, if it is set, is asked before the write number n of a connection, from 0. When it
	// says no, it has ended the connection.
	Write func(c *Conn, n int) bool
}

// QUIC opens a listener on the IPv4 loopback address that is closed with the test.
func QUIC(t testing.TB, o Options) *peer.Listener {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	transport := &quicgo.Transport{Conn: socket, VerifySourceAddress: func(net.Addr) bool { return true }}
	config := &tls.Config{
		Certificates: []tls.Certificate{peer.Certificate(t)}, MinVersion: tls.VersionTLS13,
		NextProtos: []string{"shamir/1"}, SessionTicketsDisabled: true,
	}
	if o.TLS != nil {
		o.TLS(config)
	}
	inner, err := transport.Listen(config, &quicgo.Config{
		Versions: []quicgo.Version{quicgo.Version1}, MaxIdleTimeout: 30 * time.Second, KeepAlivePeriod: 10 * time.Second,
		InitialStreamReceiveWindow: 2 << 20, MaxStreamReceiveWindow: 2 << 20,
		InitialConnectionReceiveWindow: 64 << 10, MaxConnectionReceiveWindow: 2 << 20,
		MaxIncomingStreams: 1, MaxIncomingUniStreams: -1,
	})
	if err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	l := &listener{inner: inner, options: o}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	// After everything else of the test: this ends the connections that are left.
	t.Cleanup(func() {
		_ = l.Close()
		_ = transport.Close()
		_ = socket.Close()
		l.leaving.Wait()
	})
	endpoint, err := address.New(address.QUIC, "127.0.0.1", socket.LocalAddr().(*net.UDPAddr).AddrPort().Port())
	if err != nil {
		t.Fatal(err)
	}
	return peer.On(t, endpoint, l)
}

type listener struct {
	inner   *quicgo.Listener
	options Options
	ctx     context.Context
	cancel  context.CancelFunc
	// leaving are the connections that wait for their client to go.
	leaving sync.WaitGroup
}

func (l *listener) Accept() (net.Conn, error) {
	conn, err := l.inner.Accept(l.ctx)
	if err != nil {
		return nil, err
	}
	return &Conn{QUIC: conn, listener: l}, nil
}

func (l *listener) Close() error {
	l.cancel()
	return l.inner.Close()
}

func (l *listener) Addr() net.Addr { return l.inner.Addr() }

// Conn is the server's end of a connection.
type Conn struct {
	QUIC     *quicgo.Conn
	listener *listener
	writes   atomic.Int32

	mu     sync.Mutex
	stream *quicgo.Stream
}

// Stream is the stream of the client. It is there with the first bytes that the client has
// sent, and the server can say nothing before.
func (c *Conn) Stream() (*quicgo.Stream, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stream != nil {
		return c.stream, nil
	}
	var err error
	c.stream, err = c.QUIC.AcceptStream(c.QUIC.Context())
	return c.stream, err
}

func (c *Conn) Read(p []byte) (int, error) {
	stream, err := c.Stream()
	if err != nil {
		return 0, err
	}
	return stream.Read(p)
}

func (c *Conn) Write(p []byte) (int, error) {
	stream, err := c.Stream()
	if err != nil {
		return 0, err
	}
	number := int(c.writes.Add(1)) - 1
	if ask := c.listener.options.Write; ask != nil && !ask(c, number) {
		return 0, errors.New("the test has ended the connection")
	}
	return stream.Write(p)
}

// ConnectionState is the TLS state of the connection.
func (c *Conn) ConnectionState() tls.ConnectionState { return c.QUIC.ConnectionState().TLS }

// Close ends the stream, as the real server does it, and leaves the rest to the client. The
// real server closes the connection when the client has acknowledged everything, which this
// library does not tell.
func (c *Conn) Close() error {
	var stream *quicgo.Stream
	// Somebody may be waiting for the stream.
	if c.mu.TryLock() {
		stream = c.stream
		c.mu.Unlock()
	}
	if stream == nil {
		return c.QUIC.CloseWithError(0, "")
	}
	err := stream.Close()
	c.listener.leaving.Go(func() {
		<-c.QUIC.Context().Done()
	})
	return err
}

// Cut ends the connection without a word that the client takes for an end.
func (c *Conn) Cut() { _ = c.QUIC.CloseWithError(CodeCut, "") }

// LocalAddr implements net.Conn.
func (c *Conn) LocalAddr() net.Addr { return c.QUIC.LocalAddr() }

// RemoteAddr implements net.Conn.
func (c *Conn) RemoteAddr() net.Addr { return c.QUIC.RemoteAddr() }

// SetDeadline implements net.Conn. Nobody asks for one.
func (c *Conn) SetDeadline(time.Time) error { return errors.ErrUnsupported }

// SetReadDeadline implements net.Conn.
func (c *Conn) SetReadDeadline(time.Time) error { return errors.ErrUnsupported }

// SetWriteDeadline implements net.Conn.
func (c *Conn) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }
