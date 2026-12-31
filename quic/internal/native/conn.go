package native

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	quicgo "github.com/quic-go/quic-go"
)

// conn is a connection with its one stream and a socket of its own, see shamir.QUICConn.
type conn struct {
	quic      *quicgo.Conn
	stream    *quicgo.Stream
	transport *quicgo.Transport
	socket    *net.UDPConn
	tail      *tail
	shutdown  time.Duration
	closeWait time.Duration

	// writing is held while something is written: the library wants the end of the stream
	// behind that.
	writing sync.Mutex
	ending  sync.Once
}

func newConn(socket *net.UDPConn, l Limits) *conn {
	return &conn{
		socket: socket, transport: &quicgo.Transport{Conn: socket}, tail: newTail(l),
		shutdown: cmp.Or(l.Shutdown, shutdownWait), closeWait: cmp.Or(l.CloseWait, closeWait),
	}
}

func (c *conn) Read(p []byte) (int, error) {
	n, err := c.stream.Read(p)
	c.tail.took(n, err)
	if n > 0 || err == nil {
		// The library gives the error again.
		return n, nil
	}
	return 0, c.meaning(err)
}

// meaning says what an end of the reading was: io.EOF for one that the server has meant for
// this client, and another error for everything else. Such an end has two parts. The first is
// the end of the stream, which the library gives only behind all bytes before it. The second is
// the close of the connection, which follows when the first was acknowledged: its code is 0,
// and another one when the server stops. One part alone says nothing, as after a cut.
func (c *conn) meaning(err error) error {
	isEnd := errors.Is(err, io.EOF)
	if isEnd {
		err = c.closed()
	}
	var closed *quicgo.ApplicationError
	isClosed := errors.As(err, &closed) && closed.Remote
	switch {
	case isClosed && closed.ErrorCode == codeShutdown:
		return fmt.Errorf("the server is stopping: %w", err)
	case isEnd && isClosed && closed.ErrorCode == codeNormal:
		return io.EOF
	case isEnd:
		return fmt.Errorf("the server has ended the stream, and nobody knows why: %w", err)
	case isClosed && closed.ErrorCode == codeNormal:
		return fmt.Errorf("the connection was closed before the end of the stream: %w", err)
	}
	return err
}

// closed waits behind the end of the stream for that of the connection, and says how it came.
func (c *conn) closed() error {
	limit := time.NewTimer(c.closeWait)
	defer limit.Stop()
	select {
	case <-c.quic.Context().Done():
		return context.Cause(c.quic.Context())
	case <-c.tail.over:
		return errors.New("the connection was closed on this side")
	case <-limit.C:
		return errors.New("the code of its close did not come")
	}
}

// Write leaves it to Read to say what an end was. A server that ends a connection reads no
// further and says so at once, while its last replies are still on their way.
func (c *conn) Write(p []byte) (int, error) {
	c.writing.Lock()
	defer c.writing.Unlock()
	n, err := c.stream.Write(p)
	if err != nil {
		select {
		case <-c.tail.over:
		default:
			err = io.EOF
		}
	}
	return n, err
}

func (c *conn) ConnectionState() tls.ConnectionState { return c.quic.ConnectionState().TLS }

// Close waits until the server has ended its side of the stream or the connection: it does so
// when it has read the end of this one. The library does not tell when the server has
// acknowledged it.
func (c *conn) Close() error {
	limit := time.AfterFunc(c.shutdown, c.Abort)
	defer limit.Stop()
	c.writing.Lock()
	err := c.stream.Close()
	c.writing.Unlock()
	select {
	case <-c.tail.ended:
	case <-c.quic.Context().Done():
	case <-c.tail.over:
	}
	c.Abort()
	return err
}

func (c *conn) Abort() {
	c.ending.Do(func() {
		close(c.tail.over)
		if c.quic != nil {
			isFirst := c.quic.Context().Err() == nil
			_ = c.quic.CloseWithError(codeNormal, "")
			if isFirst {
				c.linger()
			}
		}
		_ = c.transport.Close()
		_ = c.socket.Close()
	})
}

// linger keeps the socket for as long as packets take that are on their way here. The library
// answers them with the close again, in case the first one was lost. That is all it does: when
// the server sends nothing at this moment and the close gets lost, the server holds the
// connection for its idle time.
func (c *conn) linger() {
	time.Sleep(min(2*c.quic.ConnectionStats().SmoothedRTT+5*time.Millisecond, maxLinger))
}
