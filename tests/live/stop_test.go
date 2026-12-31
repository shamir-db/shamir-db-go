package live_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

// silent is how a test passes without a check.
var silent = regexp.MustCompile(`\b(t\.Logf?\(|runtime\.GOOS)`)

// Without a server no test of this package passes: it is skipped, or fails where
// SHAMIR_LIVE_REQUIRED is set. That is asked of all of them here, so of each new one too. The
// CI job sets the variable, and wants every name that the sources have among those that passed.
//
// A test that finds that it can not run on this system, says so and returns has passed too. So
// none of them says anything but an error, and none asks for the system.
func TestNoneOfTheseGoesWithoutAServer(t *testing.T) {
	sources, err := filepath.Glob("*_test.go")
	if err != nil || len(sources) == 0 {
		t.Fatalf("the sources are %q, %v", sources, err)
	}
	for _, source := range sources {
		text, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if found := silent.Find(text); found != nil {
			t.Errorf("%s has %q: a test that does not check what it promises has to fail", source, found)
		}
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	without := func(required string, arguments ...string) string {
		command := exec.Command(program, arguments...)
		command.Env = append(os.Environ(), "SHAMIR_SERVER_BIN=", "SHAMIR_LIVE_REQUIRED="+required)
		// It ends with an error when tests fail.
		printed, _ := command.CombinedOutput()
		return string(printed)
	}
	var tests []string
	for line := range strings.Lines(without("", "-test.list=^Test")) {
		if name := strings.TrimSpace(line); strings.HasPrefix(name, "Test") && name != t.Name() {
			tests = append(tests, name)
		}
	}
	if len(tests) == 0 {
		t.Fatal("no test was found")
	}
	for required, want := range map[string]string{"": "SKIP", "1": "FAIL"} {
		printed := without(required, "-test.v", "-test.skip=^"+t.Name()+"$")
		for _, test := range tests {
			if !strings.Contains(printed, "--- "+want+": "+test+" (") {
				t.Errorf("%s: without a server and with SHAMIR_LIVE_REQUIRED=%q there is no %s of it", test, required, want)
			}
		}
	}
}

// wayToStop ends a server.
type wayToStop struct {
	stop func(own *livetest.Server) error
	// inOrder: the server has time to write down how far its journals are complete.
	inOrder bool
}

func overWaysToStop(t *testing.T, test func(t *testing.T, way wayToStop)) {
	theServer(t)
	for name, way := range map[string]wayToStop{
		"killed":   {stop: (*livetest.Server).Kill},
		"in order": {stop: (*livetest.Server).Interrupt, inOrder: true},
	} {
		t.Run(name, func(t *testing.T) { test(t, way) })
	}
}

// startOwn starts a server for this test alone.
func startOwn(t *testing.T) *livetest.Server {
	t.Helper()
	return livetest.Own(t, livetest.Standard)
}

// ended waits for the end of a server that was stopped in this way.
func ended(t *testing.T, own *livetest.Server, way wayToStop) {
	t.Helper()
	select {
	case <-own.Exited():
	case <-time.After(livetest.Patience):
		t.Fatalf("the server has not ended in %v", livetest.Patience)
	}
	if way.inOrder && !own.Log().Has("shutting down") {
		t.Errorf("the server did not hear that it has to stop, and has ended with the code %d", own.ExitCode())
	}
}

// startAgain stops the server in this way and starts it once more on the same data.
func startAgain(t *testing.T, own *livetest.Server, way wayToStop) {
	t.Helper()
	if err := way.stop(own); err != nil {
		t.Fatal(err)
	}
	ended(t, own, way)
	if err := own.Run(); err != nil {
		t.Fatal(err)
	}
	livetest.ShowLog(t, own)
}

// openOwn opens a client of a server that may not be there any more when the client closes.
func openOwn(t *testing.T, own *livetest.Server, transport string) *shamir.Client {
	t.Helper()
	client, err := shamir.Open(patient(t), own.Endpoints()[transport].String(), shamir.Password(superuser, adminPassword),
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
	ended(t, own, way)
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

	startAgain(t, own, way)
	wantRefusal(t, "the subscription", endOf(t, users), shamir.ErrConnection, shamir.NotApplied)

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

// A server is started again while a transaction is open and two loops are at work. Each of them
// hears of it, none goes on in silence, and what begins anew finds all that was committed.
func TestRestartInTheMiddleOfALoop(t *testing.T) { overWaysToStop(t, restartInTheMiddle) }

func restartInTheMiddle(t *testing.T, way wayToStop) {
	own := startOwn(t)
	// The ports of the other listeners are new each time.
	client := openOwn(t, own, "local")
	db := newDatabase(t, client, "users")
	insert := func(names ...string) query.InsertOp {
		records := make([]map[string]any, len(names))
		for i, name := range names {
			records[i] = map[string]any{"name": name}
		}
		return query.Insert("users", records...)
	}
	mustRun(t, client, db, insert("Ada", "Bo", "Cy", "Di", "Ed"))
	watch := query.Subscribe(query.Watch("users"))
	users := subscribe(t, client, db, watch)
	cursor, err := client.Cursor(patient(t), db, byName("users"), shamir.PageSize(2))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := client.Begin(patient(t), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Run(patient(t), insert("nobody")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, client, db, insert("Fay"))

	var changes, rows []string
	var noEvents, noRows error
	for event, err := range users.Events(patient(t)) {
		if noEvents = err; err != nil {
			continue
		}
		changes = append(changes, event.Change.Fields["name"].(string))
		if len(changes) > 1 {
			continue
		}
		for row, err := range cursor.Rows(patient(t)) {
			if noRows = err; err != nil {
				continue
			}
			if rows = append(rows, row.Fields["name"].(string)); len(rows) == 1 {
				startAgain(t, own, way)
			}
		}
	}
	// The rest of the page was here already.
	if want := []string{"Ada", "Bo"}; !slices.Equal(rows, want) {
		t.Errorf("the cursor has given %q, want %q", rows, want)
	}
	wantRefusal(t, "the cursor", noRows, shamir.ErrCursorNotFound, shamir.NotApplied)
	if want := []string{"Fay"}; !slices.Equal(changes, want) {
		t.Errorf("the subscription has given %q, want %q", changes, want)
	}
	wantRefusal(t, "the subscription", noEvents, shamir.ErrConnection, shamir.NotApplied)
	_, err = tx.Run(patient(t), query.From("users"))
	wantRefusal(t, "a request of the transaction", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	_, err = tx.Commit(patient(t))
	wantRefusal(t, "the commit of the transaction", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	if err := tx.Rollback(patient(t)); err != nil {
		t.Errorf("the rollback of a transaction that is gone: %v", err)
	}

	if _, err := shamir.Transact(patient(t), client, db, func(ctx context.Context, tx *shamir.Tx) error {
		_, err := tx.Run(ctx, insert("Gus"))
		return err
	}); err != nil {
		t.Errorf("another transaction: %v", err)
	}
	if cursor, err = client.Cursor(patient(t), db, byName("users"), shamir.PageSize(2)); err != nil {
		t.Fatal(err)
	}
	rows = nil
	for row, err := range cursor.Rows(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row.Fields["name"].(string))
	}
	if want := []string{"Ada", "Bo", "Cy", "Di", "Ed", "Fay", "Gus"}; !slices.Equal(rows, want) {
		t.Errorf("another cursor has given %q, want %q", rows, want)
	}
	position, known := users.Position()
	if !known {
		t.Fatal("the position of the subscription is lost")
	}
	again, err := client.Subscribe(patient(t), db, watch.FromVersion(position))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close(context.Background()) })
	changes = nil
	for event, err := range again.Events(patient(t)) {
		if !way.inOrder && errors.Is(err, shamir.ErrJournalGap) {
			// After a kill the server may take its last versions for a gap, and says so.
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if changes = append(changes, event.Change.Fields["name"].(string)); len(changes) == 2 {
			break
		}
	}
	if want := []string{"Fay", "Gus"}; !slices.Equal(changes, want) {
		t.Errorf("another subscription has given %q, want %q", changes, want)
	}
}
