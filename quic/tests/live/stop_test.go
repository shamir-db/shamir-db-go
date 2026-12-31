// Package live_test runs the client over QUIC against a real shamir-server, as tests/live of
// the main module does over the other transports, with the same package livetest.
package live_test

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"

	quicgo "github.com/quic-go/quic-go"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/quic"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

func TestMain(m *testing.M) { livetest.Main(m) }

// theServer is the server of all tests that do not stop it.
func theServer(t *testing.T) *livetest.Server {
	t.Helper()
	return livetest.Shared(t, livetest.QUIC)
}

// endpoint is the listener of a server for native clients over QUIC.
func endpoint(s *livetest.Server) address.Endpoint { return s.Endpoints()["quic"] }

func TestNoneOfTheseGoesWithoutAServer(t *testing.T) { livetest.NoneWithoutServer(t) }

// A server that is stopped says so, and one that is killed says nothing. Both end what was open.
func TestServerThatStops(t *testing.T) {
	theServer(t)
	soon := native.Limits{Idle: 3 * time.Second, KeepAlive: 500 * time.Millisecond}
	for name, way := range map[string]struct {
		stop      func(own *livetest.Server) error
		transport shamir.Option
	}{
		"killed":   {(*livetest.Server).Kill, shamir.WithQUIC(soon.Dial)},
		"in order": {(*livetest.Server).Interrupt, quic.Transport()},
	} {
		t.Run(name, func(t *testing.T) {
			own := livetest.Own(t, livetest.QUIC)
			client := openClient(t, own, endpoint(own), way.transport)
			db := newDatabase(t, client, "users")
			users, err := client.Subscribe(patient(t), db, query.Subscribe(query.Watch("users")).Initial())
			if err != nil {
				t.Fatal(err)
			}
			if got := events(t, users, 1); got[0] != "ready" {
				t.Errorf("at first there is %q", got)
			}
			if err := way.stop(own); err != nil {
				t.Fatal(err)
			}
			var last error
			for _, err := range users.Events(patient(t)) {
				last = err
			}
			wantRefusal(t, "the subscription", last, shamir.ErrConnection)
			// The server has said it, or the client would have waited for its own limit.
			var silent *quicgo.IdleTimeoutError
			var closed *quicgo.ApplicationError
			if name == "killed" && !errors.As(last, &silent) || name != "killed" && (!errors.As(last, &closed) || closed.ErrorCode != listen.CodeShutdown) {
				t.Errorf("the connection has ended with %v", last)
			}
			if err := own.WaitExit(); err != nil {
				t.Error(err)
			}
		})
	}
}

// A server that stops still delivers the replies that it has written, and closes the connection
// as soon as the client has acknowledged them, whether somebody has read them or not. It is the
// test a_stopping_server_delivers_the_reply_it_has_written of the Rust client.
func TestReplyOfAServerThatStops(t *testing.T) {
	own := livetest.Own(t, livetest.QUIC)
	relay := listen.NewRelay(t, endpoint(own))
	client := openClient(t, own, relay.Endpoint, quic.Transport())
	db := newDatabase(t, client, "files")
	const count, size = 4, 64 << 10
	content := bytes.Repeat([]byte("x"), size)
	files := make([]map[string]any, count)
	for i := range files {
		files[i] = map[string]any{"content": content}
	}
	mustRun(t, client, db, query.Insert("files", files...).Returning(query.Field("content")))
	// Once before: the client has the names of the fields then.
	mustRun(t, client, db, query.From("files"))

	relay.Lose(true)
	type answer struct {
		result *shamir.Result
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		result, err := client.Run(patient(t), db, query.From("files"))
		answers <- answer{result, err}
	}()
	wait := func(what string, holds func() bool) {
		t.Helper()
		for end := time.Now().Add(peer.Patience); !holds(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("waited in vain for %s", what)
			}
		}
	}
	// More than one, because a probe of the size of the path goes alone.
	wait("the reply on its way", func() bool { return relay.Lost() >= 4 })
	if err := own.Interrupt(); err != nil {
		t.Fatal(err)
	}
	wait("the word of the server that it stops", func() bool { return own.Log().Has("shutting down") })
	// The server waits 2 seconds for the client. Windows takes as long to say that nobody listens,
	// and somebody who does answers at once, so the time is short.
	wait("the end of the listeners", func() bool {
		conn, err := net.DialTimeout("tcp", own.Endpoints()["tls"].DialAddress(), 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})
	relay.Lose(false)

	got := peer.Soon(t, "the answer", answers)
	if got.err != nil {
		t.Fatalf("the reply that was on its way: %v", got.err)
	}
	if len(got.result.Rows) != count {
		t.Errorf("read %d records", len(got.result.Rows))
	}
	for _, row := range got.result.Rows {
		if read, _ := row.Fields["content"].([]byte); !bytes.Equal(read, content) {
			t.Errorf("a record has %d bytes", len(read))
		}
	}
	if err := own.WaitExit(); err != nil {
		t.Error(err)
	}
}
