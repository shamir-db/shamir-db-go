package client_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// exchanged opens an exchange with a server that handles requests like this. c may have the
// times, and the clock of both sides.
func exchanged(t *testing.T, handle func(s *peer.Session, r peer.Request) error, c exchange.Config) (*exchange.Exchange, *peer.Server) {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle, server.Now = handle, c.Now
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	pins := identity.NewMemoryStore()
	if err := pins.Save(patient(t), l.Endpoint.Authority(), nil, server.Pin()); err != nil {
		t.Fatal(err)
	}
	c.Ping = []byte("ping")
	c.Keeper.Credentials = link.Key{Account: peer.Account, ID: peer.KeyID, Signer: server.Signer()}
	c.Keeper.Link.Endpoint, c.Keeper.Link.Trust = l.Endpoint, link.Trust{Pins: pins}
	x, err := exchange.New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// With an ended context the logout has only a moment: some of the servers do not answer.
		ended, end := context.WithCancel(context.Background())
		end()
		_ = x.Close(ended)
	})
	return x, server
}

// clock stands still until the test moves it, so no test depends on the speed of the machine.
type clock struct {
	mu  sync.Mutex
	now time.Time
	// waits has everybody who sleeps.
	waits chan wait
}

// wait ends when end is closed, or with the context of the one who sleeps.
type wait struct {
	time time.Duration
	end  chan struct{}
}

