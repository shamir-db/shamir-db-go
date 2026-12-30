package transport_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// clock is a time that passes only while somebody sleeps.
type clock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.slept = append(c.slept, d)
	return ctx.Err()
}

// woke returns the pauses since the last call.
func (c *clock) woke() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	slept := c.slept
	c.slept = nil
	return slept
}

// cutOn is a server that cuts the connection at the request "cut".
func cutOn(s *peer.Session, r peer.Request) error {
	if string(r.Body) == "cut" {
		s.Cut()
		return errors.New("cut")
	}
	return peer.Echo(s, r)
}

// kept returns a keeper that logs in with the key on a clock of its own.
func kept(t testing.TB, server *peer.Server, c link.Config, attempts int) (*keeper.Keeper, *clock) {
	t.Helper()
	fake := &clock{now: time.Unix(1_700_000_000, 0)}
	k, err := keeper.New(keeper.Config{
		Link: c, Credentials: withKey(server), Attempts: attempts,
		Now: fake.Now, Sleep: fake.Sleep, Chance: func() float64 { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.Close)
	return k, fake
}

func mustLink(t testing.TB, k *keeper.Keeper) *link.Link {
	t.Helper()
	l, err := k.Link(patient(t))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func mustCut(t testing.TB, l *link.Link) {
	t.Helper()
	_, err := l.Do(patient(t), []byte("cut"))
	wantOutcome(t, "the request that is cut", err, link.Unknown, fault.ErrTransport)
	<-l.Over()
}

func wantEvents(t testing.TB, server *peer.Server, want ...string) {
	t.Helper()
	if got := server.Events(); !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

func wantPauses(t testing.TB, c *clock, want ...time.Duration) {
	t.Helper()
	if got := c.woke(); !slices.Equal(got, want) {
		t.Errorf("the pauses were %v, want %v", got, want)
	}
}

const gap = 500 * time.Millisecond

func TestKeeperReconnects(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		server, c := served(t, kind, cutOn)
		k, clock := kept(t, server, c, 0)

		// All who ask at once get the one link.
		links := make([]*link.Link, 16)
		var all sync.WaitGroup
		for i := range links {
			all.Go(func() { links[i], _ = k.Link(patient(t)) })
		}
		all.Wait()
		for _, l := range links {
			if l == nil || l != links[0] {
				t.Fatalf("different links: %v", links)
			}
		}
		wantEvents(t, server, "key")
		wantPauses(t, clock)

		first := links[0]
		mustEcho(t, first, "a")
		mustCut(t, first)
		next := mustLink(t, k)
		if next == first || !next.Resumed() || next.Session().Account() != peer.Account {
			t.Errorf("the session is not continued: %v", next.Session())
		}
		mustEcho(t, next, "b")
		if again := mustLink(t, k); again != next {
			t.Error("a link at work was replaced")
		}
		// Two connections of one process are never closer than the gap.
		wantPauses(t, clock, gap)

		// And again: the state goes with the session.
		mustCut(t, next)
		mustEcho(t, mustLink(t, k), "c")
		wantEvents(t, server, "key", "reconnect", "reconnect")
	})
}

func TestKeeperLogsInAgain(t *testing.T) {
	noGoroutinesLeft(t, "a server that forgot", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, clock := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		server.ForgetSession()
		l := mustLink(t, k)
		if l.Resumed() {
			t.Error("a new session says it is the old one")
		}
		mustEcho(t, l, "a")
		wantEvents(t, server, "key", "reconnect refused", "reconnect refused", "reconnect refused", "key")
		wantPauses(t, clock, gap, time.Second, 2*time.Second, gap)
	})
	noGoroutinesLeft(t, "a session that is over", func(t *testing.T) {
		server, c := served(t, address.TLS, func(s *peer.Session, r peer.Request) error { return s.Refuse(r.ID, "session_expired") })
		k, clock := kept(t, server, c, 0)
		_, err := mustLink(t, k).Do(patient(t), []byte("a"))
		wantOutcome(t, "a session that is over", err, link.NotApplied, fault.ErrRefused)
		if mustLink(t, k).Resumed() {
			t.Error("a session that is over was continued")
		}
		// No try with a session that is known to be over.
		wantEvents(t, server, "key", "key")
		wantPauses(t, clock, gap)
	})
}

func TestKeeperIsThrottled(t *testing.T) {
	noGoroutinesLeft(t, "the first login", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		server.Silence(2)
		k, clock := kept(t, server, c, 0)
		mustEcho(t, mustLink(t, k), "a")
		wantEvents(t, server, "silent", "silent", "key")
		wantPauses(t, clock, time.Second, 2*time.Second)
	})
	noGoroutinesLeft(t, "a reconnect", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, _ := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		server.Silence(2)
		if !mustLink(t, k).Resumed() {
			t.Error("the session was given up too early")
		}
		wantEvents(t, server, "key", "silent", "silent", "reconnect")
	})
	noGoroutinesLeft(t, "too long", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		server.Silence(100)
		k, clock := kept(t, server, c, 8)
		_, err := k.Link(patient(t))
		wantStage(t, "a server that throttles for ever", err, link.StageSilent, fault.ErrLoginRefused)
		wantPauses(t, clock, time.Second, 2*time.Second, 4*time.Second, 8*time.Second, 16*time.Second, 30*time.Second, 30*time.Second)
	})
}

