package transport_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	quicgo "github.com/quic-go/quic-go"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// unchecked is what the client asks of TLS when the pin is all.
func unchecked() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "127.0.0.1", InsecureSkipVerify: true, NextProtos: []string{"shamir/1"}}
}

// ending opens a connection whose server sends data and ends it. It returns when the close of
// the server is there, and nobody has read anything before.
func ending(t *testing.T, l native.Limits, data []byte, end func(c *listen.Conn)) shamir.QUICConn {
	t.Helper()
	listener := listen.QUIC(t, listen.Options{Write: func(c *listen.Conn, _ int) bool {
		if _, err := c.Send(data); err != nil {
			t.Error(err)
		}
		end(c)
		return false
	}})
	served := make(chan struct{})
	go func() {
		defer close(served)
		if c, err := listener.Accept(); err == nil {
			if _, err := c.Read(); err == nil {
				_ = c.Write([]byte("the listener sends something else"))
			}
		}
	}()
	held := make(chan struct{}, 1)
	l.Held = func() { held <- struct{}{} }
	c, err := l.Dial(patient(t), listener.Endpoint.DialAddress(), unchecked())
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	t.Cleanup(c.Abort)
	if _, err := c.Write([]byte{0, 0, 0, 1, 'a'}); err != nil {
		t.Fatal(err)
	}
	if !l.Deaf {
		peer.Soon(t, "the close of the server", held)
	}
	peer.Soon(t, "the server", served)
	return c
}

// closing closes the connection when the client has the data, without an end of the stream.
func closing(code quicgo.ApplicationErrorCode) func(c *listen.Conn) {
	return func(c *listen.Conn) {
		c.Settle()
		_ = c.QUIC.CloseWithError(code, "")
	}
}

// The library forgets at a close what nobody has read. This is the test of the way around it.
func TestNothingIsLostAtAClose(t *testing.T) {
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(i * 7)
	}
	for name, test := range map[string]struct {
		end   func(c *listen.Conn)
		isEnd bool
	}{
		"the end of a session":       {func(c *listen.Conn) { _ = c.Close() }, true},
		"a server that stops":        {(*listen.Conn).Stop, false},
		"a close without an end":     {closing(0), false},
		"a stop without an end":      {closing(1), false},
		"a failure behind the bytes": {closing(7), false},
		"a failure behind the end":   {func(c *listen.Conn) { c.Leave(listen.CodeCut) }, false},
	} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			got, err := io.ReadAll(ending(t, native.Limits{}, data, test.end))
			if !bytes.Equal(got, data) {
				t.Errorf("read %d bytes of %d", len(got), len(data))
			}
			// ReadAll makes nil of io.EOF.
			if (err == nil) != test.isEnd {
				t.Errorf("the end is %v", err)
			}
		})
	}
}

// Another version of the library may close without a word to its log, or say it and not wait.
// What it has thrown away then is lost, and its close is not taken for the end that the server
// has meant, although the server has done all for that.
func TestACloseThatWasNotHeld(t *testing.T) {
	for name, other := range map[string]native.Limits{"deaf": {Deaf: true}, "hasty": {Hasty: true}} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			c := ending(t, other, []byte("a"), func(c *listen.Conn) { _ = c.Close() })
			// A read of nothing takes nothing, and fails once the library has given up what is not
			// read. A write fails a moment before that.
			for limit := time.Now().Add(peer.Patience); ; time.Sleep(time.Millisecond) {
				if _, err := c.Read(nil); err != nil {
					break
				}
				if time.Now().After(limit) {
					t.Fatal("the connection does not end")
				}
			}
			if got, err := io.ReadAll(c); err == nil || len(got) != 0 {
				t.Errorf("behind a close that has lost everything: %q, %v", got, err)
			}
		})
	}
}

// The server has ended the stream, and then the packet with the code gets lost or somebody
// stops all of them. That may have been a server that stops, so it is no word for this client.
func TestAnEndWithoutACode(t *testing.T) {
	noGoroutinesLeft(t, "end", func(t *testing.T) {
		client, server := connect(t, native.Limits{CloseWait: 50 * time.Millisecond}, listen.Options{
			Write: func(c *listen.Conn, _ int) bool {
				c.End()
				return false
			},
		})
		_ = server.Write([]byte("not sent"))
		_, err := client.Read(patient(t), limit)
		if wantFault(t, "an end of the stream", err, fault.ErrTransport); errors.Is(err, fault.ErrEnded) {
			t.Errorf("it is taken for the word of the server: %v", err)
		}
	})
}

// Whoever does not want the rest is not held.
func TestAbortBeforeTheRestIsRead(t *testing.T) {
	for name, end := range map[string]func(c shamir.QUICConn){
		"abort": shamir.QUICConn.Abort, "close": func(c shamir.QUICConn) { _ = c.Close() },
	} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			c := ending(t, native.Limits{}, make([]byte, 1000), func(c *listen.Conn) { _ = c.Close() })
			done := make(chan struct{})
			go func() {
				defer close(done)
				end(c)
			}()
			peer.Soon(t, "the end of the connection", done)
			if _, err := c.Read(make([]byte, 1)); err == nil {
				t.Error("a read after the end")
			}
		})
	}
}

// wantFree checks that nobody has this UDP port any more.
func wantFree(t *testing.T, what string, client net.Addr) {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{Port: client.(*net.UDPAddr).Port})
	if err != nil {
		t.Errorf("%s has left its socket: %v", what, err)
		return
	}
	_ = socket.Close()
}

// Goroutines are counted everywhere. This looks at the sockets.
func TestNoSocketIsLeft(t *testing.T) {
	noGoroutinesLeft(t, "sockets", func(t *testing.T) {
		clients := make(chan net.Addr, 1)
		o := listen.Options{Write: func(c *listen.Conn, _ int) bool {
			clients <- c.RemoteAddr()
			return true
		}}
		for name, end := range map[string]func(c shamir.QUICConn){
			"a close": func(c shamir.QUICConn) { _ = c.Close() }, "an abort": shamir.QUICConn.Abort,
		} {
			listener := listen.QUIC(t, o)
			go func() {
				if c, err := listener.Accept(); err == nil {
					if _, err := c.Read(); err == nil {
						_ = c.Write([]byte("b"))
					}
				}
			}()
			// The server says nothing more, so a close does not get its answer.
			c, err := native.Limits{Shutdown: 20 * time.Millisecond}.Dial(patient(t), listener.Endpoint.DialAddress(), unchecked())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write([]byte{0, 0, 0, 1, 'a'}); err != nil {
				t.Fatal(err)
			}
			client := peer.Soon(t, "the address of the client", clients)
			end(c)
			wantFree(t, name, client)
		}

		// A server that says nothing sees where the client is, too.
		silent, server := silence(t)
		ctx, cancel := context.WithCancel(patient(t))
		go func() {
			if _, client, err := silent.ReadFrom(make([]byte, 2000)); err == nil {
				clients <- client
			}
			cancel()
		}()
		if _, err := (native.Limits{}).Dial(ctx, server.String(), unchecked()); err == nil {
			t.Error("there is a connection to nobody")
		}
		wantFree(t, "a try that was given up", peer.Soon(t, "the address of the client", clients))
	})
}
