package peer

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// Conn is the server's end of a connection.
type Conn struct {
	Binding identity.Binding
	stream  net.Conn
	raw     net.Conn
	in      *bufio.Reader
	web     bool
	// message is what came of a WebSocket message that is not whole yet.
	message []byte
}

func newConn(stream, raw net.Conn, binding identity.Binding) *Conn {
	return &Conn{Binding: binding, stream: stream, raw: raw, in: bufio.NewReader(stream)}
}

// ReadUpgrade reads the request of the client for a WebSocket.
func (c *Conn) ReadUpgrade() (*http.Request, error) { return http.ReadRequest(c.in) }

// Accept is the word that shows the client that its request was understood.
func Accept(request *http.Request) string {
	sum := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Agree answers the WebSocket upgrade as RFC 6455 says.
func (c *Conn) Agree(request *http.Request) error {
	if request.URL.Path != "/shamir/v1" || request.Header.Get("Sec-WebSocket-Protocol") != "shamir-v1" ||
		request.Header.Get("Upgrade") != "websocket" || request.Header.Get("Origin") != "" {
		return fmt.Errorf("the upgrade of the client: %s %v", request.URL, request.Header)
	}
	c.web = true
	return c.WriteRaw([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + Accept(request) + "\r\nSec-WebSocket-Protocol: shamir-v1\r\n\r\n"))
}

// Operations of WebSocket frames.
const (
	opContinuation = 0x0

	OpText   = 0x1
	OpBinary = 0x2
	OpClose  = 0x8
	OpPing   = 0x9
	OpPong   = 0xa
)

// Message returns a whole WebSocket message in one unmasked frame.
func Message(op byte, body []byte) []byte {
	out := []byte{0x80 | op}
	switch n := len(body); {
	case n < 126:
		out = append(out, byte(n))
	case n <= 0xffff:
		out = binary.BigEndian.AppendUint16(append(out, 126), uint16(n))
	default:
		out = binary.BigEndian.AppendUint64(append(out, 127), uint64(n))
	}
	return append(out, body...)
}

// Frame returns the bytes of payload on this transport.
func (c *Conn) Frame(payload []byte) []byte {
	framed := append(binary.BigEndian.AppendUint32(nil, uint32(len(payload))), payload...)
	if c.web {
		return Message(OpBinary, framed)
	}
	return framed
}

// Goodbye returns the bytes with which the server announces the end.
func (c *Conn) Goodbye() []byte {
	if c.web {
		return Message(OpClose, []byte{0x03, 0xe8})
	}
	return []byte{0, 0, 0, 0}
}

// WriteRaw sends bytes as they are.
func (c *Conn) WriteRaw(b []byte) error {
	_, err := c.stream.Write(b)
	return err
}

// Write sends payload as one frame.
func (c *Conn) Write(payload []byte) error { return c.WriteRaw(c.Frame(payload)) }

// ErrGoodbye says that the client has announced the end.
var ErrGoodbye = errors.New("the client said goodbye")

// ReadPart reads so many bytes of what the client is writing, and leaves the rest.
func (c *Conn) ReadPart(bytes int) error {
	_, err := io.CopyN(io.Discard, c.in, int64(bytes))
	return err
}

// Read returns the payload of the next frame of the client.
func (c *Conn) Read() ([]byte, error) {
	if !c.web {
		var prefix [4]byte
		if _, err := io.ReadFull(c.in, prefix[:]); err != nil {
			return nil, err
		}
		size := binary.BigEndian.Uint32(prefix[:])
		if size == 0 {
			return nil, ErrGoodbye
		}
		payload := make([]byte, size)
		_, err := io.ReadFull(c.in, payload)
		return payload, err
	}
	for {
		op, body, err := c.ReadMessage()
		switch {
		case err != nil:
			return nil, err
		case op == OpClose:
			return nil, errors.Join(ErrGoodbye, c.WriteRaw(Message(OpClose, body)))
		case op != OpBinary:
			continue
		case len(body) < 4 || int(binary.BigEndian.Uint32(body)) != len(body)-4:
			return nil, errors.New("the message of the client is not one frame")
		}
		return body[4:], nil
	}
}

// ReadMessage returns the next WebSocket message of the client. A control message
// between the fragments of another one comes before that.
func (c *Conn) ReadMessage() (op byte, body []byte, err error) {
	for {
		op, last, body, err := c.ReadFragment()
		if err != nil || op >= OpClose {
			return op, body, err
		}
		if (op == opContinuation) != (c.message != nil) {
			return 0, nil, errors.New("a fragment of no message, or a message within another")
		}
		c.message = append(c.message, body...)
		if c.message == nil {
			c.message = []byte{}
		}
		if last {
			body, c.message = c.message, nil
			return OpBinary, body, nil
		}
	}
}

// ReadFragment returns the next WebSocket frame of the client, which must be masked.
func (c *Conn) ReadFragment() (op byte, last bool, body []byte, err error) {
	var head [2]byte
	if _, err := io.ReadFull(c.in, head[:]); err != nil {
		return 0, false, nil, err
	}
	op, last = head[0]&0x0f, head[0]&0x80 != 0
	if head[0]&0x70 != 0 || head[1]&0x80 == 0 || op == OpText || op >= OpClose && !last {
		return 0, false, nil, fmt.Errorf("a WebSocket frame begins with % x", head)
	}
	size := uint64(head[1] & 0x7f)
	if width := map[uint64]int{126: 2, 127: 8}[size]; width > 0 {
		var long [8]byte
		if _, err := io.ReadFull(c.in, long[8-width:]); err != nil {
			return 0, false, nil, err
		}
		size = binary.BigEndian.Uint64(long[:])
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.in, mask[:]); err != nil {
		return 0, false, nil, err
	}
	body = make([]byte, size)
	if _, err := io.ReadFull(c.in, body); err != nil {
		return 0, false, nil, err
	}
	for i := range body {
		body[i] ^= mask[i%4]
	}
	return op, last, body, nil
}

// Close ends the connection in an orderly way: under TLS with close_notify.
func (c *Conn) Close() { _ = c.stream.Close() }

// Cut ends the connection as somebody on the path would: TLS says nothing.
func (c *Conn) Cut() { _ = c.raw.Close() }
