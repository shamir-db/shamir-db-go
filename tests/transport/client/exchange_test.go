package client_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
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
