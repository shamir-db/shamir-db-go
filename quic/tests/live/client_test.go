package live_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	quicgo "github.com/quic-go/quic-go"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/quic"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
	"github.com/shamir-db/shamir-db-go/value"
)

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	return ctx
}

// trusting accepts the server the first time and keeps its pin in a file.
func trusting(t *testing.T) []shamir.Option {
	t.Helper()
	dir := t.TempDir()
	// The umask of some systems lets the group write there.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return []shamir.Option{shamir.WithPinFile(filepath.Join(dir, "pins.json")), shamir.TrustNewServer()}
}

// openClient opens the public client. The test closes it.
func openClient(t *testing.T, s *server, transport shamir.Option) *shamir.Client {
	t.Helper()
	client, err := shamir.Open(patient(t), s.native.String(), shamir.Password(superuser, adminPassword), append(trusting(t), transport)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		err := client.Close(context.Background())
		select {
		case <-s.exited:
			// A server of the test that was stopped can not confirm it.
		default:
			if err != nil {
				t.Errorf("closing: %v", err)
			}
		}
	})
	return client
}

var databases atomic.Int32

// newDatabase makes a database with a repository `main` and these tables.
func newDatabase(t *testing.T, client *shamir.Client, tables ...string) string {
	t.Helper()
	db := fmt.Sprintf("go_quic_%d", databases.Add(1))
	mustRun(t, client, "default", ddl.CreateDatabase(db))
	mustRun(t, client, db, ddl.CreateRepo("main"))
	for _, table := range tables {
		mustRun(t, client, db, ddl.CreateTable(table).Repo("main"))
	}
	return db
}

func mustRun(t *testing.T, client *shamir.Client, db string, op query.Operation) *shamir.Result {
	t.Helper()
	result, err := client.Run(patient(t), db, op)
	if err != nil {
		t.Fatalf("%v: %v", op, err)
	}
	return result
}

func wantRefusal(t *testing.T, what string, err error, code shamir.Code) {
	t.Helper()
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, code) || failure.Outcome != shamir.NotApplied {
		t.Errorf("%s: got %v, want %s", what, err, code)
	}
}

// TestClientOverQUIC is the row of QUIC that TestClientOnEveryTransport of the main module can
// not have, because that module does not know this one. It has more of what goes over a
// connection: two requests at once, pushes, and a reply that is larger than the window.
func TestClientOverQUIC(t *testing.T) {
	for name, test := range map[string]func(t *testing.T, client, other *shamir.Client){
		"records": records, "transactions": transactions, "subscriptions": subscriptions, "large reply": largeReply,
	} {
		t.Run(name, func(t *testing.T) {
			s := theServer(t)
			test(t, openClient(t, s, quic.Transport()), openClient(t, s, quic.Transport()))
		})
	}
}

func records(t *testing.T, client, other *shamir.Client) {
	db := newDatabase(t, client, "users")
	ada := map[string]any{
		"name": "Ada", "age": 37, "big": uint64(math.MaxUint64), "small": int64(math.MinInt64), "score": 2.5, "whole": 5.0,
		"key": []byte{0, 1, 255}, "active": true, "tags": []any{"a", 7, false}, "home": map[string]any{"city": "Zürich"},
	}
	written := mustRun(t, client, db, query.Insert("users", ada, map[string]any{"name": "Kim", "age": 12}))
	if len(written.Rows) != 2 || written.Rows[0].ID == (value.RecordID{}) || written.Rows[0].ID == written.Rows[1].ID {
		t.Fatalf("the written records are %+v", written.Rows)
	}
	// Nothing changes on the way, but that an int is an int64.
	ada["age"], ada["tags"] = int64(37), []any{"a", int64(7), false}
	for _, reader := range []*shamir.Client{client, other} {
		read := mustRun(t, reader, db, query.From("users").OrderBy(query.Field("name").Asc()))
		if len(read.Rows) != 2 || !reflect.DeepEqual(read.Rows[0], shamir.Row{ID: written.Rows[0].ID, Fields: ada}) {
			t.Errorf("got  %+v\nwant %+v", read.Rows, ada)
		}
	}
}

func named(name string) query.Filter { return query.Field("name").Eq(name) }

