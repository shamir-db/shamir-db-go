package live_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

func TestNoneOfTheseGoesWithoutAServer(t *testing.T) { livetest.NoneWithoutServer(t) }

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
	if err := own.WaitExit(); err != nil {
		t.Fatal(err)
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

// Two hundred concurrent operations run in each relay-cut wave. One cut gates request bytes
// before the server; the other gates server replies until a second client sees a known write.
// Successful writes are stored once and writes refused as NotApplied are absent.
func TestManyOperationsAcrossRelayCutsAndClose(t *testing.T) {
	own := startOwn(t)
	setup := openOwn(t, own, "local")
	db := newDatabase(t, setup, "users")
	if err := setup.Close(patient(t)); err != nil {
		t.Fatal(err)
	}

	baseline := clientGoroutineStacks()
	t.Cleanup(func() { wantNoClientGoroutines(t, baseline) })
	relay := newRelay(t, own.Endpoints()["local"])
	client, err := shamir.Open(patient(t), relay.endpoint.String(), shamir.Password(superuser, adminPassword),
		shamir.WithPins(&pinMemory{}), shamir.TrustNewServer())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		if err := client.Close(ctx); err != nil {
			t.Errorf("cleanup Close: %v", err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*patience)
	defer cancel()
	const controlMarker = "control-write"
	if _, err := client.Run(ctx, db, query.Insert("users", map[string]any{"name": controlMarker})); err != nil {
		t.Fatalf("write before relay cuts: %v", err)
	}
	const transactionMarker = "control-transaction"
	tx, err := client.Begin(ctx, db)
	if err != nil {
		t.Fatalf("begin before relay cuts: %v", err)
	}
	if _, err := tx.Run(ctx, query.Insert("users", map[string]any{"name": transactionMarker})); err != nil {
		t.Fatalf("transaction write before relay cuts: %v", err)
	}
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit before relay cuts: %v", err)
	}
	cursor, err := client.Cursor(ctx, db, query.From("users"), shamir.PageSize(1))
	if err != nil {
		t.Fatalf("cursor before relay cuts: %v", err)
	}
	cursorRead := false
	for _, err := range cursor.Rows(ctx) {
		if err != nil {
			t.Fatalf("read before relay cuts: %v", err)
		}
		cursorRead = true
		break
	}
	if !cursorRead {
		t.Fatal("cursor before relay cuts returned no row")
	}
	subscription, err := client.Subscribe(ctx, db, query.Subscribe(query.Watch("users")))
	if err != nil {
		t.Fatalf("subscribe before relay cuts: %v", err)
	}
	if err := subscription.Close(ctx); err != nil {
		t.Fatalf("close subscription before relay cuts: %v", err)
	}

	const callers, cuts = 200, 2
	type outcome struct {
		kind   int
		marker string
		err    error
	}
	results := make(chan outcome, callers*cuts)
	ready := make(chan struct{}, callers)
	waveStart := make([]chan struct{}, cuts)
	for wave := range waveStart {
		waveStart[wave] = make(chan struct{})
	}
	const responseMarker = "response-gated-known-insert"
	const successMarker = "successful-write-during-wave"
	const recoveredMarker = "write-after-the-second-cut"
	observer := openOwn(t, own, "local")
	watch, err := observer.Subscribe(ctx, db, query.Subscribe(query.Watch("users")).Initial())
	if err != nil {
		t.Fatalf("subscribe observer: %v", err)
	}
	watchReady := make(chan struct{})
	markerSeen := make(chan struct{}, 1)
	watchErr := make(chan error, 1)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for event, err := range watch.Events(ctx) {
			if err != nil {
				watchErr <- err
				return
			}
			if event.Kind == shamir.EventReady {
				close(watchReady)
				continue
			}
			if name, ok := event.Change.Fields["name"].(string); ok && name == responseMarker {
				markerSeen <- struct{}{}
				return
			}
		}
	}()
	select {
	case <-watchReady:
	case err := <-watchErr:
		t.Fatalf("observer subscription: %v", err)
	case <-ctx.Done():
		t.Fatalf("observer subscription did not become ready: %v", ctx.Err())
	}

	waveTriggered := make(chan struct{}, callers)
	successResult := make(chan error, 1)
	requestWave0 := make(chan struct{})
	var work sync.WaitGroup
	for i := range callers {
		i := i
		work.Go(func() {
			ready <- struct{}{}
			for wave := range cuts {
				select {
				case <-waveStart[wave]:
				case <-ctx.Done():
					return
				}
				if wave == 0 && i == 0 {
					_, err := client.Run(ctx, db, query.Insert("users", map[string]any{"name": successMarker}))
					results <- outcome{kind: 0, marker: successMarker, err: err}
					successResult <- err
					continue
				}
				if wave == 0 {
					select {
					case <-requestWave0:
					case <-ctx.Done():
						return
					}
				}
				if wave == 1 {
					waveTriggered <- struct{}{}
				}
				kind := i % 4
				marker := ""
				var err error
				switch kind {
				case 0:
					marker = fmt.Sprintf("write-%d-%d", wave, i)
					_, err = client.Run(ctx, db, query.Insert("users", map[string]any{"name": marker}))
				case 1:
					marker = fmt.Sprintf("transaction-%d-%d", wave, i)
					var tx *shamir.Tx
					tx, err = client.Begin(ctx, db)
					if err == nil {
						if _, err = tx.Run(ctx, query.Insert("users", map[string]any{"name": marker})); err == nil {
							_, err = tx.Commit(ctx)
						} else {
							_ = tx.Rollback(ctx)
						}
					}
				case 2:
					cursor, openErr := client.Cursor(ctx, db, query.From("users"), shamir.PageSize(1))
					err = openErr
					if cursor != nil {
						for _, rowErr := range cursor.Rows(ctx) {
							err = errors.Join(err, rowErr)
							break
						}
						err = errors.Join(err, cursor.Close(ctx))
					}
				case 3:
					subscription, subErr := client.Subscribe(ctx, db, query.Subscribe(query.Watch("users")))
					err = subErr
					if subscription != nil {
						err = errors.Join(err, subscription.Close(ctx))
					}
				}
				results <- outcome{kind: kind, marker: marker, err: err}
			}
		})
	}
	t.Cleanup(func() { waitForGroup(t, "stress operations", &work, patience) })
	for range callers {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatalf("only %d of %d stress workers started before deadline: %v", len(ready), callers, ctx.Err())
		}
	}

	got := make([]outcome, 0, callers*cuts)
	close(waveStart[0])
	select {
	case err := <-successResult:
		if err != nil {
			t.Fatalf("the first relayed write did not succeed: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("the relayed success marker did not finish before wave 1: %v", ctx.Err())
	}
	hit, release := relay.holdTraffic()
	close(requestWave0)
	select {
	case <-hit:
	case <-ctx.Done():
		release()
		t.Fatalf("no workload request reached the request gate for cut 1: %v", ctx.Err())
	}
	if cut := relay.cut(); cut == 0 {
		release()
		t.Fatal("relay cut 1 found no connected workload link")
	}
	release()
	if err := pingUntilConnected(ctx, client); err != nil {
		t.Fatalf("client did not recover after relay cut 1: %v", err)
	}
	for range callers {
		select {
		case result := <-results:
			got = append(got, result)
		case <-ctx.Done():
			t.Fatalf("received %d of %d first-wave outcomes before response gating: %v", len(got), callers, ctx.Err())
		}
	}

	// The dedicated success marker is the first workload write, run on the relay before the
	// request gate. All other first-wave callers start only after its success has been signaled.
	// It also warms the relay for the response-gated insert below.
	hit, release = relay.holdResponses()
	markerResult := make(chan error, 1)
	go func() {
		_, err := client.Run(ctx, db, query.Insert("users", map[string]any{"name": responseMarker}))
		markerResult <- err
	}()
	select {
	case <-hit:
	case <-ctx.Done():
		release()
		t.Fatalf("the known insert did not reach the response gate: %v", ctx.Err())
	}
	select {
	case <-markerSeen:
	case err := <-watchErr:
		release()
		t.Fatalf("observer did not see %q: %v", responseMarker, err)
	case <-ctx.Done():
		release()
		t.Fatalf("observer did not see %q before the response-gated cut: %v", responseMarker, ctx.Err())
	}
	close(waveStart[1])
	for range callers {
		select {
		case <-waveTriggered:
		case <-ctx.Done():
			release()
			t.Fatalf("only %d of %d second-wave callers were triggered: %v", len(waveTriggered), callers, ctx.Err())
		}
	}
	if cut := relay.cut(); cut == 0 {
		release()
		t.Fatal("relay cut 2 found no connected workload link")
	}
	release()
	if err := pingUntilConnected(ctx, client); err != nil {
		t.Fatalf("client did not recover after relay cut 2: %v", err)
	}
	if _, err := client.Run(ctx, db, query.Insert("users", map[string]any{"name": recoveredMarker})); err != nil {
		t.Errorf("a write after the second cut did not succeed: %v", err)
	}
	var responseErr error
	select {
	case responseErr = <-markerResult:
	case <-ctx.Done():
		t.Fatalf("the response-gated insert did not return after the cut: %v", ctx.Err())
	}
	var responseFailure *shamir.Error
	if !errors.As(responseErr, &responseFailure) || responseFailure.Outcome != shamir.OutcomeUnknown {
		t.Errorf("the known insert returned %v, want OutcomeUnknown", responseErr)
	}
	for range callers {
		select {
		case result := <-results:
			got = append(got, result)
		case <-ctx.Done():
			t.Fatalf("received %d of %d total operation outcomes before deadline: %v", len(got), callers*cuts, ctx.Err())
		}
	}
	if err := watch.Close(ctx); err != nil {
		t.Errorf("close observer subscription: %v", err)
	}
	if err := observer.Close(ctx); err != nil {
		t.Errorf("close observer client: %v", err)
	}
	select {
	case <-watchDone:
	case <-ctx.Done():
		t.Errorf("observer subscription goroutine did not finish: %v", ctx.Err())
	}

	if len(got) != callers*cuts {
		t.Fatalf("got %d operation outcomes, want %d", len(got), callers*cuts)
	}
	if !waitForGroup(t, "stress operations", &work, patience) {
		t.Fatal("stress operations did not finish")
	}
	var kinds [4]int
	for _, result := range got {
		kinds[result.kind]++
	}
	for kind, count := range kinds {
		if count != callers*cuts/len(kinds) {
			t.Errorf("operation kind %d ran %d times, want %d", kind, count, callers*cuts/len(kinds))
		}
	}

	if err := pingUntilConnected(ctx, client); err != nil {
		t.Fatalf("the client did not recover after the last cut: %v", err)
	}
	if err := client.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}

	verify := openOwn(t, own, "local")
	verifyCtx, verifyCancel := context.WithTimeout(context.Background(), patience)
	rowsResult, err := verify.Run(verifyCtx, db, query.From("users"))
	verifyCancel()
	if err != nil {
		t.Fatalf("read persisted rows: %v", err)
	}
	if len(rowsResult.Corrupt) != 0 || len(rowsResult.Unread) != 0 || rowsResult.Page != nil && rowsResult.Page.HasNext {
		t.Fatalf("persistence verification was incomplete: %d corrupt records, unread %q, page %v", len(rowsResult.Corrupt), rowsResult.Unread, rowsResult.Page)
	}
	rows := rowsResult.Rows
	verifyCloseCtx, verifyCloseCancel := context.WithTimeout(context.Background(), patience)
	if err := verify.Close(verifyCloseCtx); err != nil {
		t.Errorf("the verifier closes: %v", err)
	}
	verifyCloseCancel()
	controlWrites, controlTransactions := 0, 0
	for _, row := range rows {
		name, ok := row.Fields["name"].(string)
		if !ok {
			continue
		}
		switch name {
		case controlMarker:
			controlWrites++
		case transactionMarker:
			controlTransactions++
		}
	}
	if controlWrites != 1 {
		t.Errorf("control write before cuts is stored %d times, want once", controlWrites)
	}
	if controlTransactions != 1 {
		t.Errorf("control transaction before cuts is stored %d times, want once", controlTransactions)
	}
	_ = relay.listener.Close()
	relay.cut()
	waitForRelayDrain(t, relay)
	waitForGroup(t, "relay", &relay.work, patience)
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		if name, ok := row.Fields["name"].(string); ok {
			counts[name]++
		}
	}
	for _, result := range got {
		if result.marker == "" {
			continue
		}
		count := counts[result.marker]
		if result.err == nil {
			if count != 1 {
				t.Errorf("successful write %q is stored %d times, want once", result.marker, count)
			}
			continue
		}
		var failure *shamir.Error
		if !errors.As(result.err, &failure) {
			if count > 1 {
				t.Errorf("write %q with unknown error is stored %d times", result.marker, count)
			}
			continue
		}
		switch failure.Outcome {
		case shamir.NotApplied:
			if count != 0 {
				t.Errorf("NotApplied write %q is stored %d times, want absent", result.marker, count)
			}
		case shamir.OutcomeUnknown:
			if count > 1 {
				t.Errorf("write %q with unknown outcome is stored %d times", result.marker, count)
			}
		case shamir.Applied:
			if count != 1 {
				t.Errorf("Applied write %q is stored %d times, want once", result.marker, count)
			}
		default:
			if count > 1 {
				t.Errorf("write %q with unknown outcome is stored %d times", result.marker, count)
			}
		}
	}
	if counts[recoveredMarker] != 1 {
		t.Errorf("write after the second cut is stored %d times, want once", counts[recoveredMarker])
	}
	if counts[responseMarker] != 1 {
		t.Errorf("response-gated insert is stored %d times, want once", counts[responseMarker])
	}
	if counts[successMarker] != 1 {
		t.Errorf("successful relayed write is stored %d times, want once", counts[successMarker])
	}
	wantNoClientGoroutines(t, baseline)
}

func pingUntilConnected(ctx context.Context, client *shamir.Client) error {
	var last error
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if err := client.Ping(ctx); err == nil {
			return nil
		} else {
			last = err
			if !errors.Is(err, shamir.ErrConnection) {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("ping recovery ended after %v: %w", last, ctx.Err())
		case <-ticker.C:
		}
	}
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
	log := fetch[receipt.Log](t, client, db, admin.ReadLog())

	startAgain(t, own, way)
	wantRefusal(t, "the subscription", endOf(t, users), shamir.ErrConnection, shamir.NotApplied)

	// The lines from before are gone with the memory of the server, and the reader hears of it.
	again := fetch[receipt.Log](t, client, db, admin.ReadLog().After(log.Continuation))
	if !again.Restarted || len(again.Lines) == 0 || log.RingID == nil || again.RingID == nil || *again.RingID == *log.RingID {
		t.Errorf("the log goes on with %+v", again)
	}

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
