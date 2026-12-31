package transport_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// clock is a time that passes only while somebody sleeps.
type clock struct {
	mu     sync.Mutex
	now    time.Time
	slept  []time.Duration
	chance float64
}

func (c *clock) Chance() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.chance
}

// set moves the clock and says how much chance there is from now on.
func (c *clock) set(now time.Time, chance float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now, c.chance = now, chance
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
		Now: fake.Now, Sleep: fake.Sleep, Chance: fake.Chance,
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
	peer.Soon(t, "the end of the link", l.Over())
}

// wantEvents gives the server the time to note what the client did not wait for.
func wantEvents(t testing.TB, server *peer.Server, want ...string) {
	t.Helper()
	for end := time.Now().Add(patience); len(server.Events()) < len(want) && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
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
	noGoroutinesLeft(t, "a session that was idle too long", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, clock := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		server.ForgetSession()
		// The link has the real clock.
		clock.set(time.Now().Add(16*time.Minute), 0)
		if mustLink(t, k).Resumed() {
			t.Error("a new session says it is the old one")
		}
		wantEvents(t, server, "key", "reconnect refused", "key")
		wantPauses(t, clock, gap)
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
	noGoroutinesLeft(t, "for ever, before the first link", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		server.Silence(100)
		k, clock := kept(t, server, c, 8)
		_, err := k.Link(patient(t))
		wantStage(t, "a server that says nothing", err, link.StageSilent, fault.ErrLoginRefused)
		wantPauses(t, clock, time.Second, 2*time.Second)
	})
	noGoroutinesLeft(t, "for ever, after a loss", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, clock := kept(t, server, c, 8)
		mustCut(t, mustLink(t, k))
		server.Silence(100)
		_, err := k.Link(patient(t))
		wantStage(t, "a server that says nothing", err, link.StageSilent, fault.ErrLoginRefused)
		// The third try gives the session up, and logs in after the gap.
		wantPauses(t, clock, gap, time.Second, 2*time.Second, gap,
			4*time.Second, 8*time.Second, 16*time.Second, 30*time.Second, 30*time.Second)
	})
	noGoroutinesLeft(t, "all at once", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, clock := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		clock.set(clock.Now(), 0.5)
		mustLink(t, k)
		// Chance is in the first pause too; the gap is what is left of it.
		wantPauses(t, clock, gap/2, gap/2)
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
	noGoroutinesLeft(t, "another program at its address", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, _ := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		server.Babble(1)
		_, err := k.Link(patient(t))
		wantStage(t, "another program", err, link.StageOpen, fault.ErrProtocol)
		if !mustLink(t, k).Resumed() {
			t.Error("the session was given up for another program")
		}
		wantEvents(t, server, "key", "another program", "reconnect")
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
		f := wantStage(t, "another server", err, link.StageAnswered, fault.ErrPinMismatch)
		if f.Server == nil || f.Server.PresentedPin != [32]byte(server.Pin()) {
			t.Errorf("the pin of the other server: %+v", f.Server)
		}
	})
	if _, err := keeper.New(keeper.Config{}); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a keeper without credentials: %v", err)
	}
}

// refused checks one call of Link that fails with a password that was sent once, and
// returns when a new try is possible.
func refused(t testing.TB, k *keeper.Keeper, target error) time.Time {
	t.Helper()
	_, err := k.Link(patient(t))
	wantStage(t, "a refused password", err, link.StageProof, target)
	wantSpent(t, "a refused password", err, true)
	var r *keeper.RefusedError
	if !errors.As(err, &r) {
		t.Errorf("a refused password: %v", err)
		return time.Time{}
	}
	return r.Again
}

// passworded is kept with a password.
func passworded(t testing.TB, server *peer.Server, c link.Config, attempts int, password string) (*keeper.Keeper, *clock) {
	t.Helper()
	k, clock := kept(t, server, c, attempts)
	if err := k.SetCredentials(withPassword(password)); err != nil {
		t.Fatal(err)
	}
	return k, clock
}