// TestKeeperWaitsForTheServer: while nobody answers, the session is kept.
func TestKeeperWaitsForTheServer(t *testing.T) {
	noGoroutinesLeft(t, "a server that is away", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, _ := kept(t, server, c, 2)
		mustCut(t, mustLink(t, k))
		server.Leave(5)
		for range 2 {
			_, err := k.Link(patient(t))
			wantStage(t, "a server that is away", err, link.StageOpen, fault.ErrTransport)
		}
		if !mustLink(t, k).Resumed() {
			t.Error("the session was given up although nobody said so")
		}
		wantEvents(t, server, "key", "away", "away", "away", "away", "away", "reconnect")
	})
	noGoroutinesLeft(t, "a first address", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		server.Leave(1)
		k, clock := kept(t, server, c, 0)
		_, err := k.Link(patient(t))
		wantStage(t, "an address nobody answers at", err, link.StageOpen, fault.ErrTransport)
		wantPauses(t, clock)
		wantEvents(t, server, "away")
	})
}

// TestKeeperGivesUp has what no pause heals.
func TestKeeperGivesUp(t *testing.T) {
	noGoroutinesLeft(t, "another server", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, _ := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		server.ForgetSession()
		server.ReplaceKey(t)
		_, err := k.Link(patient(t))
		f := wantStage(t, "another server", err, link.StageLogin, fault.ErrPinMismatch)
		if f.Server == nil || f.Server.PresentedPin != [32]byte(server.Pin()) {
			t.Errorf("the pin of the other server: %+v", f.Server)
		}
	})
	noGoroutinesLeft(t, "a wrong password", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		k, err := keeper.New(keeper.Config{Link: c, Credentials: withPassword("another password")})
		if err != nil {
			t.Fatal(err)
		}
		defer k.Close()
		_, err = k.Link(patient(t))
		wantStage(t, "a wrong password", err, link.StageLogin, fault.ErrLoginRefused)
		wantEvents(t, server, "password refused")
	})
	if _, err := keeper.New(keeper.Config{}); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a keeper without credentials: %v", err)
	}
}

func TestKeeperIsClosed(t *testing.T) {
	noGoroutinesLeft(t, "during a pause", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		server.Silence(100)
		sleeping := make(chan struct{}, 1)
		k, err := keeper.New(keeper.Config{
			Link: c, Credentials: withKey(server),
			Sleep: func(ctx context.Context, _ time.Duration) error {
				sleeping <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		results := make(chan error, 1)
		go func() {
			_, err := k.Link(context.Background())
			results <- err
		}()
		<-sleeping
		// A caller with little time hears what happened so far, and the opening goes on.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = k.Link(ctx)
		if wantFault(t, "a caller without time", err, fault.ErrLocal); !errors.Is(err, context.Canceled) {
			t.Errorf("the cause is lost: %v", err)
		}
		k.Close()
		if err := <-results; !errors.Is(err, link.ErrClosed) {
			t.Errorf("a caller during the close: %v", err)
		}
		if _, err := k.Link(patient(t)); !errors.Is(err, link.ErrClosed) {
			t.Errorf("a caller after the close: %v", err)
		}
		k.Close()
	})
	noGoroutinesLeft(t, "during a login", func(t *testing.T) {
		l := peer.Listen(t, address.TLS)
		arrived, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Cut()
			_, _ = c.Read()
			close(arrived)
			_, _ = c.Read()
		}()
		server := peer.NewServer(t)
		k, _ := kept(t, server, link.Config{Endpoint: l.Endpoint, Trust: link.Trust{Pins: pinned(t, l.Endpoint, server.Pin())}}, 0)
		results := make(chan error, 1)
		go func() {
			_, err := k.Link(context.Background())
			results <- err
		}()
		<-arrived
		k.Close()
		if err := <-results; !errors.Is(err, link.ErrClosed) {
			t.Errorf("a caller during the close: %v", err)
		}
		<-done
	})
}