func newClock() *clock { return &clock{now: time.Now(), waits: make(chan wait)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) move(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	w := wait{d, make(chan struct{})}
	select {
	case c.waits <- w:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-w.end:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sleeps waits for somebody who sleeps for this time, and lets it pass over all others who
// sleep: a ping that was answered.
func (c *clock) sleeps(t *testing.T, d time.Duration) wait {
	t.Helper()
	limit := patient(t)
	for {
		select {
		case w := <-c.waits:
			if w.time == d {
				return w
			}
		case <-limit.Done():
			t.Fatalf("nobody sleeps for %v", d)
		}
	}
}

const quiet, answer = time.Minute, 20 * time.Second

// watched is exchanged with a clock that stands still.
func watched(t *testing.T, handle func(s *peer.Session, r peer.Request) error, inFlight int) (*exchange.Exchange, *clock) {
	c := newClock()
	x, _ := exchanged(t, handle, exchange.Config{
		Quiet: quiet, Answer: answer, Now: c.Now, Sleep: c.Sleep,
		Keeper: keeper.Config{Now: c.Now, Link: link.Config{Now: c.Now, InFlight: inFlight}},
	})
	return x, c
}

// passes lets the server be quiet for so long that a ping is due.
func (c *clock) passes(t *testing.T) {
	t.Helper()
	w := c.sleeps(t, quiet)
	c.move(quiet)
	close(w.end)
}

// A server that has gone without a word is noticed by the ping that it does not answer.
func TestASilentServer(t *testing.T) {
	var isGone atomic.Bool
	reached := make(chan struct{}, 1)
	x, c := watched(t, func(s *peer.Session, r peer.Request) error {
		if string(r.Body) == "work" {
			isGone.Store(true)
			reached <- struct{}{}
		}
		if isGone.Load() {
			return nil
		}
		return s.Reply(r.ID, r.Body)
	}, 0)
	l := mustDo(t, x, "a request")
	failed := make(chan error, 1)
	go func() {
		_, err := x.Do(context.Background(), l, []byte("work"))
		failed <- err
	}()
	peer.Soon(t, "the request at the server", reached)
	c.passes(t)
	close(c.sleeps(t, answer).end)
	var cause *fault.Error
	var request *link.RequestError
	err := peer.Soon(t, "the error of the request", failed)
	if !errors.As(err, &request) || request.Outcome != link.Unknown || !errors.As(err, &cause) || cause.Code != exchange.CodeSilent {
		t.Errorf("a request to a server that is gone: %v", err)
	}
	isGone.Store(false)
	mustDo(t, x, "the next request")
}

// A connection whose places are all taken by long requests is alive: the ping has one of its
// own.
func TestAServerThatWorks(t *testing.T) {
	reached, pinged := make(chan struct{}, 1), make(chan struct{}, 4)
	x, c := watched(t, func(s *peer.Session, r peer.Request) error {
		if string(r.Body) == "work" {
			reached <- struct{}{}
			return nil
		}
		if string(r.Body) == "ping" {
			pinged <- struct{}{}
		}
		return s.Reply(r.ID, r.Body)
	}, 2)
	l, err := x.Link(patient(t))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = x.Do(context.Background(), l, []byte("work")) }()
	peer.Soon(t, "the request at the server", reached)
	for range 3 {
		c.passes(t)
		peer.Soon(t, "the ping beside the long request", pinged)
	}
	// It sleeps again, so the last ping was answered.
	c.sleeps(t, quiet)
	if err := l.Err(); err != nil {
		t.Errorf("the connection was given up: %v", err)
	}
}

// A server that has no time for the ping and sends something else is there.
func TestAServerThatSpeaks(t *testing.T) {
	speak := make(chan struct{})
	x, c := watched(t, func(s *peer.Session, r peer.Request) error {
		if string(r.Body) == "ping" {
			peer.Held(speak)
			return s.Push(1, 0, []byte("busy"))
		}
		return s.Reply(r.ID, r.Body)
	}, 0)
	l := mustDo(t, x, "a request")
	c.passes(t)
	w := c.sleeps(t, answer)
	before := l.LastRead()
	c.move(time.Second)
	close(speak)
	for limit := patient(t); l.LastRead().Equal(before); time.Sleep(time.Millisecond) {
		if limit.Err() != nil {
			t.Fatal("the push did not come")
		}
	}
	close(w.end)
	select {
	case w := <-c.waits:
		if w.time <= 0 || w.time > quiet {
			t.Errorf("the next wait is %v", w.time)
		}
	case <-patient(t).Done():
		t.Error("nobody looks after the connection any more")
	}
	if err := l.Err(); err != nil {
		t.Errorf("the connection was given up: %v", err)
	}
}

// The server hangs behind a request that may have ended the session. The connection is given up
// like any other silent one, although no other ping is due: nobody waits on it for ever.
func TestDoubtWithoutAnAnswer(t *testing.T) {
	reached := make(chan struct{}, 1)
	x, server := exchanged(t, func(s *peer.Session, r peer.Request) error {
		switch string(r.Body) {
		case "subscribe", "doubt":
			return s.Reply(r.ID, r.Body)
		case "long":
			reached <- struct{}{}
		}
		return nil
	}, exchange.Config{Quiet: -1, Answer: 20 * time.Millisecond})
	l, settle := mustSubscribe(t, x)
	queue := x.Pushes().Take(l, 1)
	settle()
	pushes, answers := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := queue.Next(context.Background())
		pushes <- err
	}()
	go func() {
		_, err := x.Do(context.Background(), l, []byte("long"))
		answers <- err
	}()
	peer.Soon(t, "the long request at the server", reached)

	reply, err := x.DoDoubting(patient(t), l, []byte("doubt"), func([]byte) bool { return true })
	if err != nil || string(reply) != "doubt" {
		t.Errorf("the request got %q, %v", reply, err)
	}
	if err := peer.Soon(t, "the end of the subscription", pushes); !errors.Is(err, fault.ErrTransport) {
		t.Errorf("the subscription ends with %v", err)
	}
	var failed *link.RequestError
	if err := peer.Soon(t, "the end of the long request", answers); !errors.As(err, &failed) || failed.Outcome != link.Unknown || !errors.Is(err, fault.ErrTransport) {
		t.Errorf("the long request ends with %v", err)
	}
	peer.Soon(t, "the end of the connection", l.Gone())
	// The session may live, and the next request finds out.
	if _, err := x.Link(patient(t)); err != nil {
		t.Error(err)
	}
	if events := server.Events(); len(events) != 2 || events[1] != "reconnect" {
		t.Errorf("the server saw %q", events)
	}
}

// The server refuses each request once, because it has too many. Nobody notices it, and each is
// carried out once, as by a server that has room.
func TestEachRequestIsRefusedOnce(t *testing.T) {
	for name, test := range map[string]struct {
		play func(d *database)
		do   func(t *testing.T, client *shamir.Client)
	}{
		"batches and new names": {func(*database) {}, func(t *testing.T, client *shamir.Client) {
			for _, op := range []query.Operation{inserted(), query.Insert("users", map[string]any{"age": 37})} {
				if _, err := client.Run(patient(t), "app", op); err != nil {
					t.Error(err)
				}
			}
			if err := client.Ping(patient(t)); err != nil {
				t.Error(err)
			}
		}},
		"a transaction": {func(d *database) { playTransactions(d) }, func(t *testing.T, client *shamir.Client) {
			tx := mustBegin(t, client)
			if _, err := tx.Run(patient(t), inserted()); err != nil {
				t.Error(err)
			}
			if _, err := tx.Commit(patient(t)); err != nil {
				t.Error(err)
			}
		}},
		"a rollback": {func(d *database) { playTransactions(d) }, func(t *testing.T, client *shamir.Client) {
			if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
				t.Error(err)
			}
		}},
		"a cursor": {func(d *database) { playCursors(d, []string{"Ada"}, []string{"Bo"}, []string{"Kim"}) }, func(t *testing.T, client *shamir.Client) {
			if names, err := readAll(patient(t), mustOpen(t, client)); names != "Ada Bo Kim " || err != nil {
				t.Errorf("read %q, %v", names, err)
			}
		}},
		"a subscription": {func(d *database) {
			playFeed(d, func(p *stream) error { return p.event(changed(41, 0, uint64(1), "Ada")) }, nil)
		}, func(t *testing.T, client *shamir.Client) {
			s := mustWatch(t, client, watchUsers())
			wantEvents(t, s, "put users 41 name=Ada")
			if err := s.Close(patient(t)); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var seen [2][]string
			for i, full := range []func(peer.Request) bool{nil, peer.Once()} {
				d := newDatabase("name")
				test.play(d)
				server, addr := serve(t, d, func(s *peer.Server) { s.Full = full })
				client := open(t, server, addr)
				test.do(t, client)
				if err := client.Close(patient(t)); err != nil {
					t.Errorf("the logout: %v", err)
				}
				seen[i] = append(d.seen(), server.Events()...)
			}
			if !slices.Equal(seen[0], seen[1]) {
				t.Errorf("with room the server saw %q, without %q", seen[0], seen[1])
			}
		})
	}
}

