package transport_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// served starts a server on one transport and returns it with a configuration
// that knows its pin.
func served(t testing.TB, kind address.Kind, handle func(*peer.Session, peer.Request) error) (*peer.Server, link.Config) {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = handle
	l := peer.Listen(t, kind)
	server.Serve(t, l)
	return server, link.Config{Endpoint: l.Endpoint, Trust: link.Trust{Pins: pinned(t, l.Endpoint, server.Pin())}}
}

func pinned(t testing.TB, e address.Endpoint, pin identity.Pin) *identity.MemoryStore {
	t.Helper()
	pins := identity.NewMemoryStore()
	if err := pins.Save(context.Background(), e.Authority(), nil, pin); err != nil {
		t.Fatal(err)
	}
	return pins
}

func withKey(s *peer.Server) link.Key {
	return link.Key{Account: peer.Account, ID: peer.KeyID, Signer: s.Signer()}
}

func withPassword(password string) link.Password {
	return link.Password{Account: peer.Account, Secret: crypto.NewSecret([]byte(password))}
}

// opened logs in with the key and closes the link with the test.
func opened(t testing.TB, s *peer.Server, c link.Config) *link.Link {
	t.Helper()
	l, err := link.Open(patient(t), c, withKey(s))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// mustEcho sends one request to a server that answers with its body.
func mustEcho(t testing.TB, l *link.Link, text string) {
	t.Helper()
	if got, err := l.Do(patient(t), []byte(text)); err != nil || string(got) != text {
		t.Fatalf("the reply to %q: %q, %v", text, got, err)
	}
}

func wantOutcome(t testing.TB, what string, err error, outcome link.Outcome, target error) {
	t.Helper()
	var refused *link.RequestError
	if !errors.As(err, &refused) || refused.Outcome != outcome || !errors.Is(err, target) {
		t.Errorf("%s: got %v, want %v, %v", what, err, target, outcome)
	}
}

// wantStage also checks Spent: only a password that was sent and not accepted is.
func wantStage(t testing.TB, what string, err error, stage link.Stage, target error) *fault.Error {
	t.Helper()
	var opening *link.OpenError
	if !errors.As(err, &opening) || opening.Stage != stage || opening.Spent && stage != link.StageProof {
		t.Errorf("%s: got %v at %+v, want stage %d", what, err, opening, stage)
	}
	return wantFault(t, what, err, target)
}

func wantSpent(t testing.TB, what string, err error, spent bool) {
	t.Helper()
	var opening *link.OpenError
	if !errors.As(err, &opening) || opening.Spent != spent {
		t.Errorf("%s: spent is not %v: %+v", what, spent, opening)
	}
}

func TestLogins(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, nil)

		// The first pin comes with the first login.
		known := c.Trust.Pins
		c.Trust.Pins, c.Trust.AcceptNew = identity.NewMemoryStore(), true
		l, err := link.Open(patient(t), c, withPassword(peer.Password))
		if err != nil {
			t.Fatal(err)
		}
		mustEcho(t, l, "after a password")
		if pin, err := c.Trust.Pins.Pin(context.Background(), c.Endpoint.Authority()); err != nil || pin == nil || *pin != server.Pin() {
			t.Errorf("the pin of the new server: %v, %v", pin, err)
		}
		l.Close()

		c.Trust.Pins, c.Trust.AcceptNew = known, false
		l = opened(t, server, c)
		mustEcho(t, l, "after a key")
		if l.Resumed() || l.Session().Account() != peer.Account {
			t.Errorf("a new session: %v", l.Session())
		}
		state, err := l.Session().ResumeState()
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
		if l.Session().Identity().Len() != 0 {
			t.Error("the secrets of the session outlive the link")
		}

		next, err := link.Resume(patient(t), c, state)
		if err != nil {
			t.Fatal(err)
		}
		mustEcho(t, next, "after a reconnect")
		mustEcho(t, next, "and once more")
		if !next.Resumed() {
			t.Error("a continued session says it is new")
		}
		next.EndSession()
		_, err = link.Resume(patient(t), c, state)
		wantFault(t, "a reconnect after the logout", err, fault.ErrPrimaryLoginRequired)
		if got, want := server.Events(), []string{"password", "key", "reconnect"}; !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
	})
}