func transactions(t *testing.T, client, other *shamir.Client) {
	db := newDatabase(t, client, "accounts")
	mustRun(t, client, db, query.Insert("accounts", map[string]any{"name": "Ada", "left": 100}))
	left := func(reader *shamir.Client) any {
		t.Helper()
		rows := mustRun(t, reader, db, query.From("accounts").Where(named("Ada"))).Rows
		if len(rows) != 1 {
			t.Fatalf("there are %+v", rows)
		}
		return rows[0].Fields["left"]
	}
	done, err := shamir.Transact(patient(t), client, db, func(ctx context.Context, tx *shamir.Tx) error {
		if _, err := tx.Run(ctx, query.Update("accounts", map[string]any{"left": 70}, named("Ada"))); err != nil {
			return err
		}
		// These go over the same connection, and over another one.
		if own, others := left(client), left(other); own != int64(100) || others != int64(100) {
			t.Errorf("before the commit others read %v and %v", own, others)
		}
		return nil
	})
	if err != nil || done.Status != "committed" {
		t.Fatalf("the commit is %+v, %v", done, err)
	}
	tx, err := client.Begin(patient(t), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Run(patient(t), query.Update("accounts", map[string]any{"left": 0}, named("Ada"))); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	if got := left(other); got != int64(70) {
		t.Errorf("after a commit and a rollback there is %v", got)
	}
}

// events describes so many events of a subscription.
func events(t *testing.T, s *shamir.Subscription, count int) (got []string) {
	t.Helper()
	for event, err := range s.Events(patient(t)) {
		if err != nil {
			t.Fatalf("after %q: %v", got, err)
		}
		if event.Kind == shamir.EventReady {
			got = append(got, "ready")
		} else {
			got = append(got, fmt.Sprintf("%v %v", event.Change.Kind, event.Change.Fields["name"]))
		}
		if len(got) == count {
			break
		}
	}
	return got
}

func subscriptions(t *testing.T, client, other *shamir.Client) {
	db := newDatabase(t, client, "users")
	mustRun(t, other, db, query.Insert("users", map[string]any{"name": "Kim"}))
	users, err := client.Subscribe(patient(t), db, query.Subscribe(query.Watch("users")).Initial())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := events(t, users, 2), []string{"put Kim", "ready"}; !slices.Equal(got, want) {
		t.Errorf("at first there is %q, want %q", got, want)
	}
	// The pushes come between the replies to requests of the same client.
	mustRun(t, other, db, query.Insert("users", map[string]any{"name": "Ada"}))
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Bo"}))
	mustRun(t, other, db, query.Delete("users", named("Ada")))
	if got, want := events(t, users, 3), []string{"put Ada", "put Bo", "delete <nil>"}; !slices.Equal(got, want) {
		t.Errorf("then there is %q, want %q", got, want)
	}
	if err := users.Close(patient(t)); err != nil {
		t.Error(err)
	}
}

// largeReply is three times what the server may send ahead of the reader.
func largeReply(t *testing.T, client, _ *shamir.Client) {
	db := newDatabase(t, client, "files")
	const count, size = 60, 100_000
	content := func(i int) []byte { return bytes.Repeat([]byte{byte(i), 0xff}, size/2) }
	files := make([]map[string]any, count)
	for i := range files {
		files[i] = map[string]any{"n": i, "content": content(i)}
	}
	mustRun(t, client, db, query.Insert("files", files...).Returning(query.Field("n")))
	rows := mustRun(t, client, db, query.From("files").OrderBy(query.Field("n").Asc())).Rows
	if len(rows) != count {
		t.Fatalf("read %d records", len(rows))
	}
	for i, row := range rows {
		if got, _ := row.Fields["content"].([]byte); row.Fields["n"] != int64(i) || !bytes.Equal(got, content(i)) {
			t.Fatalf("the record %d has the number %v and %d bytes", i, row.Fields["n"], len(got))
		}
	}
}

func TestWhatIsRefused(t *testing.T) {
	s := theServer(t)
	password := shamir.Password(superuser, adminPassword)
	_, err := shamir.Open(patient(t), s.native.String(), shamir.Password(superuser, "another password"), append(trusting(t), quic.Transport())...)
	wantRefusal(t, "a wrong password", err, shamir.ErrLoginRefused)
	_, err = shamir.Open(patient(t), s.native.String(), password, shamir.WithPin(shamir.Pin{1}), quic.Transport())
	wantRefusal(t, "a wrong pin", err, shamir.ErrPinMismatch)
	_, err = shamir.Open(patient(t), s.browser.String(), password, append(trusting(t), quic.Transport())...)
	wantRefusal(t, "the listener for browsers", err, shamir.ErrProtocol)
	// The right one goes through, and ends the count of the failures.
	if err := openClient(t, s, quic.Transport()).Ping(patient(t)); err != nil {
		t.Error(err)
	}
}

// A server that is stopped says so, and one that is killed says nothing. Both end what was open.
func TestServerThatStops(t *testing.T) {
	theServer(t)
	soon := native.Limits{Idle: 3 * time.Second, KeepAlive: 500 * time.Millisecond}
	ways := map[string]struct {
		stop      func(own *server) error
		transport shamir.Option
	}{
		"killed": {func(own *server) error { return own.command.Process.Kill() }, shamir.WithQUIC(soon.Dial)},
	}
	if runtime.GOOS != "windows" {
		// On Windows the server hears only Ctrl+C, which would go to every program of this
		// console, the tests too.
		ways["in order"] = struct {
			stop      func(own *server) error
			transport shamir.Option
		}{func(own *server) error { return own.command.Process.Signal(os.Interrupt) }, quic.Transport()}
	}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) {
			own := startOwn(t)
			client := openClient(t, own, way.transport)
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
			// The code of the close is known here, or the client would have waited for its own limit.
			var silent *quicgo.IdleTimeoutError
			if errors.As(last, &silent) != (name == "killed") {
				t.Errorf("the connection has ended with %v", last)
			}
			peer.Soon(t, "the end of the server", own.exited)
		})
	}
}