// A server that counts as the real one does, with refusals in place of the time that makes room:
// so many requests at once, and some more after each one refused.
func TestMoreRequestsThanTheServerTakes(t *testing.T) {
	const burst, more, callers, each = 100, 10, 40, 10
	var taken, refused atomic.Int32
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		taken.Add(1)
		return a.reply(batch(m(1, []any{})))
	}
	// Only the goroutine of the one connection counts.
	room := burst
	server, addr := serve(t, d, func(s *peer.Server) {
		s.Full = func(peer.Request) bool {
			if room == 0 {
				refused.Add(1)
				room = more
				return true
			}
			room--
			return false
		}
	})
	client := open(t, server, addr)
	errs := make(chan error, callers)
	for range callers {
		go func() {
			var err error
			for range each {
				_, failure := client.Execute(patient(t), "app", inBatch["write"])
				err = errors.Join(err, failure)
			}
			errs <- err
		}()
	}
	for range callers {
		if err := peer.Soon(t, "the end of a caller", errs); err != nil {
			t.Error(err)
		}
	}
	if got := taken.Load(); got != callers*each {
		t.Errorf("%d requests were carried out, want %d", got, callers*each)
	}
	if got := refused.Load(); got < (callers*each-burst)/more {
		t.Errorf("only %d requests were refused; the test did not exercise a full server", got)
	}
}

// wantHeld checks the error of a request whose context has ended while the server had no room.
func wantHeld(t *testing.T, what string, err error) *shamir.Error {
	t.Helper()
	failure := wantError(t, what, err, shamir.ErrCanceled, shamir.NotApplied)
	if failure.Code != shamir.ErrCanceled || !errors.Is(err, shamir.ErrRateLimited) || !errors.Is(err, context.DeadlineExceeded) ||
		!failure.Retryable || failure.Fault != nil || !strings.Contains(failure.Message, "more requests of this session than it takes in a second") {
		t.Errorf("%s: %#v", what, failure)
	}
	return failure
}