func TestLoginRefused(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, nil)
		_, err := link.Open(patient(t), c, withPassword("another password"))
		wantStage(t, "a wrong password", err, link.StageProof, fault.ErrLoginRefused)
		wantSpent(t, "a wrong password", err, true)
		_, err = link.Open(patient(t), c, link.Key{Account: peer.Account, ID: "kid-2", Signer: server.Signer()})
		wantStage(t, "an unknown key", err, link.StageProof, fault.ErrLoginRefused)
		wantSpent(t, "an unknown key", err, false)

		server.Silence(1)
		_, err = link.Open(patient(t), c, withKey(server))
		wantStage(t, "a server that throttles", err, link.StageSilent, fault.ErrLoginRefused)

		wrong := c
		wrong.Trust.Pins = pinned(t, c.Endpoint, identity.Pin{1})
		_, err = link.Open(patient(t), wrong, withPassword(peer.Password))
		f := wantStage(t, "another server", err, link.StageAnswered, fault.ErrPinMismatch)
		if f.Server == nil || f.Server.PresentedPin != [32]byte(server.Pin()) {
			t.Errorf("the pin of the other server: %+v", f.Server)
		}
		unknown := c
		unknown.Trust.Pins = identity.NewMemoryStore()
		_, err = link.Open(patient(t), unknown, withPassword(peer.Password))
		wantStage(t, "an unknown server", err, link.StageAnswered, fault.ErrUnknownServer)
		if pin, err := unknown.Trust.Pins.Pin(context.Background(), c.Endpoint.Authority()); err != nil || pin != nil {
			t.Errorf("the pin of a refused server was saved: %v, %v", pin, err)
		}
		unknown.Trust.AcceptNew = true
		_, err = link.Open(patient(t), unknown, withKey(server))
		wantStage(t, "a key for an unknown server", err, link.StageOpen, fault.ErrLocal)
		if events := server.Events(); slices.Contains(events, "password") || slices.Contains(events, "key") {
			t.Errorf("a refused login went through: %q", events)
		}
	})
}

// store is a store of pins that fails.
type store struct {
	identity.Store
	pin, save error
}

func (s store) Pin(ctx context.Context, server string) (*identity.Pin, error) {
	if s.pin != nil {
		return nil, s.pin
	}
	return s.Store.Pin(ctx, server)
}

func (s store) Save(context.Context, string, *identity.Pin, identity.Pin) error { return s.save }

func TestPinStoreFails(t *testing.T) {
	noGoroutinesLeft(t, "stores", func(t *testing.T) {
		server, c := served(t, address.Plain, nil)
		c.Trust.AcceptNew = true
		c.Trust.Pins = store{Store: identity.NewMemoryStore(), pin: errors.New("a broken disk")}
		_, err := link.Open(patient(t), c, withPassword(peer.Password))
		wantStage(t, "a store that can not be read", err, link.StageOpen, fault.ErrLocal)
		if events := server.Events(); len(events) != 0 {
			t.Errorf("a login without knowing the pin: %q", events)
		}
		c.Trust.Pins = store{Store: identity.NewMemoryStore(), save: identity.ErrStoreChanged}
		_, err = link.Open(patient(t), c, withPassword(peer.Password))
		wantStage(t, "another program was faster", err, link.StageAccepted, identity.ErrStoreChanged)
		// The session does not keep its place on the server.
		if got, want := server.Events(), []string{"password", "logout"}; !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
		c.Trust.Pins = nil
		_, err = link.Open(patient(t), c, withPassword(peer.Password))
		wantStage(t, "no store", err, link.StageOpen, fault.ErrLocal)
	})
}

// TestLoginIsGivenUp has a server that takes the connection and says nothing.
func TestLoginIsGivenUp(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		l := peer.Listen(t, kind)
		heard := make(chan struct{}, 2)
		done, over := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for range 2 {
				c, err := l.Accept()
				if err != nil {
					return
				}
				// Not before the client has given up: a server that closes refuses.
				defer c.Cut()
				if _, err := c.Read(); err == nil {
					heard <- struct{}{}
				}
			}
			peer.Held(over)
		}()
		c := link.Config{Endpoint: l.Endpoint, Trust: link.Trust{Pins: identity.NewMemoryStore(), AcceptNew: true}}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			peer.Held(heard)
			cancel()
		}()
		_, err := link.Open(ctx, c, withPassword(peer.Password))
		if wantStage(t, "a login given up", err, link.StageSilent, fault.ErrLocal); !errors.Is(err, context.Canceled) {
			t.Errorf("the cause is lost: %v", err)
		}
		c.LoginTimeout = 100 * time.Millisecond
		_, err = link.Open(patient(t), c, withPassword(peer.Password))
		if wantFault(t, "a login that takes too long", err, fault.ErrTransport); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the cause is lost: %v", err)
		}
		close(over)
		l.Close()
		peer.Soon(t, "the end of the listener", done)
	})
}