// TestKeeperSendsAPasswordOnce: the server counts wrong passwords and locks the
// account for everybody.
func TestKeeperSendsAPasswordOnce(t *testing.T) {
	noGoroutinesLeft(t, "a wrong password", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		k, clock := passworded(t, server, c, 0, "another password")
		for range 2 {
			if again := refused(t, k, fault.ErrLoginRefused); !again.IsZero() {
				t.Errorf("a refusal ends at %v", again)
			}
		}
		clock.set(clock.Now().Add(24*time.Hour), 0)
		refused(t, k, fault.ErrLoginRefused)
		wantEvents(t, server, "password refused")
		if err := k.SetCredentials(nil); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("no credentials: %v", err)
		}
		if err := k.SetCredentials(withPassword(peer.Password)); err != nil {
			t.Fatal(err)
		}
		mustEcho(t, mustLink(t, k), "a")
		wantEvents(t, server, "password refused", "password")
	})
	// The server counts no keys, and it refuses so an account with all its sessions
	// at work.
	noGoroutinesLeft(t, "a key", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		k, _ := kept(t, server, c, 0)
		if err := k.SetCredentials(link.Key{Account: peer.Account, ID: "kid-2", Signer: server.Signer()}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			_, err := k.Link(patient(t))
			wantStage(t, "a refused key", err, link.StageProof, fault.ErrLoginRefused)
		}
		wantEvents(t, server, "key refused", "key refused")
	})
	// The refusal looks like a slow network, and there was a link before.
	noGoroutinesLeft(t, "a refusal that comes late", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		c.AnswerTimeout = 50 * time.Millisecond
		k, clock := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		server.ForgetSession()
		server.Delay(200 * time.Millisecond)
		if err := k.SetCredentials(withPassword("another password")); err != nil {
			t.Fatal(err)
		}
		if again := refused(t, k, fault.ErrTransport); !again.Equal(clock.Now().Add(6 * time.Minute)) {
			t.Errorf("a new try at %v, now it is %v", again, clock.Now())
		}
		refused(t, k, fault.ErrTransport)
		wantEvents(t, server, "key", "reconnect refused", "reconnect refused", "reconnect refused", "password refused")
	})
}

// TestKeeperSendsAPasswordOnceMore: the connection broke, and nobody knows what the
// server thought of the password.
func TestKeeperSendsAPasswordOnceMore(t *testing.T) {
	noGoroutinesLeft(t, "the server comes back", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		k, clock := passworded(t, server, c, 0, peer.Password)
		server.Drop(1)
		again := refused(t, k, fault.ErrTransport)
		if !again.Equal(clock.Now().Add(6 * time.Minute)) {
			t.Fatalf("a new try at %v, now it is %v", again, clock.Now())
		}
		clock.set(again.Add(-time.Second), 0)
		refused(t, k, fault.ErrTransport)
		wantEvents(t, server, "password dropped")
		clock.set(again, 0)
		mustEcho(t, mustLink(t, k), "a")
		wantEvents(t, server, "password dropped", "password")
	})
	noGoroutinesLeft(t, "and goes again", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		k, clock := passworded(t, server, c, 0, peer.Password)
		server.Drop(2)
		clock.set(refused(t, k, fault.ErrTransport), 0)
		if again := refused(t, k, fault.ErrTransport); !again.IsZero() {
			t.Errorf("a third try at %v", again)
		}
		clock.set(clock.Now().Add(24*time.Hour), 0)
		refused(t, k, fault.ErrTransport)
		wantEvents(t, server, "password dropped", "password dropped")
		// The same password again is a decision of the caller.
		if err := k.SetCredentials(withPassword(peer.Password)); err != nil {
			t.Fatal(err)
		}
		mustEcho(t, mustLink(t, k), "a")
	})
}

