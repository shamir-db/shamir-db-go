package transport_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// served starts a server and returns it with a configuration that knows its pin.
func served(t testing.TB, o listen.Options, handle func(*peer.Session, peer.Request) error) (*peer.Server, link.Config) {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = handle
	l := listen.QUIC(t, o)
	server.Serve(t, l)
	pins := identity.NewMemoryStore()
	if err := pins.Save(patient(t), l.Endpoint.Authority(), nil, server.Pin()); err != nil {
		t.Fatal(err)
	}
	return server, link.Config{Endpoint: l.Endpoint, Channel: overQUIC(native.Limits{}), Trust: link.Trust{Pins: pins}}
}

func withKey(s *peer.Server) link.Key {
	return link.Key{Account: peer.Account, ID: peer.KeyID, Signer: s.Signer()}
}

func withPassword(password string) link.Password {
	return link.Password{Account: peer.Account, Secret: crypto.NewSecret([]byte(password))}
}

func linked(t testing.TB, c link.Config, with link.Credentials) *link.Link {
	t.Helper()
	l, err := link.Open(patient(t), c, with)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func mustEcho(t testing.TB, l *link.Link, body []byte) {
	t.Helper()
	// The link clears what it was given.
	if got, err := l.Do(patient(t), bytes.Clone(body)); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("the reply to %d bytes: %d bytes, %v", len(body), len(got), err)
	}
}

func TestLogins(t *testing.T) {
	noGoroutinesLeft(t, "logins", func(t *testing.T) {
		server, c := served(t, listen.Options{}, nil)
		l := linked(t, c, withPassword(peer.Password))
		mustEcho(t, l, []byte("after a password"))
		l.Close()

		l = linked(t, c, withKey(server))
		mustEcho(t, l, []byte("after a key"))
		state, err := l.Session().ResumeState()
		if err != nil {
			t.Fatal(err)
		}
		l.Close()

		// The session goes on over another connection.
		next, err := link.Resume(patient(t), c, state)
		if err != nil {
			t.Fatal(err)
		}
		mustEcho(t, next, []byte("after a reconnect"))
		next.Close()
		if got, want := server.Events(), []string{"password", "key", "reconnect"}; !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
	})
}

// TestLoginThatEndsAtEachFrame ends the connection in the place of each frame of the server.
// When the server does it in its way, it has refused; when the connection breaks, nobody knows,
// and a password must not be taken for a wrong one.
func TestLoginThatEndsAtEachFrame(t *testing.T) {
	stages := []link.Stage{link.StageSilent, link.StageProof, link.StageAccepted, link.StageAccepted}
	for name, test := range map[string]struct {
		end    func(c *listen.Conn)
		target error
	}{
		"refused": {func(c *listen.Conn) { _ = c.Close() }, fault.ErrLoginRefused},
		"cut":     {func(c *listen.Conn) { c.Cut() }, fault.ErrTransport},
	} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			for at, stage := range stages {
				_, c := served(t, listen.Options{Write: func(c *listen.Conn, n int) bool {
					if n == at {
						test.end(c)
					}
					return n < at
				}}, nil)
				_, err := link.Open(patient(t), c, withPassword(peer.Password))
				wantFault(t, "the login", err, test.target)
				var opening *link.OpenError
				if !errors.As(err, &opening) || opening.Stage != stage || opening.Spent != (stage == link.StageProof) {
					t.Errorf("in the place of the frame %d: %+v, want the stage %d", at, opening, stage)
				}
			}
			// One frame later the login is through.
			_, c := served(t, listen.Options{Write: func(_ *listen.Conn, n int) bool { return n < len(stages) }}, nil)
			linked(t, c, withPassword(peer.Password))
		})
	}
}

func TestLoginRefused(t *testing.T) {
	noGoroutinesLeft(t, "refused", func(t *testing.T) {
		_, c := served(t, listen.Options{}, nil)
		_, err := link.Open(patient(t), c, withPassword("another password"))
		wantFault(t, "a wrong password", err, fault.ErrLoginRefused)
		wrong := c
		wrong.Trust.Pins = identity.NewMemoryStore()
		wrong.Trust.First = &identity.Pin{1}
		_, err = link.Open(patient(t), wrong, withPassword(peer.Password))
		wantFault(t, "another server", err, fault.ErrPinMismatch)
	})
}

func TestRequestIsCut(t *testing.T) {
	noGoroutinesLeft(t, "cut", func(t *testing.T) {
		server, c := served(t, listen.Options{}, func(s *peer.Session, _ peer.Request) error {
			s.Cut()
			return errors.New("cut")
		})
		l := linked(t, c, withKey(server))
		_, err := l.Do(patient(t), []byte("a"))
		var refused *link.RequestError
		if !errors.As(err, &refused) || refused.Outcome != link.Unknown || !errors.Is(err, fault.ErrTransport) {
			t.Errorf("a request whose reply was lost: %v", err)
		}
		peer.Soon(t, "the end of the link", l.Over())
	})
}

// TestLargeReply has bodies of several windows in both directions.
func TestLargeReply(t *testing.T) {
	noGoroutinesLeft(t, "large", func(t *testing.T) {
		server, c := served(t, listen.Options{}, nil)
		l := linked(t, c, withKey(server))
		mustEcho(t, l, bytes.Repeat([]byte{1, 2, 3, 4, 5}, 2_000_000))
		mustEcho(t, l, []byte("and the link goes on"))
	})
}

// TestManyRequests has as many at once as the server takes, and one more on the place that is
// kept for a ping. They are answered from the last to the first.
func TestManyRequests(t *testing.T) {
	noGoroutinesLeft(t, "requests", func(t *testing.T) {
		const count = link.DefaultInFlight
		var held []peer.Request
		server, c := served(t, listen.Options{}, func(s *peer.Session, r peer.Request) error {
			if held = append(held, r); len(held) < count {
				return nil
			}
			for _, r := range slices.Backward(held) {
				if err := s.Reply(r.ID, r.Body); err != nil {
					return err
				}
			}
			return nil
		})
		l := linked(t, c, withKey(server))
		var all sync.WaitGroup
		for i := range count {
			all.Go(func() {
				want, do := fmt.Sprintf("request %d", i), l.Do
				if i == 0 {
					do = l.Ping
				}
				if got, err := do(patient(t), []byte(want)); err != nil || string(got) != want {
					t.Errorf("%s: %q, %v", want, got, err)
				}
			})
		}
		all.Wait()
	})
}

// TestLastReplies: a server that stops answers what it has taken, and ends the stream behind
// that. Its close of the connection, which follows, is in TestNothingIsLostAtAClose beside the
// code.
func TestLastReplies(t *testing.T) {
	noGoroutinesLeft(t, "last", func(t *testing.T) {
		const count = 8
		body := bytes.Repeat([]byte{9}, 100_000)
		requests := 0
		server, c := served(t, listen.Options{}, func(s *peer.Session, r peer.Request) error {
			if err := s.Reply(r.ID, r.Body); err != nil {
				return err
			}
			if requests++; requests < count {
				return nil
			}
			return errors.New("the server stops")
		})
		l := linked(t, c, withKey(server))
		var all sync.WaitGroup
		for range count {
			all.Go(func() {
				if got, err := l.Do(patient(t), bytes.Clone(body)); err != nil || !bytes.Equal(got, body) {
					t.Errorf("a reply before the end: %d bytes, %v", len(got), err)
				}
			})
		}
		all.Wait()
		peer.Soon(t, "the end of the link", l.Over())
		if err := l.Err(); !errors.Is(err, fault.ErrEnded) {
			t.Errorf("the end of the link: %v", err)
		}
	})
}
