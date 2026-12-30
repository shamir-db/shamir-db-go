package transport_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/quic"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// pong answers a ping.
func pong(s *peer.Session, r peer.Request) error { return s.Reply(r.ID, []byte{0}) }

// service starts a server that answers a ping, and gives its address and its pin. change is
// for the server before it starts.
func service(t *testing.T, o listen.Options, change ...func(server *peer.Server, addr string)) (server *peer.Server, addr string, pin shamir.Option) {
	t.Helper()
	server = peer.NewServer(t)
	server.Handle = pong
	l := listen.QUIC(t, o)
	for _, do := range change {
		do(server, l.Endpoint.DialAddress())
	}
	server.Serve(t, l)
	return server, l.Endpoint.String(), shamir.WithPin(shamir.Pin(server.Pin()))
}

func wantError(t *testing.T, what string, err error, code shamir.Code) *shamir.Error {
	t.Helper()
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, code) || failure.Outcome != shamir.NotApplied {
		t.Errorf("%s: got %v, want %s", what, err, code)
		return &shamir.Error{}
	}
	return failure
}

// pinged opens a client, asks the server for a sign, and closes.
func pinged(t *testing.T, what, addr string, credentials shamir.Credentials, options ...shamir.Option) {
	t.Helper()
	client, err := shamir.Open(patient(t), addr, credentials, append(options, quic.Transport())...)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if err := client.Ping(patient(t)); err != nil {
		t.Errorf("%s: %v", what, err)
	}
	if err := client.Close(patient(t)); err != nil {
		t.Errorf("%s: closing: %v", what, err)
	}
}

func TestClient(t *testing.T) {
	noGoroutinesLeft(t, "client", func(t *testing.T) {
		server, addr, pin := service(t, listen.Options{})
		pinged(t, "with a password", addr, shamir.Password(peer.Account, peer.Password), pin)
		pinged(t, "with a key", addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()), pin)
		if got, want := server.Events(), []string{"password", "logout", "key", "logout"}; !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
	})
}

// A client whose connection was lost opens another one, and goes on with its session.
func TestClientAfterACut(t *testing.T) {
	noGoroutinesLeft(t, "client", func(t *testing.T) {
		var pings atomic.Int32
		server, addr, pin := service(t, listen.Options{}, func(server *peer.Server, _ string) {
			server.Handle = func(s *peer.Session, r peer.Request) error {
				if pings.Add(1) == 2 {
					s.Cut()
					return errors.New("cut")
				}
				return pong(s, r)
			}
		})
		client, err := shamir.Open(patient(t), addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()), pin, quic.Transport())
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Ping(patient(t)); err != nil {
			t.Error(err)
		}
		wantError(t, "a ping that is cut", client.Ping(patient(t)), shamir.ErrConnection)
		if err := client.Ping(patient(t)); err != nil {
			t.Errorf("the ping after it: %v", err)
		}
		if err := client.Close(patient(t)); err != nil {
			t.Error(err)
		}
		if got, want := server.Events(), []string{"key", "reconnect", "logout"}; !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
	})
}

// As the listener for browsers, which speaks HTTP/3.
func TestAnotherProtocol(t *testing.T) {
	noGoroutinesLeft(t, "h3", func(t *testing.T) {
		server, addr, pin := service(t, listen.Options{TLS: func(config *tls.Config) { config.NextProtos = []string{"h3"} }})
		_, err := shamir.Open(patient(t), addr, shamir.Password(peer.Account, peer.Password), pin, quic.Transport())
		if failure := wantError(t, "another protocol", err, shamir.ErrProtocol); failure.Retryable {
			t.Errorf("another try is of no use: %+v", failure)
		}
		if events := server.Events(); len(events) != 0 {
			t.Errorf("the server saw %q", events)
		}
	})
}

func TestCertificate(t *testing.T) {
	noGoroutinesLeft(t, "certificate", func(t *testing.T) {
		server, addr, pin := service(t, listen.Options{})
		key := shamir.Key(peer.Account, peer.KeyID, server.Signer())
		pinged(t, "the authority of the server", addr, key, pin, shamir.WithRoots(peer.Roots(t)))
		pinged(t, "another name of the server", addr, key, pin, shamir.WithRoots(peer.Roots(t)), shamir.WithServerName("localhost"))
		_, err := shamir.Open(patient(t), addr, key, pin, quic.Transport(), shamir.WithRoots(x509.NewCertPool()))
		wantError(t, "another authority", err, shamir.ErrCertificate)
		_, err = shamir.Open(patient(t), addr, key, pin, quic.Transport(), shamir.WithRoots(peer.Roots(t)), shamir.WithServerName("db.example"))
		wantError(t, "the name of another server", err, shamir.ErrCertificate)
	})
}

// Early data can be replayed. The client asks for none, also when the server offers to continue
// a TLS session.
func TestNoEarlyData(t *testing.T) {
	noGoroutinesLeft(t, "tickets", func(t *testing.T) {
		var handshakes atomic.Int32
		server, addr, pin := service(t, listen.Options{
			TLS: func(config *tls.Config) { config.SessionTicketsDisabled = false },
			Write: func(c *listen.Conn, n int) bool {
				if n == 0 {
					number := handshakes.Add(1)
					if state := c.QUIC.ConnectionState(); state.TLS.DidResume || state.Used0RTT {
						t.Errorf("the connection %d continues another one", number)
					}
				}
				return true
			},
		})
		for range 2 {
			pinged(t, "a login", addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()), pin)
		}
		if count := handshakes.Load(); count != 2 {
			t.Errorf("there were %d connections", count)
		}
	})
}

// A UDP port without a server says nothing, and neither does a firewall.
func TestNobodyAnswers(t *testing.T) {
	noGoroutinesLeft(t, "silence", func(t *testing.T) {
		silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer silent.Close()
		addr := "shamir+quic://" + silent.LocalAddr().String()
		pin, password := shamir.WithPin(shamir.Pin{1}), shamir.Password(peer.Account, peer.Password)
		_, err = shamir.Open(patient(t), addr, password, pin, quic.Transport(), shamir.WithLimits(shamir.Limits{Connect: 50 * time.Millisecond}))
		if failure := wantError(t, "a server that says nothing", err, shamir.ErrConnection); !strings.Contains(failure.Message, "UDP") {
			t.Errorf("the error does not say where to look: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		_, err = shamir.Open(ctx, addr, password, pin, quic.Transport())
		if wantError(t, "a program that waits no longer", err, shamir.ErrCanceled); !errors.Is(err, context.Canceled) {
			t.Errorf("the cause is lost: %v", err)
		}
	})
}

// A name may stand for addresses at which nobody is, here ::1 on most systems.
func TestAName(t *testing.T) {
	noGoroutinesLeft(t, "localhost", func(t *testing.T) {
		server, _, pin := service(t, listen.Options{}, func(server *peer.Server, addr string) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				t.Fatal(err)
			}
			// A key signs the address that was dialled.
			server.Authority = "localhost:" + port
		})
		pinged(t, "a name", "shamir+quic://"+server.Authority, shamir.Key(peer.Account, peer.KeyID, server.Signer()), pin,
			shamir.WithRoots(peer.Roots(t)))
	})
}