// TestKeeperTakesNewCredentials while the old ones are being refused, on the only
// try there is.
func TestKeeperTakesNewCredentials(t *testing.T) {
	noGoroutinesLeft(t, "meanwhile", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		server.Delay(100 * time.Millisecond)
		k, _ := passworded(t, server, c, 1, "another password")
		results := make(chan error, 1)
		go func() {
			_, err := k.Link(patient(t))
			results <- err
		}()
		wantEvents(t, server, "password refused")
		if err := k.SetCredentials(withPassword(peer.Password)); err != nil {
			t.Fatal(err)
		}
		if err := peer.Soon(t, "the link", results); err != nil {
			t.Errorf("a refusal of the old password for the new one: %v", err)
		}
		wantEvents(t, server, "password refused", "password")
	})
}

// heldSigner signs when the test says so.
type heldSigner struct {
	credential.Signer
	asked, release chan struct{}
}

func (s heldSigner) Sign(ctx context.Context, message []byte) ([]byte, error) {
	s.asked <- struct{}{}
	peer.Held(s.release)
	return s.Signer.Sign(ctx, message)
}

// TestKeeperClearsFormerCredentials at once, or when the login that uses them is over.
func TestKeeperClearsFormerCredentials(t *testing.T) {
	server, c := served(t, address.TLS, nil)
	k, _ := kept(t, server, c, 0)
	var cleared atomic.Int32
	former := func() { cleared.Add(1) }
	signer := heldSigner{server.Signer(), make(chan struct{}, 1), make(chan struct{})}
	if err := k.SetCredentials(link.Key{Account: peer.Account, ID: peer.KeyID, Signer: signer}, former); err != nil || cleared.Load() != 1 {
		t.Errorf("without a login %d were cleared, %v", cleared.Load(), err)
	}
	results := make(chan error, 1)
	go func() {
		_, err := k.Link(patient(t))
		results <- err
	}()
	peer.Soon(t, "the login", signer.asked)
	if err := k.SetCredentials(withPassword(peer.Password), former); err != nil || cleared.Load() != 1 {
		t.Errorf("during a login %d were cleared, %v", cleared.Load(), err)
	}
	close(signer.release)
	if err := peer.Soon(t, "the link", results); err != nil || cleared.Load() != 2 {
		t.Errorf("after the login %d were cleared, %v", cleared.Load(), err)
	}
}

// TestKeeperAfterARotation: the password was accepted, so it is sent again as soon
// as somebody has agreed to the new key of the server.
func TestKeeperAfterARotation(t *testing.T) {
	noGoroutinesLeft(t, "a new key", func(t *testing.T) {
		server, c := served(t, address.TLS, nil)
		k, _ := passworded(t, server, c, 0, peer.Password)
		old := server.Pin()
		server.Rotate(t)
		_, err := k.Link(patient(t))
		wantStage(t, "a new key", err, link.StageAccepted, fault.ErrPinMismatch)
		if err := c.Trust.Pins.Save(context.Background(), c.Endpoint.Authority(), &old, server.Pin()); err != nil {
			t.Fatal(err)
		}
		mustEcho(t, mustLink(t, k), "a")
	})
}

