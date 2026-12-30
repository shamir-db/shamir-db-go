package transport_test

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// against runs server for the next connection of a new listener and opens a
// channel to it. The connection stays open until the test is over.
func against(t *testing.T, kind address.Kind, ctx context.Context, o channel.Options, server func(raw net.Conn)) error {
	t.Helper()
	l := peer.Listen(t, kind)
	done := make(chan struct{})
	over := make(chan struct{})
	go func() {
		defer close(done)
		raw, err := l.AcceptRaw()
		if err != nil {
			return
		}
		defer raw.Close()
		if server != nil {
			server(raw)
		}
		peer.Held(over)
	}()
	c, err := channel.Open(ctx, l.Endpoint, o)
	if err == nil {
		c.Close(0)
	}
	close(over)
	l.Close()
	peer.Soon(t, "the end of the listener", done)
	return err
}

func TestOpenIsGivenUp(t *testing.T) {
	for name, kind := range map[string]address.Kind{"tls": address.TLS, "websocket": address.WebSocket} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			time.AfterFunc(5*time.Millisecond, cancel)
			err := against(t, kind, ctx, channel.Options{}, nil)
			if wantFault(t, "TLS that is not answered", err, fault.ErrLocal); !errors.Is(err, context.Canceled) {
				t.Errorf("the cause is lost: %v", err)
			}
			err = against(t, kind, patient(t), channel.Options{Timeout: 5 * time.Millisecond}, nil)
			if wantFault(t, "a server that is too slow", err, fault.ErrTransport); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the cause is lost: %v", err)
			}
		})
	}
	noGoroutinesLeft(t, "upgrade", func(t *testing.T) {
		l := peer.Listen(t, address.WebSocket)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			c, err := l.AcceptTLS()
			if err == nil {
				// The request is there, the answer never comes.
				_, err = c.ReadUpgrade()
				cancel()
				defer c.Cut()
			}
			done <- err
		}()
		_, err := channel.Open(ctx, l.Endpoint, channel.Options{})
		wantFault(t, "an upgrade that is not answered", err, fault.ErrLocal)
		if err := peer.Soon(t, "the end of the listener", done); err != nil {
			t.Error(err)
		}
	})
}

func TestOpenFails(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		l := peer.Listen(t, kind)
		l.Close()
		// Windows tries a closed port for seconds: the timeout is the same fault.
		_, err := channel.Open(patient(t), l.Endpoint, channel.Options{Timeout: 100 * time.Millisecond})
		wantFault(t, "nobody listens", err, fault.ErrTransport)
	})
	_, err := channel.Open(patient(t), address.Endpoint{}, channel.Options{})
	wantFault(t, "no address", err, fault.ErrLocal)
}

func TestCertificate(t *testing.T) {
	for name, kind := range map[string]address.Kind{"tls": address.TLS, "websocket": address.WebSocket} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			client, _ := connect(t, kind, channel.Options{Roots: peer.Roots(t)})
			client.Close(0)
			client, _ = connect(t, kind, channel.Options{Roots: peer.Roots(t), ServerName: "localhost"})
			client.Close(0)
			for what, o := range map[string]channel.Options{
				"another authority": {Roots: x509.NewCertPool()},
				"another name":      {Roots: peer.Roots(t), ServerName: "db.example"},
			} {
				l := peer.Listen(t, kind)
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = l.Accept()
				}()
				_, err := channel.Open(patient(t), l.Endpoint, o)
				peer.Soon(t, "the end of the listener", done)
				if f := wantFault(t, what, err, fault.ErrIdentity); f.Code != channel.CodeCertificate {
					t.Errorf("%s: %v", what, err)
				}
			}
		})
	}
	err := against(t, address.TLS, patient(t), channel.Options{}, func(raw net.Conn) {
		_, _ = raw.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
	})
	wantFault(t, "a server without TLS", err, fault.ErrProtocol)
}

func TestUpgradeIsRefused(t *testing.T) {
	const agreed = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Protocol: shamir-v1\r\n"
	for name, answer := range map[string]string{
		"no endpoint":     "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n",
		"another server":  "HTTP/1.1 302 Found\r\nLocation: https://127.0.0.1:1/shamir/v1\r\nContent-Length: 0\r\n\r\n",
		"a wrong accept":  agreed + "Sec-WebSocket-Accept: AAAAAAAAAAAAAAAAAAAAAAAAAAA=\r\n\r\n",
		"no HTTP at all":  "\x00\x00\x00\x01a\r\n\r\n",
		"an endless line": "HTTP/1.1 200 " + string(make([]byte, 80<<10)),
	} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			l := peer.Listen(t, address.WebSocket)
			done := make(chan struct{})
			over := make(chan struct{})
			go func() {
				defer close(done)
				c, err := l.AcceptTLS()
				if err != nil {
					return
				}
				defer c.Cut()
				if _, err := c.ReadUpgrade(); err == nil {
					_ = c.WriteRaw([]byte(answer))
				}
				peer.Held(over)
			}()
			c, err := channel.Open(patient(t), l.Endpoint, channel.Options{})
			if c != nil || err == nil || errors.Is(err, fault.ErrLocal) {
				t.Errorf("%s: %v", name, err)
			}
			close(over)
			l.Close()
			peer.Soon(t, "the end of the listener", done)
		})
	}
	// The one word that is missing is the subprotocol.
	noGoroutinesLeft(t, "no subprotocol", func(t *testing.T) {
		l := peer.Listen(t, address.WebSocket)
		done := make(chan struct{})
		go func() {
			defer close(done)
			c, err := l.AcceptTLS()
			if err != nil {
				return
			}
			defer c.Close()
			if request, err := c.ReadUpgrade(); err == nil {
				_ = c.WriteRaw([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
					peer.Accept(request) + "\r\n\r\n"))
				_, _ = c.Read()
			}
		}()
		_, err := channel.Open(patient(t), l.Endpoint, channel.Options{})
		wantFault(t, "no subprotocol", err, fault.ErrProtocol)
		peer.Soon(t, "the end of the listener", done)
	})
}