// TestLateRefusal: after many wrong passwords the server holds its refusal back for
// longer than a login may take. It is one all the same.
func TestLateRefusal(t *testing.T) {
	noGoroutinesLeft(t, "late", func(t *testing.T) {
		server, c := served(t, address.Plain, nil)
		// Connection, challenge and Argon2id have to fit in, on a busy machine too.
		c.LoginTimeout = 3 * time.Second
		server.Delay(c.LoginTimeout)
		_, err := link.Open(patient(t), c, withPassword("another password"))
		wantStage(t, "a refusal after the time of the login", err, link.StageProof, fault.ErrLoginRefused)
	})
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, nil)
		c.AnswerTimeout = 20 * time.Millisecond
		server.Delay(200 * time.Millisecond)
		_, err := link.Open(patient(t), c, withPassword("another password"))
		if wantStage(t, "a password without an answer", err, link.StageProof, fault.ErrTransport); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the cause is lost: %v", err)
		}
		wantSpent(t, "a password without an answer", err, true)
	})
}

// TestRotation: the server accepts the password, and only then the client says no.
func TestRotation(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, nil)
		old := server.Pin()
		server.Rotate(t)
		_, err := link.Open(patient(t), c, withPassword(peer.Password))
		f := wantStage(t, "a new key", err, link.StageAccepted, fault.ErrPinMismatch)
		if f.Server == nil || f.Server.Rotation == nil || f.Server.Rotation.NewPin != [32]byte(server.Pin()) {
			t.Errorf("the change of the key: %+v", f.Server)
		}
		wantSpent(t, "a new key", err, false)

		c.Trust.AcceptRotation = true
		l, err := link.Open(patient(t), c, withPassword(peer.Password))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		if pin, err := c.Trust.Pins.Pin(context.Background(), c.Endpoint.Authority()); err != nil || pin == nil || *pin != server.Pin() || *pin == old {
			t.Errorf("the pin after the change: %v, %v", pin, err)
		}
	})
}

// TestPasswordLoginsAtOnce: each takes much memory, so two run and the rest waits
// before it connects.
func TestPasswordLoginsAtOnce(t *testing.T) {
	noGoroutinesLeft(t, "logins", func(t *testing.T) {
		const logins, together = 6, 2
		l := peer.Listen(t, address.Plain)
		arrived, release := make(chan struct{}, logins), make(chan struct{})
		var mu sync.Mutex
		active, most := 0, 0
		count := func(change int) {
			mu.Lock()
			defer mu.Unlock()
			active += change
			most = max(most, active)
		}
		var all sync.WaitGroup
		for range logins {
			all.Go(func() {
				c, err := l.Accept()
				if err != nil {
					t.Error(err)
					return
				}
				count(1)
				_, _ = c.Read()
				arrived <- struct{}{}
				peer.Held(release)
				count(-1)
				c.Close()
			})
			all.Go(func() {
				c := link.Config{Endpoint: l.Endpoint, Trust: link.Trust{Pins: identity.NewMemoryStore(), AcceptNew: true}}
				_, err := link.Open(patient(t), c, withPassword(peer.Password))
				wantStage(t, "a login that is refused", err, link.StageSilent, fault.ErrLoginRefused)
			})
		}
		for range logins / together {
			for range together {
				peer.Soon(t, "a login", arrived)
			}
			for range together {
				release <- struct{}{}
			}
		}
		all.Wait()
		if most != together {
			t.Errorf("%d logins with a password at once", most)
		}
	})
}

// TestManyRequests answers in another order than it was asked.
func TestManyRequests(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		var held []peer.Request
		server, c := served(t, kind, func(s *peer.Session, r peer.Request) error {
			if held = append(held, r); len(held) < 4 {
				return nil
			}
			slices.Reverse(held)
			for _, r := range held {
				if err := s.Reply(r.ID, r.Body); err != nil {
					return err
				}
			}
			held = nil
			return nil
		})
		// One of the places is for a ping or a logout.
		c.InFlight = 8 + 1
		l := opened(t, server, c)
		var all sync.WaitGroup
		for i := range 40 {
			all.Go(func() {
				want := fmt.Sprintf("request %d", i)
				if got, err := l.Do(patient(t), []byte(want)); err != nil || string(got) != want {
					t.Errorf("%s: %q, %v", want, got, err)
				}
			})
		}
		all.Wait()
	})
}

