package transport_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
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

// warm is one local connection before anything is counted: the pipe library of
// Windows then starts the goroutine that it keeps for ever.
var warm sync.Once

// noGoroutinesLeft runs test and checks that everything it started is gone.
func noGoroutinesLeft(t *testing.T, name string, test func(t *testing.T)) {
	t.Helper()
	warm.Do(func() {
		t.Run("warm up", func(t *testing.T) { connect(t, address.Local, channel.Options{}) })
	})
	before := runtime.NumGoroutine()
	t.Run(name, test)
	for end := time.Now().Add(patience); runtime.NumGoroutine() > before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			stacks := make([]byte, 1<<20)
			t.Fatalf("%s: %d goroutines before, %d after:\n%s", name, before, runtime.NumGoroutine(), stacks[:runtime.Stack(stacks, true)])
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
		t.Fatalf("open: %v; the listener: %v", err, (<-arrived).err)
	}
	server := <-arrived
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
