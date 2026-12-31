package transport_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// patience is how long a test waits for what must happen. It passes only when
// something is broken.
const patience = 20 * time.Second

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	return ctx
}

// quiet is the number of goroutines while nothing runs but one test function. It is
// taken once, so what a test leaves is not normal for the next.
var quiet = struct {
	once  sync.Once
	count int
}{}

// noGoroutinesLeft runs test and checks that everything it started is gone, and
// before that everything the tests before it started. Only a test function itself
// may call it: a subtest has a goroutine more.
func noGoroutinesLeft(t *testing.T, name string, test func(t *testing.T)) {
	t.Helper()
	quiet.once.Do(func() {
		// One local connection first: the pipe library of Windows then starts the
		// goroutine that it keeps for ever.
		t.Run("warm up", func(t *testing.T) { connect(t, address.Local, channel.Options{}) })
		quiet.count = runtime.NumGoroutine()
		for range 50 {
			time.Sleep(time.Millisecond)
			quiet.count = min(quiet.count, runtime.NumGoroutine())
		}
	})
	wantQuiet(t, "before "+name)
	t.Run(name, test)
	wantQuiet(t, "after "+name)
}

func wantQuiet(t *testing.T, when string) {
	t.Helper()
	for end := time.Now().Add(patience); runtime.NumGoroutine() > quiet.count; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			stacks := make([]byte, 1<<20)
			t.Fatalf("%s: %d goroutines, not %d:\n%s", when, runtime.NumGoroutine(), quiet.count, stacks[:runtime.Stack(stacks, true)])
		}
	}
}

// overEveryTransport runs test for each of them and counts the goroutines.
func overEveryTransport(t *testing.T, test func(t *testing.T, kind address.Kind)) {
	t.Helper()
	for name, kind := range peer.Kinds {
		noGoroutinesLeft(t, name, func(t *testing.T) { test(t, kind) })
	}
}

// accepted is what a listener got.
type accepted struct {
	conn *peer.Conn
	err  error
}

// connect opens a channel to a new listener and returns both ends, which are
// closed with the test.
func connect(t testing.TB, kind address.Kind, o channel.Options) (channel.Channel, *peer.Conn) {
	t.Helper()
	l := peer.Listen(t, kind)
	arrived := make(chan accepted, 1)
	go func() {
		c, err := l.Accept()
		arrived <- accepted{c, err}
	}()
	client, err := channel.Open(patient(t), l.Endpoint, o)
	if err != nil {
		l.Close()
		t.Fatalf("open: %v; the listener: %v", err, peer.Soon(t, "the listener", arrived).err)
	}
	server := peer.Soon(t, "the connection at the listener", arrived)
	if server.err != nil {
		t.Fatal(server.err)
	}
	t.Cleanup(func() {
		client.Close(0)
		server.conn.Cut()
	})
	return client, server.conn
}

// wantFault checks what errors.Is and errors.As find in an error.
func wantFault(t testing.TB, what string, err, target error) *fault.Error {
	t.Helper()
	var f *fault.Error
	if !errors.As(err, &f) || !errors.Is(err, target) {
		t.Errorf("%s: got %v, want %v", what, err, target)
		return &fault.Error{}
	}
	return f
}

// tooMany is the refusal of a request beyond those that the server takes in a second.
var tooMany error = &fault.Error{Kind: fault.Refused, Code: "rate_limited"}

// pause is one of a link. It ends when the test says so.
type pause struct {
	length time.Duration
	end    chan time.Time
}

// crowded is a link to a server that has too many requests while isFull is set.
type crowded struct {
	*link.Link
	server *peer.Server
	isFull atomic.Bool
	// refused has the bodies of those that the server had no room for.
	refused chan string
	pauses  chan pause
}

// openCrowded opens a link with so many places beside that of the ping.
func openCrowded(t *testing.T, places int, handle func(*peer.Session, peer.Request) error) *crowded {
	t.Helper()
	w := &crowded{server: peer.NewServer(t), refused: make(chan string, 64), pauses: make(chan pause, 64)}
	w.server.Handle = handle
	w.server.Full = func(r peer.Request) bool {
		isFull := w.isFull.Load()
		if isFull {
			w.refused <- string(r.Body)
		}
		return isFull
	}
	l := peer.Listen(t, address.Plain)
	w.server.Serve(t, l)
	w.Link = opened(t, w.server, link.Config{
		Endpoint: l.Endpoint, Trust: link.Trust{Pins: pinned(t, l.Endpoint, w.server.Pin())}, InFlight: places + 1,
		After: func(length time.Duration) <-chan time.Time {
			one := pause{length, make(chan time.Time)}
			w.pauses <- one
			return one.end
		},
	})
	return w
}

// ask sends a request. How it ends comes later.
func (w *crowded) ask(ctx context.Context, body string) <-chan error {
	end := make(chan error, 1)
	go func() {
		got, err := w.Do(ctx, []byte(body))
		if err == nil && string(got) != body {
			err = fmt.Errorf("the reply to %q is %q", body, got)
		}
		end <- err
	}()
	return end
}

// rests waits for the next pause, which has to be this long, and gives what ends it.
func (w *crowded) rests(t *testing.T, length time.Duration) chan time.Time {
	t.Helper()
	one := peer.Soon(t, "a pause", w.pauses)
	if one.length != length {
		t.Errorf("a pause of %v, want %v", one.length, length)
	}
	return one.end
}

func wantAnswer(t *testing.T, what string, end <-chan error) {
	t.Helper()
	if err := peer.Soon(t, what, end); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

// wantTold wants that a request was not sent for this reason, and that the error has the refusal.
func wantTold(t *testing.T, what string, err, target error) {
	t.Helper()
	wantOutcome(t, what, err, link.NotApplied, target)
	var failed *link.RequestError
	if !errors.As(err, &failed) || !errors.Is(failed.Refusal, tooMany) {
		t.Errorf("%s: the refusal is not told: %v", what, err)
	}
}
