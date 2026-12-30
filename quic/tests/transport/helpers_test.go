// Package transport_test runs the client over QUIC against a server within the test. The
// server is that of the main module, its QUIC is package listen.
package transport_test

import (
	"context"
	"crypto/tls"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), peer.Patience)
	t.Cleanup(cancel)
	return ctx
}

// overQUIC gives the main module the dialer without its public option.
func overQUIC(l native.Limits) channel.Options {
	return channel.Options{QUIC: func(ctx context.Context, address string, config *tls.Config) (channel.QUICConn, error) {
		conn, err := l.Dial(ctx, address, config)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}}
}

// quiet is the number of goroutines while nothing runs but one test function.
var quiet = struct {
	once  sync.Once
	count int
}{}

// noGoroutinesLeft runs test and checks that everything it started is gone. Only a test
// function itself may call it: a subtest has a goroutine more.
func noGoroutinesLeft(t *testing.T, name string, test func(t *testing.T)) {
	t.Helper()
	quiet.once.Do(func() {
		quiet.count = runtime.NumGoroutine()
		for range 50 {
			time.Sleep(time.Millisecond)
			quiet.count = min(quiet.count, runtime.NumGoroutine())
		}
	})
	t.Run(name, test)
	for end := time.Now().Add(peer.Patience); runtime.NumGoroutine() > quiet.count; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			stacks := make([]byte, 1<<20)
			t.Fatalf("after %s: %d goroutines, not %d:\n%s", name, runtime.NumGoroutine(), quiet.count, stacks[:runtime.Stack(stacks, true)])
		}
	}
}

// opened opens a channel that is closed with the test.
func opened(t testing.TB, endpoint address.Endpoint, l native.Limits) channel.Channel {
	t.Helper()
	client, err := channel.Open(patient(t), endpoint, overQUIC(l))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(0) })
	return client
}

// connect opens a channel and gives both ends of it, which are closed with the test. The
// client has sent one frame already: before that the server does not see the stream.
func connect(t testing.TB, l native.Limits, o listen.Options) (channel.Channel, *peer.Conn) {
	t.Helper()
	listener := listen.QUIC(t, o)
	type accepted struct {
		conn *peer.Conn
		err  error
	}
	arrived := make(chan accepted, 1)
	go func() {
		c, err := listener.Accept()
		arrived <- accepted{c, err}
	}()
	client, err := channel.Open(patient(t), listener.Endpoint, overQUIC(l))
	if err != nil {
		listener.Close()
		t.Fatalf("open: %v; the listener: %v", err, peer.Soon(t, "the listener", arrived).err)
	}
	t.Cleanup(func() { client.Close(0) })
	server := peer.Soon(t, "the connection at the listener", arrived)
	if server.err != nil {
		t.Fatal(server.err)
	}
	t.Cleanup(server.conn.Cut)
	if err := client.Write(patient(t), []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if got, err := server.conn.Read(); err != nil || string(got) != "hello" {
		t.Fatalf("the first frame of the client: %q, %v", got, err)
	}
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