// The context ends while the server has no room. The request was not carried out, the error says
// why it has waited, and nothing is lost with it.
func TestNoRoomUntilTheContextEnds(t *testing.T) {
	var isFull atomic.Bool
	var refused atomic.Int32
	d := newDatabase("name")
	playTransactions(d)
	server, addr := serve(t, d, func(s *peer.Server) {
		s.Full = func(peer.Request) bool {
			if isFull.Load() {
				refused.Add(1)
				return true
			}
			return false
		}
	})
	// They are for other refusals, and change nothing here.
	client := open(t, server, addr, shamir.WithLimits(shamir.Limits{Retries: 5}))
	tx := mustBegin(t, client)
	if _, err := tx.Run(patient(t), inserted()); err != nil {
		t.Fatal(err)
	}
	isFull.Store(true)
	// The question for the new name is asked, and goes on without its callers.
	for limit := patient(t); ; {
		soon, cancel := context.WithTimeout(limit, 150*time.Millisecond)
		_, err := client.Run(soon, "app", query.Insert("users", map[string]any{"age": 37}))
		cancel()
		if errors.Is(err, shamir.ErrRateLimited) || limit.Err() != nil {
			wantHeld(t, "a write with a new name", err)
			break
		}
	}

	// It is all that the server is asked, so each of its refusals begins a pause twice as long as
	// the one before. What comes in the fourth one, of 800 milliseconds, is not sent, and the
	// transaction stays as it is.
	for limit := patient(t); refused.Load() < 4; time.Sleep(time.Millisecond) {
		if limit.Err() != nil {
			t.Fatal("nobody asks the server any more")
		}
	}
	wantWaiting(t, "link.(*Link).refuse.func1", 1)
	for _, step := range []struct {
		what string
		do   func(ctx context.Context) error
	}{
		{"a write", func(ctx context.Context) error {
			_, err := client.Run(ctx, "app", inserted())
			return err
		}},
		{"a batch of the transaction", func(ctx context.Context) error {
			_, err := tx.Run(ctx, inserted())
			return err
		}},
		{"the commit", func(ctx context.Context) error {
			_, err := tx.Commit(ctx)
			return err
		}},
	} {
		soon, cancel := context.WithTimeout(patient(t), 100*time.Millisecond)
		wantHeld(t, step.what, step.do(soon))
		cancel()
	}

	isFull.Store(false)
	if _, err := tx.Commit(patient(t)); err != nil {
		t.Errorf("the commit once there is room: %v", err)
	}
	seen := map[string]int{}
	for _, event := range d.seen() {
		seen[event]++
	}
	if seen["batch in 1"] != 1 || seen["commit 1"] != 1 {
		t.Errorf("the server saw %q", d.seen())
	}
}

// The question for the names was refused, and it is asked again when the context ends: that is why
// the request has taken so long.
func TestTheReasonBehindTheNames(t *testing.T) {
	var asks atomic.Int32
	d := newDatabase("name")
	reached, release := make(chan struct{}, 1), make(chan struct{})
	d.before = func(*asked, string) error {
		reached <- struct{}{}
		peer.Held(release)
		return nil
	}
	server, addr := serve(t, d, func(s *peer.Server) { s.Full = func(peer.Request) bool { return asks.Add(1) == 1 } })
	client := open(t, server, addr)
	defer close(release)
	ctx, cancel := context.WithCancel(patient(t))
	failed := make(chan error, 1)
	go func() {
		_, err := client.Execute(ctx, "app", inBatch["write"])
		failed <- err
	}()
	peer.Soon(t, "the question for the names", reached)
	cancel()
	err := peer.Soon(t, "the end of the call", failed)
	if failure := wantError(t, "a write that waits for its names", err, shamir.ErrCanceled, shamir.NotApplied); !failure.Retryable || !errors.Is(err, shamir.ErrRateLimited) {
		t.Errorf("the error does not say why it has waited: %v", err)
	}
}

// paused is exchanged with pauses that end when the test says so.
func paused(t *testing.T, inFlight int, handle func(s *peer.Session, r peer.Request) error) (*exchange.Exchange, *link.Link, <-chan chan time.Time) {
	t.Helper()
	// Nobody may wait for the test in the end.
	pauses := make(chan chan time.Time, 64)
	x, _ := exchanged(t, handle, exchange.Config{Keeper: keeper.Config{Link: link.Config{
		InFlight: inFlight,
		After: func(time.Duration) <-chan time.Time {
			end := make(chan time.Time)
			pauses <- end
			return end
		},
	}}})
	l, err := x.Link(patient(t))
	if err != nil {
		t.Fatal(err)
	}
	return x, l, pauses
}