func TestRequestIsGivenUp(t *testing.T) {
	noGoroutinesLeft(t, "requests", func(t *testing.T) {
		arrived := make(chan struct{}, 1)
		var first peer.Request
		server, c := served(t, address.TLS, func(s *peer.Session, r peer.Request) error {
			if string(r.Body) == "slow" {
				first = r
				arrived <- struct{}{}
				return nil
			}
			// The late reply comes before the one that is waited for.
			return errors.Join(s.Reply(first.ID, []byte("late")), s.Reply(r.ID, r.Body))
		})
		c.InFlight = 2 + 1
		l := opened(t, server, c)

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			peer.Held(arrived)
			cancel()
		}()
		slow, unsent := []byte("slow"), []byte("never sent")
		_, err := l.Do(ctx, slow)
		wantOutcome(t, "a request given up", err, link.Unknown, context.Canceled)
		_, err = l.Do(ctx, unsent)
		wantOutcome(t, "a request nobody waits for", err, link.NotApplied, context.Canceled)
		mustEcho(t, l, "the link goes on")
		// The writer has taken another request since: it is done with the first.
		if !bytes.Equal(slow, make([]byte, len(slow))) || !bytes.Equal(unsent, make([]byte, len(unsent))) {
			t.Errorf("the bodies are not cleared: %q, %q", slow, unsent)
		}

		// A request that is larger than a frame is refused here, and only that.
		_, err = l.Do(patient(t), make([]byte, frame.MaxAfterLogin))
		wantOutcome(t, "a request larger than a frame", err, link.NotApplied, fault.ErrTooLarge)
		if l.Err() != nil {
			t.Errorf("a large request ended the link: %v", l.Err())
		}
	})
}

// TestInFlight has a server that never answers but to a ping.
func TestInFlight(t *testing.T) {
	noGoroutinesLeft(t, "limit", func(t *testing.T) {
		arrived := make(chan struct{}, 2)
		server, c := served(t, address.Plain, func(s *peer.Session, r peer.Request) error {
			if string(r.Body) == "ping" {
				return s.Reply(r.ID, r.Body)
			}
			arrived <- struct{}{}
			return nil
		})
		c.InFlight = 2 + 1
		l := opened(t, server, c)
		results := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := l.Do(context.Background(), []byte("a"))
				results <- err
			}()
		}
		peer.Soon(t, "the first request", arrived)
		peer.Soon(t, "the second request", arrived)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		_, err := l.Do(ctx, []byte("one too many"))
		wantOutcome(t, "a request over the limit", err, link.NotApplied, context.DeadlineExceeded)
		for range 2 {
			if _, err := l.Ping(patient(t), []byte("ping")); err != nil {
				t.Errorf("a ping beside full places: %v", err)
			}
		}

		l.Close()
		for range 2 {
			wantOutcome(t, "a request during the close", peer.Soon(t, "the answer to the request", results), link.Unknown, link.ErrClosed)
		}
		_, err = l.Do(patient(t), []byte("a"))
		wantOutcome(t, "a request after the close", err, link.NotApplied, link.ErrClosed)
		l.Close()
	})
}

func TestLinkIsCut(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, func(s *peer.Session, _ peer.Request) error {
			s.Cut()
			return errors.New("cut")
		})
		l := opened(t, server, c)
		_, err := l.Do(patient(t), []byte("a"))
		wantOutcome(t, "a request whose reply was lost", err, link.Unknown, fault.ErrTransport)
		peer.Soon(t, "the end of the link", l.Over())
		if !errors.Is(l.Err(), fault.ErrTransport) {
			t.Errorf("the end of the link: %v", l.Err())
		}
		_, err = l.Do(patient(t), []byte("a"))
		wantOutcome(t, "a request after the end", err, link.NotApplied, fault.ErrTransport)
	})
}

func TestRefusals(t *testing.T) {
	noGoroutinesLeft(t, "codes", func(t *testing.T) {
		server, c := served(t, address.Plain, func(s *peer.Session, r peer.Request) error { return s.Refuse(r.ID, string(r.Body)) })
		l := opened(t, server, c)
		state, err := l.Session().ResumeState()
		if err != nil {
			t.Fatal(err)
		}
		_, err = l.Do(patient(t), []byte("internal_error"))
		wantOutcome(t, "another code", err, link.Unknown, &fault.Error{Kind: fault.Refused, Code: "internal_error"})
		if l.Err() != nil {
			t.Fatalf("a refusal ended the link: %v", l.Err())
		}
		_, err = l.Do(patient(t), []byte("session_invalidated"))
		wantOutcome(t, "a session that is over", err, link.NotApplied, fault.ErrRefused)
		_, err = l.Do(patient(t), []byte("a"))
		wantOutcome(t, "a request after that", err, link.NotApplied, fault.ErrRefused)
		// Nothing waits, so the link does not wait either.
		peer.Soon(t, "the end of the link", l.Gone())
		if !errors.Is(l.Err(), fault.ErrRefused) || !l.SessionOver() {
			t.Errorf("the end of the link: %v", l.Err())
		}
		_, err = link.Resume(patient(t), c, state)
		wantFault(t, "a state of a session that is over", err, fault.ErrPrimaryLoginRequired)
	})
}