// TestKeeperLeavesALinkAtWork: a new link does not take the last answers from the
// old one.
func TestKeeperLeavesALinkAtWork(t *testing.T) {
	noGoroutinesLeft(t, "two links", func(t *testing.T) {
		arrived, release := make(chan struct{}, 1), make(chan struct{})
		var first uint32
		server, c := served(t, address.TLS, func(s *peer.Session, r peer.Request) error {
			switch string(r.Body) {
			case "change":
				first = r.ID
				arrived <- struct{}{}
				return nil
			case "another":
				err := s.Refuse(r.ID, "session_invalidated")
				peer.Held(release)
				return errors.Join(err, s.Reply(first, []byte("changed")))
			}
			return peer.Echo(s, r)
		})
		answer := sync.OnceFunc(func() { close(release) })
		t.Cleanup(answer)
		k, _ := kept(t, server, c, 0)
		old := mustLink(t, k)
		answers := make(chan error, 1)
		go func() {
			got, err := old.Do(context.Background(), []byte("change"))
			if err == nil && string(got) != "changed" {
				err = errors.New("another reply")
			}
			answers <- err
		}()
		peer.Soon(t, "the request of the old link", arrived)
		_, err := old.Do(patient(t), []byte("another"))
		wantOutcome(t, "the request that is refused", err, link.NotApplied, fault.ErrRefused)
		next := mustLink(t, k)
		if next == old || next.Resumed() {
			t.Error("the old link or its session came again")
		}
		mustEcho(t, next, "a")
		select {
		case err := <-answers:
			t.Errorf("the new link has ended a request of the old one: %v", err)
		default:
		}
		answer()
		if err := peer.Soon(t, "the last answer of the old link", answers); err != nil {
			t.Errorf("the last answer of the old link: %v", err)
		}
		peer.Soon(t, "the end of the old link", old.Gone())
		wantEvents(t, server, "key", "key")
	})
}

// A pause belongs to its link: the one after a loss begins without.
func TestLossDuringAPause(t *testing.T) {
	noGoroutinesLeft(t, "pause", func(t *testing.T) {
		server, c := served(t, address.Plain, func(s *peer.Session, r peer.Request) error {
			if string(r.Body) == "one too many" {
				return s.Refuse(r.ID, "rate_limited")
			}
			return cutOn(s, r)
		})
		// Nobody ends a pause here.
		paused := make(chan struct{}, 8)
		c.After = func(time.Duration) <-chan time.Time {
			paused <- struct{}{}
			return nil
		}
		k, _ := kept(t, server, c, 0)
		l := mustLink(t, k)
		ended := make(chan error, 1)
		limit := patient(t)
		go func() {
			_, err := l.Do(limit, []byte("one too many"))
			ended <- err
		}()
		peer.Soon(t, "the pause", paused)
		_, err := l.Ping(patient(t), []byte("cut"))
		wantOutcome(t, "the ping that is cut", err, link.Unknown, fault.ErrTransport)
		wantTold(t, "the request that has waited", peer.Soon(t, "the end of the request", ended), fault.ErrTransport)

		next := mustLink(t, k)
		if next == l || !next.Resumed() {
			t.Error("the session does not go on over another link")
		}
		mustEcho(t, next, "at once")
		if next.Refused(next.Rested()) != nil || len(paused) > 0 {
			t.Error("the next link has a pause of its own")
		}
	})
}

func TestKeeperIsClosed(t *testing.T) {
	noGoroutinesLeft(t, "with a link", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, _ := kept(t, server, c, 0)
		l := mustLink(t, k)
		k.Close()
		if !l.SessionOver() {
			t.Error("the session outlives the keeper")
		}
		wantEvents(t, server, "key", "logout")
	})
	noGoroutinesLeft(t, "after a loss", func(t *testing.T) {
		server, c := served(t, address.TLS, cutOn)
		k, _ := kept(t, server, c, 0)
		mustCut(t, mustLink(t, k))
		k.Close()
		wantEvents(t, server, "key")
	})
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
		peer.Soon(t, "the pause before the next try", sleeping)
		// A caller with little time hears what happened so far, and the opening goes on.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = k.Link(ctx)
		if wantFault(t, "a caller without time", err, fault.ErrLocal); !errors.Is(err, context.Canceled) {
			t.Errorf("the cause is lost: %v", err)
		}
		k.Close()
		if err := peer.Soon(t, "the answer to the caller", results); !errors.Is(err, link.ErrClosed) {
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
		peer.Soon(t, "the login", arrived)
		k.Close()
		if err := peer.Soon(t, "the answer to the caller", results); !errors.Is(err, link.ErrClosed) {
			t.Errorf("a caller during the close: %v", err)
		}
		peer.Soon(t, "the end of the listener", done)
	})
}