// Those that the server had no room for go first after the pause, although others have a place
// too and wait for the same moment.
func TestTheRefusedGoFirst(t *testing.T) {
	seen := make(chan string, 4)
	var held []uint32
	passed := 0
	x, l, pauses := paused(t, 0, func(s *peer.Session, r peer.Request) error {
		body := string(r.Body)
		switch {
		case body == "ping":
			return s.Reply(r.ID, r.Body)
		case body == "refused" && len(held) < 2:
			if held = append(held, r.ID); len(held) < 2 {
				return nil
			}
			return errors.Join(s.Refuse(held[0], "rate_limited"), s.Refuse(held[1], "rate_limited"))
		}
		seen <- body
		if passed++; passed == 4 {
			held, passed = nil, 0
		}
		return s.Reply(r.ID, r.Body)
	})
	for range 20 {
		ended := make(chan error, 4)
		ask := func(body string) {
			go func() {
				_, err := x.Do(patient(t), l, []byte(body))
				ended <- err
			}()
		}
		ask("refused")
		ask("refused")
		end := peer.Soon(t, "a pause", pauses)
		// Its answer comes behind both refusals.
		if _, err := l.Ping(patient(t), []byte("ping")); err != nil {
			t.Fatal(err)
		}
		ask("new")
		ask("new")
		wantWaiting(t, "link.(*Link).do", 4)
		close(end)
		var got []string
		for range 4 {
			if err := peer.Soon(t, "an answer", ended); err != nil {
				t.Fatal(err)
			}
			got = append(got, peer.Soon(t, "a request at the server", seen))
		}
		if !slices.Equal(got, []string{"refused", "refused", "new", "new"}) {
			t.Fatalf("after the pause the server saw %q", got)
		}
	}
	if more := len(pauses); more > 0 {
		t.Errorf("there were %d pauses more", more)
	}
}

// A request that has waited through a pause says so, although that is over when its context ends.
// One that came after the pause has another reason.
func TestTheReasonAfterAPause(t *testing.T) {
	reached := make(chan struct{}, 1)
	wasRefused := false
	x, l, pauses := paused(t, 2, func(s *peer.Session, r peer.Request) error {
		if !wasRefused {
			wasRefused = true
			return s.Refuse(r.ID, "rate_limited")
		}
		// It keeps the only place.
		reached <- struct{}{}
		return nil
	})
	ask := func(waiting int) (cancel context.CancelFunc, ended <-chan error) {
		ctx, cancel := context.WithCancel(patient(t))
		end := make(chan error, 1)
		go func() {
			_, err := x.Do(ctx, l, []byte("work"))
			end <- err
		}()
		wantWaiting(t, "link.(*Link).do", waiting)
		return cancel, end
	}
	cancelFirst, _ := ask(1)
	defer cancelFirst()
	end := peer.Soon(t, "a pause", pauses)
	cancelBefore, before := ask(2)
	wantWaiting(t, "link.(*Link).do", 2, true)
	close(end)
	peer.Soon(t, "the first one once more", reached)
	cancelAfter, after := ask(3)
	cancelBefore()
	cancelAfter()
	for _, test := range []struct {
		what   string
		ended  <-chan error
		isTold bool
	}{{"one that was there before", before, true}, {"one that came later", after, false}} {
		err := peer.Soon(t, test.what, test.ended)
		var failed *link.RequestError
		if !errors.Is(err, context.Canceled) || !errors.As(err, &failed) || failed.Outcome != link.NotApplied || (failed.Refusal != nil) != test.isTold {
			t.Errorf("%s ends with %v", test.what, err)
		}
	}
}

func TestJournalCommitTimeBeyondMaxInt64Nanoseconds(t *testing.T) {
	const timestampNS = uint64(9_223_372_036_854_775_809)
	want := time.Unix(9_223_372_036, 854_775_809).UTC()
	d := newDatabase("name")
	commit := m(0, "main", 1, 1, 2, 101, 3, m(2, 9), 4, timestampNS, 5, []any{})
	playJournal(d, map[uint64]any{0: m(0, 0, 1, []any{commit}, 3, 40)})
	client, _ := start(t, d)
	for got, err := range client.ChangesSince("app", 0).Commits(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		if !got.Time.Equal(want) || got.Time.Location() != time.UTC {
			t.Errorf("commit time is %v (%v), want %v (UTC)", got.Time, got.Time.Location(), want)
		}
		return
	}
	t.Fatal("journal did not yield its commit")
}