// TestSessionEndsUnderOtherRequests: the request that has ended the session, for
// example a password change, is answered after another one was refused.
func TestSessionEndsUnderOtherRequests(t *testing.T) {
	type answer struct {
		body []byte
		err  error
	}
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		for _, comes := range []bool{true, false} {
			arrived := make(chan uint32, 1)
			var first uint32
			server, c := served(t, kind, func(s *peer.Session, r peer.Request) error {
				if string(r.Body) == "change" {
					first = r.ID
					arrived <- r.ID
					return nil
				}
				err := s.Refuse(r.ID, "session_invalidated")
				if comes {
					err = errors.Join(err, s.Reply(first, []byte("changed")))
				}
				return err
			})
			c.Linger = patience
			if !comes {
				c.Linger = 20 * time.Millisecond
			}
			l := opened(t, server, c)
			answers := make(chan answer, 1)
			go func() {
				body, err := l.Do(context.Background(), []byte("change"))
				answers <- answer{body, err}
			}()
			peer.Soon(t, "the request that ends the session", arrived)
			_, err := l.Do(patient(t), []byte("another"))
			wantOutcome(t, "the request that is refused", err, link.NotApplied, fault.ErrRefused)
			got := peer.Soon(t, "the answer to the request at work", answers)
			if !comes {
				wantOutcome(t, "a request that is not answered in time", got.err, link.Unknown, fault.ErrRefused)
			} else if got.err != nil || string(got.body) != "changed" {
				t.Errorf("the request at work: %q, %v", got.body, got.err)
			}
			peer.Soon(t, "the end of the link", l.Gone())
		}
	})
}

func TestLogOut(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, nil)
		l := opened(t, server, c)
		state, err := l.Session().ResumeState()
		if err != nil {
			t.Fatal(err)
		}
		if err := l.LogOut(patient(t)); err != nil {
			t.Error(err)
		}
		if !l.SessionOver() || !errors.Is(l.Err(), link.ErrClosed) {
			t.Errorf("the link after the logout: %v", l.Err())
		}
		_, err = link.Resume(patient(t), c, state)
		wantFault(t, "a reconnect after the logout", err, fault.ErrPrimaryLoginRequired)
		wantOutcome(t, "a second logout", l.LogOut(patient(t)), link.NotApplied, link.ErrClosed)
		if got, want := server.Events(), []string{"key", "logout"}; !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
	})
}

// TestTimesOfALink lets the clock of the link run ahead after the login.
func TestTimesOfALink(t *testing.T) {
	noGoroutinesLeft(t, "times", func(t *testing.T) {
		var ahead atomic.Int64
		server, c := served(t, address.Plain, func(s *peer.Session, r peer.Request) error {
			switch string(r.Body) {
			case "refused":
				return s.Refuse(r.ID, "internal_error")
			case "one too many":
				return s.Refuse(r.ID, "rate_limited")
			}
			return peer.Echo(s, r)
		})
		c.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		begin := time.Now().Round(0)
		l := opened(t, server, c)
		if l.LastRead().Before(begin) || l.LastAccepted().Before(begin) {
			t.Errorf("a new link: %v, %v", l.LastRead(), l.LastAccepted())
		}
		ahead.Store(int64(time.Hour))
		_, err := l.Do(patient(t), []byte("refused"))
		wantOutcome(t, "a refused request", err, link.Unknown, fault.ErrRefused)
		if l.LastRead().Before(begin.Add(time.Hour)) || !l.LastAccepted().Before(begin.Add(time.Hour)) {
			t.Errorf("a refused request: %v, %v", l.LastRead(), l.LastAccepted())
		}
		mustEcho(t, l, "a")
		if l.LastAccepted().Before(begin.Add(time.Hour)) {
			t.Errorf("an answered request: %v", l.LastAccepted())
		}
		// The server knows then that the session is in use.
		ahead.Store(int64(2 * time.Hour))
		_, err = l.Ping(patient(t), []byte("one too many"))
		wantOutcome(t, "one request too many", err, link.NotApplied, tooMany)
		if l.LastAccepted().Before(begin.Add(2 * time.Hour)) {
			t.Errorf("one request too many: %v", l.LastAccepted())
		}
	})
}

