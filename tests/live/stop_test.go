package live_test

import (
	"context"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// wayToStop ends a server.
type wayToStop struct {
	stop func(own *server) error
	// inOrder: the server has time to write down how far its journals are complete.
	inOrder bool
}

func overWaysToStop(t *testing.T, test func(t *testing.T, way wayToStop)) {
	theServer(t)
	ways := map[string]wayToStop{
		"killed": {stop: func(own *server) error { return own.command.Process.Kill() }},
	}
	if runtime.GOOS != "windows" {
		// On Windows the server hears only Ctrl+C, which would go to every program of this
		// console, the tests too.
		ways["in order"] = wayToStop{stop: func(own *server) error { return own.command.Process.Signal(os.Interrupt) }, inOrder: true}
	}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) { test(t, way) })
	}
}

// startOwn starts a server for this test alone.
func startOwn(t *testing.T) *server {
	t.Helper()
	own, err := start(os.Getenv(programVariable))
	if err != nil {
		t.Fatal(err)
	}
	showLog(t, own)
	t.Cleanup(own.stop)
	return own
}

// showLog shows the end of the present log when the test fails.
func showLog(t *testing.T, own *server) {
	log := own.log
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of a server of this test:\n%s", log.tail())
		}
	})
}

// openOwn opens a client of a server that may not be there any more when the client closes.
func openOwn(t *testing.T, own *server, transport string) *shamir.Client {
	t.Helper()
	client, err := shamir.Open(patient(t), own.endpoints[transport].String(), shamir.Password(superuser, adminPassword),
		shamir.WithPins(&pinMemory{}), shamir.TrustNewServer())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	return client
}

// endOf reads a subscription to its end.
func endOf(t *testing.T, s *shamir.Subscription) (last error) {
	t.Helper()
	for _, err := range s.Events(patient(t)) {
		last = err
	}
	return last
}

// A server that ends takes all with it that was open there, and nothing of that is silent.
func TestServerThatStops(t *testing.T) { overWaysToStop(t, stopWhileOpen) }

func stopWhileOpen(t *testing.T, way wayToStop) {
	own := startOwn(t)
	client := openOwn(t, own, "tls")
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Ada"}, map[string]any{"name": "Bo"}))
	users, err := client.Subscribe(patient(t), db, query.Subscribe(query.Watch("users")).Initial())
	if err != nil {
		t.Fatal(err)
	}
	if got := nextEvents(t, users, 3); got[2] != "ready" {
		t.Errorf("at first there is %q", got)
	}
	cursor, err := client.Cursor(patient(t), db, query.From("users"), shamir.PageSize(1))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := client.Begin(patient(t), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Run(patient(t), query.Insert("users", map[string]any{"name": "Kim"})); err != nil {
		t.Fatal(err)
	}

	if err := way.stop(own); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "the subscription", endOf(t, users), shamir.ErrConnection, shamir.NotApplied)
	_, err = tx.Commit(patient(t))
	wantRefusal(t, "the transaction", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	peer.Soon(t, "the end of the server", own.exited)
	// The client tries to connect as long as the context lets it.
	soon, cancel := context.WithTimeout(patient(t), time.Second)
	defer cancel()
	rows := 0
	var last error
	for _, err := range cursor.Rows(soon) {
		if last = err; err == nil {
			rows++
		}
	}
	if rows != 1 {
		t.Errorf("the cursor has given %d rows", rows)
	}
	wantRefusal(t, "the cursor", last, shamir.ErrCanceled, shamir.NotApplied)
}

// A server that is started again has the same repositories and versions, and other dictionaries
// of them. What follows a repository goes on, and nobody says that it was replaced.
func TestServerThatStartsAgain(t *testing.T) { overWaysToStop(t, goOnAfterRestart) }

func goOnAfterRestart(t *testing.T, way wayToStop) {
	own := startOwn(t)
	// The ports of the other listeners are new each time.
	client := openOwn(t, own, "local")
	db := newDatabase(t, client, "users")
	insert := func(name string) {
		t.Helper()
		mustRun(t, client, db, query.Insert("users", map[string]any{"name": name}))
	}
	history := func() receipt.Repo {
		t.Helper()
		repo := fetch[receipt.Repo](t, client, db, ddl.DescribeRepo("main"))
		if repo.LineageID == "" || repo.HistoryEpoch == nil {
			t.Fatalf("the repository does not name its history: %+v", repo)
		}
		return repo
	}
	want := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", what, got, want)
		}
	}

	insert("Ada")
	watch := query.Subscribe(query.Watch("users"))
	journal, users := client.ChangesSince(db, 0), subscribe(t, client, db, watch)
	insert("Bo")
	want("the journal", journalOf(t, journal, 2), "put Ada <nil>", "put Bo <nil>")
	want("the subscription", nextEvents(t, users, 1), "put Bo <nil>")
	before, end := history(), journal.Position()

	if err := way.stop(own); err != nil {
		t.Fatal(err)
	}
	peer.Soon(t, "the end of the server", own.exited)
	wantRefusal(t, "the subscription", endOf(t, users), shamir.ErrConnection, shamir.NotApplied)
	if err := own.run(); err != nil {
		t.Fatal(err)
	}
	showLog(t, own)

	insert("Kim")
	want("the same journal", journalOf(t, journal, 1), "put Kim <nil>")
	want("another journal", journalOf(t, client.ChangesSince(db, end), 1), "put Kim <nil>")
	want("another subscription behind the journal", nextEvents(t, subscribe(t, client, db, watch.FromVersion(end+1)), 1), "put Kim <nil>")
	position, known := users.Position()
	if !known {
		t.Error("the position of the subscription is lost")
	}
	if way.inOrder {
		// After a kill the server may take its last versions for a gap, to be on the safe side.
		want("another subscription from the position", nextEvents(t, subscribe(t, client, db, watch.FromVersion(position)), 2), "put Bo <nil>", "put Kim <nil>")
	}
	if after := history(); after.LineageID != before.LineageID || *after.HistoryEpoch != *before.HistoryEpoch {
		t.Errorf("the history was %s %d, and is %s %d", before.LineageID, *before.HistoryEpoch, after.LineageID, *after.HistoryEpoch)
	}
}
