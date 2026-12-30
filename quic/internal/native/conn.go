package native

import (
	"cmp"
	"crypto/tls"
	"errors"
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

	// writing is held while something is written: the library wants the end of the stream
	// behind that.
	writing sync.Mutex
	ending  sync.Once
}

func newConn(socket *net.UDPConn, l Limits) *conn {
	return &conn{
		socket: socket, transport: &quicgo.Transport{Conn: socket}, tail: newTail(), shutdown: cmp.Or(l.Shutdown, shutdownWait),
	}
}

func (c *conn) Read(p []byte) (int, error) {
	n, err := c.stream.Read(p)
	c.tail.took(n, err)
	if err != nil && isOrderly(err) {
		err = io.EOF
	}
	return n, err
}

// isOrderly reports that the server has closed the connection as it should. A packet that says
// so is encrypted: nobody else can send it.
func isOrderly(err error) bool {
	var closed *quicgo.ApplicationError
	return errors.As(err, &closed) && closed.Remote && (closed.ErrorCode == codeNormal || closed.ErrorCode == codeShutdown)
}

func (c *conn) Write(p []byte) (int, error) {
	c.writing.Lock()
	defer c.writing.Unlock()
	return c.stream.Write(p)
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
			_ = c.quic.CloseWithError(codeNormal, "")
		}
		_ = c.transport.Close()
		_ = c.socket.Close()
	})
}