func TestWhatEndsALink(t *testing.T) {
	for name, items := range map[string][]any{
		"a reply nobody asked for":  {uint64(1), uint64(77), []byte("a")},
		"a reply without a number":  {uint64(1), nil, []byte("a")},
		"another role":              {uint64(4), uint64(1), []byte("a")},
		"a reply without a body":    {uint64(1), uint64(1)},
		"a push without its number": {uint64(3), []any{}},
	} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			server, c := served(t, address.Plain, func(s *peer.Session, _ peer.Request) error { return s.Send(items...) })
			l := opened(t, server, c)
			_, err := l.Do(patient(t), []byte("a"))
			wantOutcome(t, name, err, link.Unknown, fault.ErrProtocol)
		})
	}
	noGoroutinesLeft(t, "a refusal without a number", func(t *testing.T) {
		server, c := served(t, address.Plain, func(s *peer.Session, _ peer.Request) error {
			return s.Send(uint64(2), nil, "internal_error")
		})
		l := opened(t, server, c)
		_, err := l.Do(patient(t), []byte("a"))
		wantOutcome(t, "a refusal without a number", err, link.Unknown, fault.ErrRefused)
	})
}

func TestPushes(t *testing.T) {
	noGoroutinesLeft(t, "pushes", func(t *testing.T) {
		server, c := served(t, address.WebSocket, func(s *peer.Session, r peer.Request) error {
			for i := range uint64(3) {
				if err := s.Push(9, i, []byte{byte(i)}); err != nil {
					return err
				}
			}
			return s.Reply(r.ID, r.Body)
		})
		var got []frame.Push
		var from []*link.Link
		c.Push = func(l *link.Link, p frame.Push) { got, from = append(got, p), append(from, l) }
		l := opened(t, server, c)
		mustEcho(t, l, "subscribe")
		// The reply came after the pushes, on the same goroutine.
		if len(got) != 3 {
			t.Fatalf("%d pushes", len(got))
		}
		for i, p := range got {
			if from[i] != l || p.Subscription != 9 || p.Sequence != uint64(i) || p.Kind != frame.PushEvent || !bytes.Equal(p.Data, []byte{byte(i)}) {
				t.Errorf("push %d: %+v", i, p)
			}
		}
	})
	noGoroutinesLeft(t, "a handler that waits", func(t *testing.T) {
		server, c := served(t, address.Plain, func(s *peer.Session, _ peer.Request) error { return s.Push(9, 0, []byte("a")) })
		waits := make(chan struct{})
		c.Push = func(l *link.Link, _ frame.Push) {
			close(waits)
			peer.Held(l.Over())
		}
		l := opened(t, server, c)
		results := make(chan error, 1)
		go func() {
			_, err := l.Do(context.Background(), []byte("a"))
			results <- err
		}()
		peer.Soon(t, "the push", waits)
		l.Close()
		wantOutcome(t, "a request during the close", peer.Soon(t, "the answer to the request", results), link.Unknown, link.ErrClosed)
	})
	noGoroutinesLeft(t, "dropped", func(t *testing.T) {
		server, c := served(t, address.Plain, func(s *peer.Session, r peer.Request) error {
			return errors.Join(s.Push(9, 0, []byte("a")), s.Reply(r.ID, r.Body))
		})
		mustEcho(t, opened(t, server, c), "nobody listens")
	})
}

// TestServerThatStopsReading: a write has its limit, and then nothing hangs.
func TestServerThatStopsReading(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		stop := make(chan struct{})
		server, c := served(t, kind, func(*peer.Session, peer.Request) error {
			peer.Held(stop)
			return nil
		})
		// After served: the server waits for its handler when the test ends.
		t.Cleanup(func() { close(stop) })
		// 60 MB are more than the systems take on both sides.
		const requests = 512
		c.InFlight, c.WriteTimeout = requests, 50*time.Millisecond
		l := opened(t, server, c)
		var all sync.WaitGroup
		for range requests {
			all.Go(func() {
				// Below the size that is given more time.
				_, err := l.Do(context.Background(), make([]byte, 120<<10))
				var refused *link.RequestError
				if !errors.As(err, &refused) {
					t.Errorf("a request to a server that does not read: %v", err)
				}
			})
		}
		all.Wait()
		if err := l.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the end of the link: %v", err)
		}
	})
}

// TestResumeState: only the server knows whether it still has the session, and
// Forget ends the state here.
func TestResumeState(t *testing.T) {
	noGoroutinesLeft(t, "states", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		l := opened(t, server, c)
		state, err := l.Session().ResumeState()
		if err != nil {
			t.Fatal(err)
		}
		server.ForgetSession()
		_, err = link.Resume(patient(t), c, state)
		wantStage(t, "a session the server does not know", err, link.StageSilent, fault.ErrReconnectRefused)
		state.Forget()
		_, err = link.Resume(patient(t), c, state)
		wantFault(t, "a state given up", err, fault.ErrPrimaryLoginRequired)
		_, err = link.Resume(patient(t), c, (*login.ResumeState)(nil))
		wantStage(t, "no state", err, link.StageOpen, fault.ErrLocal)
	})
}

