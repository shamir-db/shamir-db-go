// Package listen has the server's side of QUIC for the server within a test, which package peer
// of the main module has. It keeps to the crate shamir-transport-quic of the server: one stream
// of the client, no other streams, no tickets, a Retry for every address, and the order in
// which a connection ends.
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
	"github.com/quic-go/quic-go/qlogwriter"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Codes of a close. CodeCut is no code of the protocol, so for the client the connection broke.
const (
	CodeNormal   quicgo.ApplicationErrorCode = 0
	CodeShutdown quicgo.ApplicationErrorCode = 1
	CodeCut      quicgo.ApplicationErrorCode = 7
)

// Options change the listener.
type Options struct {
	// TLS may change the configuration of TLS.
	TLS func(config *tls.Config)
	// IsFull refuses every connection, as a server that has no place for more.
	IsFull bool
	// Write, if it is set, is asked before the write number n of a connection, from 0. When it
	// says no, it has ended the connection.
	Write func(c *Conn, n int) bool
	// Wrote, if it is set, is told after it.
	Wrote func(c *Conn, n int)
}

// QUIC opens a listener on the IPv4 loopback address that is closed with the test.
func QUIC(t testing.TB, o Options) *peer.Listener {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	l := &listener{options: o, transport: &quicgo.Transport{
		Conn: socket, VerifySourceAddress: func(net.Addr) bool { return true },
		ConnContext: func(ctx context.Context, _ *quicgo.ClientInfo) (context.Context, error) {
			return context.WithValue(ctx, acksKey{}, newAcks()), nil
		},
	}}
	config := &tls.Config{
		Certificates: []tls.Certificate{peer.Certificate(t)}, MinVersion: tls.VersionTLS13,
		NextProtos: []string{"shamir/1"}, SessionTicketsDisabled: true,
	}
	if o.TLS != nil {
		o.TLS(config)
	}
	settings := &quicgo.Config{
		Versions: []quicgo.Version{quicgo.Version1}, MaxIdleTimeout: 30 * time.Second, KeepAlivePeriod: 10 * time.Second,
		InitialStreamReceiveWindow: 2 << 20, MaxStreamReceiveWindow: 2 << 20,
		InitialConnectionReceiveWindow: 64 << 10, MaxConnectionReceiveWindow: 2 << 20,
		MaxIncomingStreams: 1, MaxIncomingUniStreams: -1,
		Tracer: func(ctx context.Context, _ bool, _ quicgo.ConnectionID) qlogwriter.Trace {
			acks, _ := ctx.Value(acksKey{}).(*acks)
			return acks
		},
	}
	if o.IsFull {
		settings.GetConfigForClient = func(*quicgo.ClientInfo) (*quicgo.Config, error) { return nil, errors.New("there is no place") }
	}
	if l.inner, err = l.transport.Listen(config, settings); err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	// After everything else of the test: this ends the connections that are left.
	t.Cleanup(func() {
		_ = l.Close()
		_ = l.transport.Close()
		_ = socket.Close()
		l.leaving.Wait()
	})
	endpoint, err := address.New(address.QUIC, "127.0.0.1", socket.LocalAddr().(*net.UDPAddr).AddrPort().Port())
	if err != nil {
		t.Fatal(err)
	}
	return peer.On(t, endpoint, l)
}

// acksKey is where the context of a connection has its acks.
type acksKey struct{}

type listener struct {
	inner     *quicgo.Listener
	transport *quicgo.Transport
	options   Options
	ctx       context.Context
	cancel    context.CancelFunc
	// leaving are the connections that wait for their client to have everything.
	leaving sync.WaitGroup
}

func (l *listener) Accept() (net.Conn, error) {
	conn, err := l.inner.Accept(l.ctx)
	if err != nil {
		return nil, err
	}
	acks, _ := conn.Context().Value(acksKey{}).(*acks)
	return &Conn{QUIC: conn, listener: l, acks: acks}, nil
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
	acks     *acks
	writes   atomic.Int32
	written  atomic.Int64
	leaving  sync.Once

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
	number := int(c.writes.Add(1)) - 1
	if ask := c.listener.options.Write; ask != nil && !ask(c, number) {
		return 0, errors.New("the test has ended the connection")
	}
	size, err := c.Send(p)
	if told := c.listener.options.Wrote; told != nil && err == nil {
		told(c, number)
	}
	return size, err
}

// Send writes without asking the options.
func (c *Conn) Send(p []byte) (int, error) {
	stream, err := c.Stream()
	if err != nil {
		return 0, err
	}
	size, err := stream.Write(p)
	c.written.Add(int64(size))
	return size, err
}

// Settle waits until the client has all that was written. A connection that is closed before
// takes with it what has not left yet.
func (c *Conn) Settle() { c.acks.wait(c.written.Load(), c.QUIC.Context().Done()) }

// ConnectionState is the TLS state of the connection.
func (c *Conn) ConnectionState() tls.ConnectionState { return c.QUIC.ConnectionState().TLS }

// Close ends the connection as the real server does it after a session or a refused login.
func (c *Conn) Close() error {
	c.Leave(CodeNormal)
	return nil
}

// Stop ends it as a server that is told to stop.
func (c *Conn) Stop() { c.Leave(CodeShutdown) }

// Leave ends the stream, and closes the connection with this code when the client has
// everything. Only the first Leave counts, and so of Close and Stop.
func (c *Conn) Leave(code quicgo.ApplicationErrorCode) { c.leaving.Do(func() { c.leave(code) }) }

// End ends the stream alone, so that nobody knows why. It counts as the first Leave.
func (c *Conn) End() {
	c.leaving.Do(func() {
		if stream, err := c.Stream(); err == nil {
			_ = stream.Close()
		}
	})
}

// leave also reads no further, and everything is with the end of the stream.
func (c *Conn) leave(code quicgo.ApplicationErrorCode) {
	var stream *quicgo.Stream
	// Somebody may be waiting for the stream.
	if c.mu.TryLock() {
		stream = c.stream
		c.mu.Unlock()
	}
	if stream == nil {
		_ = c.QUIC.CloseWithError(code, "")
		return
	}
	_ = stream.Close()
	stream.CancelRead(0)
	c.listener.leaving.Go(func() {
		c.acks.wait(c.written.Load()+1, c.QUIC.Context().Done())
		_ = c.QUIC.CloseWithError(code, "")
	})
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
