package channel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

const (
	nativePath  = "/shamir/v1"
	subprotocol = "shamir-v1"
	// maxUpgradeBytes bounds the header of the answer to the upgrade.
	maxUpgradeBytes = 64 << 10
	prefixBytes     = 4
	// fragmentBytes is what is written in one go. The answer to a ping has to get
	// in between: the library waits 5 seconds for that, the server 10.
	fragmentBytes = 64 << 10
)

// socket is a channel over WebSocket: every frame is one binary message, with
// its length prefix. The library answers the pings of the server while a Read is
// at work, so somebody has to read at all times.
type socket struct {
	ws      *websocket.Conn
	conn    *underWebSocket
	watch   *identity.EndWatch
	binding identity.Binding
	ending  ending
	closing sync.Once
	// broken says that a write has failed and may have left a message open.
	broken atomic.Bool
}

// underWebSocket is the TLS connection the library gets. It closes without a word:
// the farewell of a WebSocket is its close frame, and the one of TLS may wait for
// the peer. And it remembers its end, which the library may take for the end of a
// message.
type underWebSocket struct {
	net.Conn
	raw   net.Conn
	ended atomic.Bool
}

func (u *underWebSocket) Close() error { return u.raw.Close() }

func (u *underWebSocket) Read(p []byte) (int, error) {
	n, err := u.Conn.Read(p)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		u.ended.Store(true)
	}
	return n, err
}

// upgrade asks for the WebSocket on a connection with TLS.
func upgrade(ctx context.Context, conn, raw net.Conn, watch *identity.EndWatch, authority string, binding identity.Binding) (Channel, error) {
	under := &underWebSocket{Conn: conn, raw: raw}
	var once sync.Once
	client := &http.Client{
		Transport: &http.Transport{
			// The one connection there is; a second request gets none.
			DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
				err := errors.New("the connection was used already")
				once.Do(func() { err = nil })
				if err != nil {
					return nil, err
				}
				return under, nil
			},
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: maxUpgradeBytes,
		},
		// The login is bound to this server; another one is not asked.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ws, answer, err := websocket.Dial(ctx, "wss://"+authority+nativePath, &websocket.DialOptions{
		HTTPClient: client, Subprotocols: []string{subprotocol}, CompressionMode: websocket.CompressionDisabled,
	})
	switch {
	case err == nil && ws.Subprotocol() != subprotocol:
		_ = ws.CloseNow()
		return nil, fault.New(fault.Protocol, fault.CodeLayout, step, "the server did not agree to the subprotocol shamir-v1")
	case err == nil:
		return &socket{ws: ws, conn: under, watch: watch, binding: binding}, nil
	case errors.Is(err, websocket.ErrBadStatus):
		return nil, fault.New(fault.Protocol, fault.CodeLayout, step,
			fmt.Sprintf("the answer to the WebSocket upgrade has status %d: there is no native endpoint here", answer.StatusCode))
	case answer != nil:
		return nil, fault.Wrap(fault.Protocol, fault.CodeLayout, step, "the WebSocket upgrade went wrong", err)
	}
	return nil, failed(err)
}

func (s *socket) Binding() identity.Binding { return s.binding }

func (s *socket) abort(cause *fault.Error) {
	s.ending.set(cause)
	_ = s.conn.Close()
}

func (s *socket) Read(ctx context.Context, limit int) (payload []byte, err error) {
	err = during(ctx, readGivenUp, s.abort, func() error {
		s.ws.SetReadLimit(int64(limit) + prefixBytes)
		// Not ctx itself: the library would end the connection its own way.
		kind, message, err := s.ws.Read(context.Background())
		if err != nil {
			return s.ending.of(s.ended(err, limit))
		}
		if kind != websocket.MessageBinary {
			return fault.New(fault.Protocol, fault.CodeLayout, "", "the server sent a text message")
		}
		if payload, err = frame.Message(message, limit); err != nil && errors.Is(err, errTruncated) && s.conn.ended.Load() {
			return s.ending.of(lost(io.ErrUnexpectedEOF))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return payload, nil
}

var errTruncated error = &fault.Error{Kind: fault.Protocol, Code: fault.CodeTruncated}

// ended explains why no message came. Only a close frame is a word of the
// server: without one the connection was lost, whoever ended it.
func (s *socket) ended(err error, limit int) error {
	if code := websocket.CloseStatus(err); code != -1 {
		return fault.New(fault.Transport, fault.CodeClosed, "", fmt.Sprintf("the server closed the WebSocket with code %d", int(code)))
	}
	if errors.Is(err, websocket.ErrMessageTooBig) {
		return fault.New(fault.Protocol, fault.CodeTooLarge, "", fmt.Sprintf("a message larger than the limit of %d bytes", limit))
	}
	return lost(err)
}

func lost(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fault.Wrap(fault.Transport, fault.CodeTruncated, "", "the connection ended without a close frame", io.ErrUnexpectedEOF)
	}
	return fault.Wrap(fault.Transport, fault.CodeIO, "", "reading a frame failed", err)
}

func (s *socket) Write(ctx context.Context, payload []byte) error {
	message, err := framed(payload)
	if err != nil {
		return err
	}
	defer clear(message)
	return during(ctx, writeGivenUp, s.abort, func() error {
		// The library would wait for the open message for ever, whatever ctx says.
		if s.broken.Load() {
			return s.ending.of(fault.New(fault.Transport, fault.CodeIO, "", "an earlier frame was written only in part"))
		}
		if err := s.send(message); err != nil {
			s.broken.Store(true)
			return s.ending.of(fault.Wrap(fault.Transport, fault.CodeIO, "", "writing a frame failed", err))
		}
		return nil
	})
}

// send writes a message, a large one in fragments. After an error the message is
// open and the connection of no use. An error that is net.ErrClosed says that the
// library has closed the connection for the reader, which knows why.
func (s *socket) send(message []byte) error {
	if len(message) <= fragmentBytes {
		return s.ws.Write(context.Background(), websocket.MessageBinary, message)
	}
	w, err := s.ws.Writer(context.Background(), websocket.MessageBinary)
	if err != nil {
		return err
	}
	for fragment := range slices.Chunk(message, fragmentBytes) {
		if _, err := w.Write(fragment); err != nil {
			return err
		}
	}
	return w.Close()
}

func (s *socket) Cut() bool { return s.watch.Cut() }

func (s *socket) Close(farewell time.Duration) {
	s.closing.Do(func() {
		s.ending.set(closedHere)
		if farewell > 0 {
			within(farewell, s.conn, func() { _ = s.ws.Close(websocket.StatusNormalClosure, "") })
		}
		_ = s.conn.Close()
		_ = s.ws.CloseNow()
	})
}