// What the server has no room for is sent again after a pause, before anything else.
func TestTooManyRequests(t *testing.T) {
	noGoroutinesLeft(t, "one after the other", func(t *testing.T) {
		seen := make(chan string, 8)
		w := openCrowded(t, 1, func(s *peer.Session, r peer.Request) error {
			seen <- string(r.Body)
			return peer.Echo(s, r)
		})
		w.isFull.Store(true)
		first := w.ask(patient(t), "first")
		calm := w.rests(t, 100*time.Millisecond)
		// The first one keeps its place, and this one waits for that. A ping needs neither the place
		// nor the end of the pause, and its refusal is an answer.
		second := w.ask(patient(t), "second")
		_, err := w.Ping(patient(t), []byte("ping"))
		wantOutcome(t, "a ping that is refused", err, link.NotApplied, tooMany)
		close(calm)
		calm = w.rests(t, 200*time.Millisecond)
		w.isFull.Store(false)
		close(calm)
		wantAnswer(t, "the first answer", first)
		wantAnswer(t, "the second answer", second)

		// The server has taken some since, so the pauses begin anew.
		w.isFull.Store(true)
		third := w.ask(patient(t), "third")
		calm = w.rests(t, 100*time.Millisecond)
		w.isFull.Store(false)
		close(calm)
		wantAnswer(t, "the third answer", third)
		for _, want := range []string{"first", "ping", "first", "third"} {
			if got := peer.Soon(t, "a refusal", w.refused); got != want {
				t.Errorf("the server has refused %q, want %q", got, want)
			}
		}
		for _, want := range []string{"first", "second", "third"} {
			if got := peer.Soon(t, "a request", seen); got != want {
				t.Errorf("the server has taken %q, want %q", got, want)
			}
		}
	})
	noGoroutinesLeft(t, "together", func(t *testing.T) {
		const count = 8
		var held []uint32
		w := openCrowded(t, count, func(s *peer.Session, r peer.Request) (err error) {
			if len(held) == count {
				return peer.Echo(s, r)
			}
			if held = append(held, r.ID); len(held) == count {
				for _, id := range held {
					err = errors.Join(err, s.Refuse(id, "rate_limited"))
				}
			}
			return err
		})
		var ends []<-chan error
		for i := range count {
			ends = append(ends, w.ask(patient(t), fmt.Sprint(i)))
		}
		close(w.rests(t, 100*time.Millisecond))
		for _, end := range ends {
			wantAnswer(t, "an answer", end)
		}
		if more := len(w.pauses); more > 0 {
			t.Errorf("requests that were refused together have made %d pauses more", more)
		}
	})
}

// Whatever ends the waiting, the request was not carried out, and the error says why it waited.
func TestWhatEndsTheWaiting(t *testing.T) {
	noGoroutinesLeft(t, "the context", func(t *testing.T) {
		w := openCrowded(t, 2, nil)
		w.isFull.Store(true)
		ctx, cancel := context.WithCancel(patient(t))
		first := w.ask(ctx, "first")
		calm := w.rests(t, 100*time.Millisecond)
		cancel()
		wantTold(t, "a request that was refused", peer.Soon(t, "the end of the request", first), context.Canceled)
		// One that comes during the pause is not sent, and has the same reason. When its time is
		// over before it has begun to wait, it has none.
		var told *link.RequestError
		for limit := time.Millisecond; told == nil || told.Refusal == nil; limit *= 2 {
			soon, end := context.WithTimeout(patient(t), limit)
			_, err := w.Do(soon, []byte("second"))
			end()
			wantOutcome(t, "a request during the pause", err, link.NotApplied, context.DeadlineExceeded)
			if !errors.As(err, &told) || limit > patience {
				t.Fatalf("a request during the pause: %v", err)
			}
		}
		w.isFull.Store(false)
		close(calm)
		// Both places are free.
		third, fourth := w.ask(patient(t), "third"), w.ask(patient(t), "fourth")
		wantAnswer(t, "the third answer", third)
		wantAnswer(t, "the fourth answer", fourth)
		if one := peer.Soon(t, "a refusal", w.refused); one != "first" || len(w.refused) > 0 {
			t.Errorf("the server has refused %q and %d more", one, len(w.refused))
		}
	})
	for name, test := range map[string]struct {
		end    func(t *testing.T, w *crowded)
		target error
	}{
		"close": {func(_ *testing.T, w *crowded) { w.Close() }, link.ErrClosed},
		"a logout": {func(t *testing.T, w *crowded) {
			// It does not wait for the end of the pause.
			if err := w.LogOut(patient(t)); err != nil {
				t.Errorf("the logout: %v", err)
			}
		}, link.ErrClosed},
		"a cut": {func(t *testing.T, w *crowded) {
			_, err := w.Ping(patient(t), []byte("cut"))
			wantOutcome(t, "the ping that is cut", err, link.Unknown, fault.ErrTransport)
		}, fault.ErrTransport},
		"the end of the session": {func(t *testing.T, w *crowded) {
			_, err := w.Ping(patient(t), []byte("over"))
			wantOutcome(t, "the ping after the end", err, link.NotApplied, fault.ErrRefused)
		}, fault.ErrRefused},
	} {
		noGoroutinesLeft(t, name, func(t *testing.T) {
			w := openCrowded(t, 1, func(s *peer.Session, r peer.Request) error {
				if string(r.Body) == "over" {
					return s.Refuse(r.ID, "session_invalidated")
				}
				return cutOn(s, r)
			})
			w.isFull.Store(true)
			first := w.ask(patient(t), "first")
			w.rests(t, 100*time.Millisecond)
			w.isFull.Store(false)
			test.end(t, w)
			wantTold(t, name, peer.Soon(t, "the end of the request", first), test.target)
		})
	}
}

// Requests that nobody waits for, and those that the link sends for itself.
func TestRefusalsOfOthers(t *testing.T) {
	noGoroutinesLeft(t, "a logout", func(t *testing.T) {
		w := openCrowded(t, 1, nil)
		w.isFull.Store(true)
		limit, left := patient(t), make(chan error, 1)
		go func() { left <- w.LogOut(limit) }()
		calm := w.rests(t, 100*time.Millisecond)
		w.isFull.Store(false)
		close(calm)
		wantAnswer(t, "the end of the logout", left)
		wantEvents(t, w.server, "key", "logout")
	})
	for code, outcome := range map[string]link.Outcome{"rate_limited": link.NotApplied, "session_expired": link.NotApplied, "internal_error": link.Unknown, "": link.Unknown} {
		noGoroutinesLeft(t, "given up, then "+code, func(t *testing.T) {
			arrived, late := make(chan struct{}, 1), make(chan error, 1)
			var slow uint32
			w := openCrowded(t, 1, func(s *peer.Session, r peer.Request) error {
				switch string(r.Body) {
				case "slow":
					slow = r.ID
					arrived <- struct{}{}
					return nil
				case "go on":
					if code == "" {
						return errors.New("the end of the link")
					}
					return errors.Join(s.Refuse(slow, code), peer.Echo(s, r))
				}
				return peer.Echo(s, r)
			})
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				peer.Held(arrived)
				cancel()
			}()
			_, err := w.DoLate(ctx, []byte("slow"), func(_ []byte, err error) { late <- err })
			wantOutcome(t, "a request given up", err, link.Unknown, context.Canceled)
			var failed *link.RequestError
			if !errors.As(err, &failed) || !failed.UnderWay {
				t.Errorf("the error does not say that the request is under way: %v", err)
			}
			_, err = w.Ping(patient(t), []byte("go on"))
			if code == "" {
				wantOutcome(t, "the ping at the end", err, link.Unknown, fault.ErrTransport)
				w.Close()
				if len(late) > 0 {
					t.Errorf("the end of the link is taken for an answer: %v", <-late)
				}
				return
			}
			if err != nil {
				t.Error(err)
			}
			err = peer.Soon(t, "the refusal", late)
			wantOutcome(t, "the late refusal", err, outcome, &fault.Error{Kind: fault.Refused, Code: code})
			if errors.As(err, &failed) && failed.UnderWay {
				t.Error("a request that was refused is not under way")
			}
			if code != "session_expired" {
				if code == "rate_limited" {
					close(w.rests(t, 100*time.Millisecond))
				}
				mustEcho(t, w.Link, "its place is free")
			}
		})
	}
	noGoroutinesLeft(t, "the ping of a doubt", func(t *testing.T) {
		w := openCrowded(t, 1, func(s *peer.Session, r peer.Request) error {
			if string(r.Body) == "ping" {
				return s.Refuse(r.ID, "rate_limited")
			}
			return peer.Echo(s, r)
		})
		// The refusal shows that the session lives.
		_, err := w.DoDoubting(patient(t), []byte("doubt"), []byte("ping"), patience, func([]byte) bool { return true })
		if err != nil || w.Err() != nil {
			t.Errorf("a doubt that a refusal has settled: %v, %v", err, w.Err())
		}
		close(w.rests(t, 100*time.Millisecond))
		mustEcho(t, w.Link, "the link goes on")
	})
}
