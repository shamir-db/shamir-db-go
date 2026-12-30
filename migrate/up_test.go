package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migrate"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
	"github.com/shamir-db/shamir-db-go/value"
)

// Numbers of wire-dictionary.json.
const (
	opMigration = 80
	askStatus   = 0
	askPlan     = 1
	askApply    = 2

	recordApplied = 5
	recordPlan    = 6
	recordStatus  = 7

	faultUnique        = 7
	faultConflict      = 15
	faultExists        = 43
	faultInProgress    = 60
	faultInDoubt       = 61
	faultChecksum      = 62
	faultGap           = 63
	faultPredecessor   = 64
	faultReadReplica   = 65
	faultPostcondition = 67
	faultOtherIdentity = 68

	stateInProgress = 0
	stateInDoubt    = 1
	stateOther      = 8

	checksumValid      = 0
	checksumNotChecked = 4
)

var (
	users    = migration.New("users", 1, "the accounts", ddl.CreateTable("users"))
	orders   = migration.New("orders", 2, "", ddl.CreateTable("orders"))
	invoices = migration.New("invoices", 3, "", ddl.CreateTable("invoices"))
	all      = migrate.NewSet(users, orders, invoices)
)

var errCut = errors.New("the test cuts the connection")

// often is a pause that a test need not wait for.
var often = shamir.WaitEvery(time.Millisecond)

// entry is a migration in the journal.
type entry struct {
	id      string
	ordinal uint64
	sum     []byte
}

func entryOf(m migration.Migration, id string, ordinal uint64) entry {
	sum, err := m.Checksum()
	if err != nil {
		panic(err)
	}
	return entry{id, ordinal, sum[:]}
}

var hasUsers, hasOrders = entryOf(users, "users", 1), entryOf(orders, "orders", 2)

// ledger plays the journal of one database as the server keeps it (shamir-db,
// execute/admin_db/schema_migration): each run takes a number, and the journal has a
// migration only when it ended.
type ledger struct {
	mu       sync.Mutex
	identity value.RecordID
	applied  []entry
	fence    uint64
	// flight is a migration that has begun and not ended. With live its runner is at work.
	flight *entry
	status string
	live   bool
	// run, if it is set, takes the place of a run: it has the ledger to itself and gives the
	// reply, or nil for an ordinary run.
	run func(e entry) (any, error)
	// told hears of each question before it is answered.
	told func(event string)

	events []string
}

func newLedger(applied ...entry) *ledger {
	l := &ledger{identity: value.RecordID{1: 9}, applied: applied}
	if len(applied) > 0 {
		l.fence = uint64(2 * len(applied))
	}
	return l
}

// numbers is a checksum as the wire has it.
func numbers(sum []byte) any {
	list := make([]any, len(sum))
	for i, b := range sum {
		list[i] = uint64(b)
	}
	return list
}

func sumOf(v any) []byte {
	list, _ := v.([]any)
	sum := make([]byte, len(list))
	for i, item := range list {
		number, _ := item.(uint64)
		sum[i] = byte(number)
	}
	return sum
}

func (l *ledger) answer(a *peer.Asked) (any, error) {
	number, op := a.Operation()
	if number != opMigration {
		return nil, fmt.Errorf("the server of the test does not know the operation %d", number)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	target := func(request any) bool { return peer.Member(request, 1, 0) == any(l.identity.String()) }
	if request := peer.Member(op, askStatus); request != nil {
		l.note("status")
		return l.statusOf(target(request)), nil
	}
	if request := peer.Member(op, askPlan); request != nil {
		l.note("plan")
		first := request
		list, _ := peer.Member(request, 3).([]any)
		if first = list[0]; !target(request) {
			return peer.Refusal(faultOtherIdentity), nil
		}
		return peer.Batch(peer.Tree(recordPlan, peer.Tree(0, 1, 1, peer.Member(first, 0), 2, peer.Member(first, 3), 3, peer.Member(request, 2), 4, []any{}))), nil
	}
	request := peer.Member(op, askApply)
	id, _ := peer.Member(request, 4, 0, 0).(string)
	ordinal, _ := peer.Member(request, 4, 0, 1).(uint64)
	fence, _ := peer.Member(request, 3).(uint64)
	l.note(fmt.Sprintf("apply %s with %d", id, fence))
	if !target(request) {
		return peer.Refusal(faultOtherIdentity), nil
	}
	head, _ := peer.Member(request, 2, 1).(uint64)
	return l.apply(entry{id, ordinal, sumOf(peer.Member(request, 4, 3))}, head, fence)
}

func (l *ledger) note(event string) {
	l.events = append(l.events, event)
	if l.told != nil {
		l.told(event)
	}
}

func (l *ledger) apply(e entry, head, fence uint64) (any, error) {
	isSame := func(other entry) bool {
		return other.id == e.id && other.ordinal == e.ordinal && slices.Equal(other.sum, e.sum)
	}
	last := uint64(len(l.applied))
	resumes := false
	switch {
	case e.ordinal <= last && !isSame(l.applied[e.ordinal-1]):
		return peer.Refusal(faultChecksum), nil
	case e.ordinal <= last:
		if l.flight != nil && l.live {
			return peer.Refusal(faultInProgress), nil
		}
		if l.flight != nil && isSame(*l.flight) {
			l.end()
		}
		return l.result(e), nil
	case l.flight != nil && l.live:
		return peer.Refusal(faultInProgress), nil
	case l.flight != nil && l.flight.id == e.id && l.flight.ordinal == e.ordinal && !isSame(*l.flight):
		return peer.Refusal(faultChecksum), nil
	case l.flight != nil && !isSame(*l.flight):
		return peer.Refusal(faultPredecessor), nil
	case head != last:
		return peer.Refusal(faultPredecessor), nil
	case e.ordinal != last+1:
		return peer.Refusal(faultGap), nil
	case l.flight != nil:
		resumes = true
	}
	if !resumes && fence != l.fence {
		return peer.Refusal(faultInProgress), nil
	}
	if l.run != nil {
		if reply, err := l.run(e); reply != nil || err != nil {
			return reply, err
		}
	}
	return l.runs(e), nil
}

// begin and end are those of a run.
func (l *ledger) begin(e entry, live bool) {
	l.fence++
	l.flight, l.status, l.live = &e, "operation_intent", live
}

func (l *ledger) end() {
	l.fence++
	l.flight, l.live = nil, false
}

// runs carries a whole run out.
func (l *ledger) runs(e entry) any {
	l.begin(e, true)
	l.applied = append(l.applied, e)
	l.end()
	return l.result(e)
}

func (l *ledger) result(e entry) any {
	return peer.Batch(peer.Tree(recordApplied, peer.Tree(0, 1, 1, e.id, 2, e.ordinal, 3, numbers(e.sum), 4, "applied", 5, 1, 6, l.fence)))
}

func (l *ledger) statusOf(isTarget bool) any {
	members := []any{0, 1, 1, peer.Tree(0, l.identity.String())}
	last := len(l.applied)
	switch {
	case !isTarget:
		return peer.Batch(peer.Tree(recordStatus, peer.Tree(append(members, 3, 0, 5, checksumNotChecked, 7, stateOther, 8, 0)...)))
	case last == 0:
		members = append(members, 3, 0, 5, checksumNotChecked)
	default:
		members = append(members, 2, l.applied[last-1].id, 3, last, 4, numbers(l.applied[last-1].sum), 5, checksumValid)
	}
	if l.flight != nil {
		state := stateInDoubt
		if l.live {
			state = stateInProgress
		}
		members = append(members, 6, peer.Tree(0, l.flight.id, 1, l.flight.ordinal, 2, 0, 3, l.fence, 4, l.status), 7, state)
	}
	applied := []any{}
	for _, e := range l.applied {
		applied = append(applied, peer.Tree(0, e.id, 1, e.ordinal, 2, numbers(e.sum)))
	}
	return peer.Batch(peer.Tree(recordStatus, peer.Tree(append(members, 8, l.fence, 9, applied)...)))
}

// want compares what the server was asked for and has then.
func (l *ledger) want(t *testing.T, applied string, events ...string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if events != nil && !slices.Equal(l.events, events) {
		t.Errorf("the server was asked for %q, want %q", l.events, events)
	}
	var ids []string
	for _, e := range l.applied {
		ids = append(ids, e.id)
	}
	if got := strings.Join(ids, " "); got != applied || l.flight != nil {
		t.Errorf("the database has %q and %v at work, want %q", got, l.flight, applied)
	}
}

// count is how often the server was asked for something that begins so.
func (l *ledger) count(event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	count := 0
	for _, seen := range l.events {
		if strings.HasPrefix(seen, event) {
			count++
		}
	}
	return count
}

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), peer.Patience/2)
	t.Cleanup(cancel)
	return ctx
}

// start opens so many clients of one server.
func start(t *testing.T, l *ledger, count int) []*shamir.Client {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = peer.Numeric(l.answer)
	return connect(t, server, count)
}

func connect(t *testing.T, server *peer.Server, count int) []*shamir.Client {
	t.Helper()
	listener := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, listener)
	clients := make([]*shamir.Client, count)
	for i := range clients {
		client, err := shamir.Open(patient(t), listener.Endpoint.String(), shamir.Key(peer.Account, peer.KeyID, server.Signer()),
			shamir.WithPin(shamir.Pin(server.Pin())))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close(patient(t)) })
		clients[i] = client
	}
	return clients
}

func up(t *testing.T, l *ledger, set migrate.Set) ([]receipt.AppliedMigration, error) {
	t.Helper()
	return set.Up(patient(t), start(t, l, 1)[0], "shop", often)
}

func wantApplied(t *testing.T, applied []receipt.AppliedMigration, ids ...string) {
	t.Helper()
	var got []string
	for _, m := range applied {
		got = append(got, m.ID)
	}
	if !slices.Equal(got, ids) {
		t.Errorf("applied %q, want %q", got, ids)
	}
}

func wantFailure(t *testing.T, what string, err error, code shamir.Code, outcome shamir.Outcome, says string) {
	t.Helper()
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, code) || failure.Outcome != outcome || !strings.Contains(err.Error(), says) {
		t.Errorf("%s: got %v, want %s, %v, that says %q", what, err, code, outcome, says)
	}
}

// Every start of a program calls Up, and only the first one finds something to do.
func TestUp(t *testing.T) {
	l := newLedger()
	client := start(t, l, 1)[0]
	applied, err := all.Up(patient(t), client, "shop", often)
	if err != nil {
		t.Fatal(err)
	}
	wantApplied(t, applied, "users", "orders", "invoices")
	// The first question is for the identity of the database.
	events := []string{"status", "status", "apply users with 0", "status", "apply orders with 2", "status", "apply invoices with 4", "status"}
	l.want(t, "users orders invoices", events...)

	applied, err = all.Up(patient(t), client, "shop", often)
	if err != nil {
		t.Fatal(err)
	}
	wantApplied(t, applied)
	l.want(t, "users orders invoices", append(events, "status", "status")...)

	// A database that has the first ones already, for a program that has lost them.
	l = newLedger(hasUsers, hasOrders)
	if applied, err = up(t, l, migrate.NewSet(orders, invoices)); err != nil {
		t.Error(err)
	}
	wantApplied(t, applied, "invoices")
	// A program without migrations has nothing to do, and an empty database is no mistake.
	if applied, err = up(t, newLedger(), migrate.NewSet()); err != nil || len(applied) != 0 {
		t.Errorf("without migrations there is %+v, %v", applied, err)
	}
}

// Two programs start at once. One applies the first migration, the other one waits for it, and
// each migration runs once.
func TestTwoProgramsAtOnce(t *testing.T) {
	l := newLedger()
	reached, waited := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	var runs []string
	l.run = func(e entry) (any, error) {
		runs = append(runs, e.id)
		if e.id != "users" {
			return nil, nil
		}
		l.begin(e, true)
		l.mu.Unlock()
		reached <- struct{}{}
		peer.Held(waited)
		l.mu.Lock()
		l.applied = append(l.applied, e)
		l.end()
		return l.result(e), nil
	}
	asked := 0
	l.told = func(event string) {
		if l.live && event == "status" {
			// The first question gives the identity, the others find the runner at work.
			if asked++; asked == 3 {
				once.Do(func() { close(waited) })
			}
		}
	}
	clients := start(t, l, 2)
	type end struct {
		applied []receipt.AppliedMigration
		err     error
	}
	ends := make(chan end, 2)
	begin := func(client *shamir.Client) {
		applied, err := all.Up(patient(t), client, "shop", often)
		ends <- end{applied, err}
	}
	go begin(clients[0])
	peer.Soon(t, "the first run", reached)
	go begin(clients[1])
	for range clients {
		e := peer.Soon(t, "the end of a program", ends)
		if e.err != nil {
			t.Error(e.err)
		}
		// Neither had any of them when it began.
		wantApplied(t, e.applied, "users", "orders", "invoices")
	}
	l.want(t, "users orders invoices")
	l.mu.Lock()
	defer l.mu.Unlock()
	if want := []string{"users", "orders", "invoices"}; !slices.Equal(runs, want) {
		t.Errorf("the runs are %q, want %q", runs, want)
	}
}

// Another program was faster between the question and the migration.
func TestAnotherProgramWasFaster(t *testing.T) {
	for name, code := range map[string]int{"done": faultPredecessor, "at work": faultInProgress} {
		l := newLedger()
		l.run = func(e entry) (any, error) {
			if e.id != "users" {
				return nil, nil
			}
			l.runs(hasUsers)
			l.runs(hasOrders)
			return peer.Refusal(code), nil
		}
		applied, err := up(t, l, all)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		wantApplied(t, applied, "users", "orders", "invoices")
		l.want(t, "users orders invoices", "status", "status", "apply users with 0", "status", "apply invoices with 4", "status")
	}
}

// Another version of the program was faster, and the database fits this one no more. That is
// what the error says, not that somebody else was at work.
func TestAnotherVersionWasFaster(t *testing.T) {
	changed := entry{"users", 1, hasOrders.sum}
	for name, test := range map[string]struct {
		set  migrate.Set
		ran  []entry
		code shamir.Code
		says string
	}{
		"a newer one":          {migrate.NewSet(users), []entry{hasUsers, hasOrders}, migrate.ErrAhead, "2 migrations"},
		"with another content": {all, []entry{changed}, migrate.ErrChanged, `migration "users"`},
	} {
		for _, code := range []int{faultInProgress, faultPredecessor} {
			l := newLedger()
			l.run = func(entry) (any, error) {
				for _, e := range test.ran {
					l.runs(e)
				}
				return peer.Refusal(code), nil
			}
			_, err := up(t, l, test.set)
			wantFailure(t, name, err, test.code, shamir.NotApplied, test.says)
			if tries := l.count("apply"); tries != 1 {
				t.Errorf("%s: %d migrations were sent", name, tries)
			}
		}
	}
	// The other one is still at work when this program gives up.
	l := newLedger()
	ctx, leave := context.WithCancel(patient(t))
	defer leave()
	l.run = func(entry) (any, error) {
		l.begin(hasUsers, true)
		return peer.Refusal(faultInProgress), nil
	}
	l.told = func(string) {
		if l.live {
			leave()
		}
	}
	_, err := all.Up(ctx, start(t, l, 1)[0], "shop", often)
	wantFailure(t, "a program that gives up", err, shamir.ErrCanceled, shamir.OutcomeUnknown, `migration "users"`)
}

// A server was stopped in the middle of a migration, or before it had let go of the database.
func TestInterruptedMigration(t *testing.T) {
	l := newLedger(hasUsers)
	l.begin(hasOrders, false)
	applied, err := up(t, l, all)
	if err != nil {
		t.Error(err)
	}
	wantApplied(t, applied, "orders", "invoices")
	l.want(t, "users orders invoices", "status", "status", "apply orders with 3", "status", "apply invoices with 5", "status")

	l = newLedger(hasUsers, hasOrders)
	l.begin(hasOrders, false)
	l.status = "applied"
	if applied, err = up(t, l, all); err != nil {
		t.Error(err)
	}
	wantApplied(t, applied, "invoices")
	l.want(t, "users orders invoices", "status", "status", "apply orders with 5", "status", "apply invoices with 6", "status")

	// Only a program that has the migration can end it.
	l = newLedger(hasUsers)
	l.begin(entry{"another", 2, hasOrders.sum}, false)
	applied, err = up(t, l, all)
	wantFailure(t, "an unknown migration", err, migrate.ErrInDoubt, shamir.OutcomeUnknown, `"another"`)
	wantApplied(t, applied)
	if tries := l.count("apply"); tries != 0 {
		t.Errorf("%d migrations were sent", tries)
	}

	// Nor can one that has it with another content, and the server says so each time.
	l = newLedger(hasUsers)
	l.begin(entry{"orders", 2, hasUsers.sum}, false)
	_, err = up(t, l, all)
	wantFailure(t, "an edited migration", err, migrate.ErrChanged, shamir.OutcomeUnknown, "a program with the original content")
	if tries := l.count("apply"); tries != 1 {
		t.Errorf("%d migrations were sent, want 1", tries)
	}
}

// A read replica tells nothing about migrations.
func TestReadReplica(t *testing.T) {
	server := peer.NewServer(t)
	server.Handle = peer.Numeric(func(*peer.Asked) (any, error) { return peer.Refusal(faultReadReplica), nil })
	client := connect(t, server, 1)[0]
	_, err := all.Up(patient(t), client, "shop", often)
	wantFailure(t, "Up", err, migrate.ErrReadReplica, shamir.NotApplied, "")
	_, err = all.Status(patient(t), client, "shop")
	wantFailure(t, "Status", err, migrate.ErrReadReplica, shamir.NotApplied, "")
}

// The answer to a migration is lost: the journal tells what has become of it.
func TestLostAnswer(t *testing.T) {
	t.Run("applied", func(t *testing.T) {
		t.Parallel()
		l := newLedger()
		l.run = func(e entry) (any, error) {
			if l.runs(e); e.id == "orders" {
				return nil, errCut
			}
			return l.result(e), nil
		}
		applied, err := up(t, l, all)
		if err != nil {
			t.Error(err)
		}
		wantApplied(t, applied, "users", "orders", "invoices")
		l.want(t, "users orders invoices")
		if tries := l.count("apply orders"); tries != 1 {
			t.Errorf("the migration was sent %d times", tries)
		}
	})
	t.Run("not begun", func(t *testing.T) {
		t.Parallel()
		l := newLedger(hasUsers)
		tries := 0
		l.run = func(entry) (any, error) {
			if tries++; tries == 1 {
				return nil, errCut
			}
			return nil, nil
		}
		if _, err := up(t, l, all); err != nil {
			t.Error(err)
		}
		l.want(t, "users orders invoices")
	})
	t.Run("again and again", func(t *testing.T) {
		t.Parallel()
		l := newLedger(hasUsers)
		l.run = func(entry) (any, error) { return nil, errCut }
		applied, err := up(t, l, all)
		wantFailure(t, "no answer at all", err, shamir.ErrConnection, shamir.OutcomeUnknown, `migration "orders"`)
		wantApplied(t, applied)
		if tries := l.count("apply orders"); tries != 3 {
			t.Errorf("the migration was sent %d times, want 3", tries)
		}
	})
}

// A run stops half way. The same migration once more does what is left, or nothing helps.
func TestStoppedHalfWay(t *testing.T) {
	stops := func(l *ledger, times, fault int) {
		tries := 0
		l.run = func(e entry) (any, error) {
			if tries++; tries > times {
				return nil, nil
			}
			l.begin(e, false)
			return peer.Refusal(fault), nil
		}
	}
	l := newLedger()
	stops(l, 1, faultInDoubt)
	applied, err := up(t, l, all)
	if err != nil {
		t.Error(err)
	}
	wantApplied(t, applied, "users", "orders", "invoices")
	l.want(t, "users orders invoices")

	for _, test := range []struct {
		fault, tries int
		code         shamir.Code
	}{
		{faultInDoubt, 3, migrate.ErrInDoubt},
		// Its effects are not those that it has to have: an answer that never changes.
		{faultPostcondition, 1, "schema_migration_postcondition_failed"},
	} {
		l = newLedger(hasUsers)
		stops(l, 100, test.fault)
		_, err = up(t, l, all)
		wantFailure(t, "a run that never ends", err, test.code, shamir.OutcomeUnknown, "takes no writes")
		if tries := l.count("apply orders"); tries != test.tries {
			t.Errorf("%s: the migration was sent %d times, want %d", test.code, tries, test.tries)
		}
	}
}

// heldSigner logs in once. Every further login waits for the word of the test.
type heldSigner struct {
	shamir.Signer
	times          atomic.Int32
	asked, release chan struct{}
}

func (s *heldSigner) Sign(ctx context.Context, message []byte) ([]byte, error) {
	if s.times.Add(1) > 1 {
		s.asked <- struct{}{}
		peer.Held(s.release)
	}
	return s.Signer.Sign(ctx, message)
}

// The connection is away for longer than one request may take, before a migration is sent. The
// context of Up lives, so it goes on when the connection is back.
func TestUpDuringAnOutage(t *testing.T) {
	t.Parallel()
	const requestLogout, replySessionsEnded, limit = 32, 32, time.Second
	l := newLedger()
	var mu sync.Mutex
	var held *peer.Asked
	var status any
	asked, reached := 0, make(chan struct{}, 1)
	server := peer.NewServer(t)
	server.Handle = peer.Numeric(func(a *peer.Asked) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if a.Kind == requestLogout {
			// The client leaves the connection, and only then it gets the journal.
			if err := a.Answer(peer.Tree(replySessionsEnded, peer.Tree(0, 1))); err != nil {
				return nil, err
			}
			return nil, held.Last(status)
		}
		reply, err := l.answer(a)
		if asked++; asked != 2 {
			return reply, err
		}
		held, status = a, reply
		reached <- struct{}{}
		return nil, err
	})
	listener := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, listener)
	signer := &heldSigner{Signer: server.Signer(), asked: make(chan struct{}, 1), release: make(chan struct{})}
	client, err := shamir.Open(patient(t), listener.Endpoint.String(), shamir.Key(peer.Account, peer.KeyID, signer),
		shamir.WithPin(shamir.Pin(server.Pin())), shamir.WithLimits(shamir.Limits{Request: limit}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })

	// No deadline: then the limit of the client counts.
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	defer time.AfterFunc(peer.Patience, leave).Stop()
	ends := make(chan error, 1)
	go func() {
		_, err := all.Up(ctx, client, "shop", often)
		ends <- err
	}()
	peer.Soon(t, "the question for the journal", reached)
	if _, err := client.Do(patient(t), admin.LogoutEverywhereRequest()); err != nil {
		t.Fatal(err)
	}
	peer.Soon(t, "the next login", signer.asked)
	// The migration waits for the connection, and its time is over before that comes.
	time.AfterFunc(2*limit, func() { close(signer.release) })
	if err := peer.Soon(t, "the end of Up", ends); err != nil {
		t.Error(err)
	}
	l.want(t, "users orders invoices")
	if tries := l.count("apply users"); tries != 1 {
		t.Errorf("the migration was sent %d times", tries)
	}
}

// What a migration is refused for is told at once. The journal shows whether some of its steps
// are in effect.
func TestRefusedMigration(t *testing.T) {
	for name, test := range map[string]struct {
		fault   int
		hasRun  bool
		code    shamir.Code
		outcome shamir.Outcome
		says    string
	}{
		"before the first step": {faultExists, false, shamir.ErrAlreadyExists, shamir.NotApplied, `migration "orders"`},
		"in a step":             {faultUnique, true, shamir.ErrUniqueViolation, shamir.OutcomeUnknown, "the steps before the refused one are in effect"},
	} {
		l := newLedger()
		l.run = func(e entry) (any, error) {
			if e.id != "orders" {
				return nil, nil
			}
			if test.hasRun {
				l.begin(e, true)
				l.end()
			}
			return peer.Refusal(test.fault), nil
		}
		applied, err := up(t, l, all)
		wantFailure(t, name, err, test.code, test.outcome, test.says)
		wantApplied(t, applied, "users")
		l.want(t, "users", "status", "status", "apply users with 0", "status", "apply orders with 2", "status")
	}
}

// While a backup runs, the server applies nothing. Up waits for its end.
func TestMigrationDuringABackup(t *testing.T) {
	l := newLedger()
	tries := 0
	l.run = func(entry) (any, error) {
		if tries++; tries < 6 {
			return peer.Refusal(faultConflict), nil
		}
		return nil, nil
	}
	if _, err := up(t, l, all); err != nil {
		t.Error(err)
	}
	l.want(t, "users orders invoices")
	if tries := l.count("apply users"); tries != 6 {
		t.Errorf("the migration was sent %d times, want 6", tries)
	}
}

// Another program is at work for longer than this one wants to wait.
func TestUpThatIsGivenUp(t *testing.T) {
	l := newLedger()
	l.begin(hasUsers, true)
	ctx, leave := context.WithCancel(patient(t))
	defer leave()
	asked := 0
	l.told = func(string) {
		if asked++; asked == 4 {
			leave()
		}
	}
	applied, err := all.Up(ctx, start(t, l, 1)[0], "shop", often)
	wantFailure(t, "the waiting", err, shamir.ErrCanceled, shamir.OutcomeUnknown, "")
	wantApplied(t, applied)
	if tries := l.count("apply"); tries != 0 {
		t.Errorf("%d migrations were sent", tries)
	}
}

// A Set that does not fit a database: nothing is sent.
func TestSetThatDoesNotFit(t *testing.T) {
	changed := migration.New("orders", 2, "", ddl.CreateTable("orders"), ddl.CreateTable("parts"))
	for name, test := range map[string]struct {
		has  []entry
		set  migrate.Set
		code shamir.Code
		says string
	}{
		"another content":    {[]entry{hasUsers, hasOrders}, migrate.NewSet(users, changed), migrate.ErrChanged, `migration "orders"`},
		"another id":         {[]entry{hasUsers, {"parts", 2, hasOrders.sum}}, all, migrate.ErrChanged, `"parts"`},
		"more in the server": {[]entry{hasUsers, hasOrders}, migrate.NewSet(users), migrate.ErrAhead, "2 migrations"},
		"no migrations":      {[]entry{hasUsers}, migrate.NewSet(), migrate.ErrAhead, "1 migrations"},
		"a gap":              {[]entry{hasUsers}, migrate.NewSet(invoices), migrate.ErrGap, "number 3"},
		"a gap at first":     {nil, migrate.NewSet(orders, invoices), migrate.ErrGap, "number 2"},
	} {
		l := newLedger(test.has...)
		client := start(t, l, 1)[0]
		applied, err := test.set.Up(patient(t), client, "shop", often)
		wantFailure(t, name, err, test.code, shamir.NotApplied, test.says)
		wantApplied(t, applied)
		state, err := test.set.Status(patient(t), client, "shop")
		wantFailure(t, name+" in Status", err, test.code, shamir.NotApplied, test.says)
		if state == nil || len(state.Applied) != len(test.has) {
			t.Errorf("%s: the state is %+v", name, state)
		}
		_, err = test.set.Plan(patient(t), client, "shop")
		wantFailure(t, name+" in Plan", err, test.code, shamir.NotApplied, test.says)
		if tries := l.count("apply") + l.count("plan"); tries != 0 {
			t.Errorf("%s: %d migrations were sent", name, tries)
		}
	}
}

func TestStatusAndPlan(t *testing.T) {
	l := newLedger(hasUsers)
	client := start(t, l, 1)[0]
	state, err := all.Status(patient(t), client, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if state.Database != l.identity || len(state.Applied) != 1 || state.Applied[0].ID != "users" || state.AtWork != nil || state.Running {
		t.Errorf("the state is %+v", state)
	}
	if got := fmt.Sprint(state.Pending); got != `[migration.Migration{id "orders", 1 steps} migration.Migration{id "invoices", 1 steps}]` {
		t.Errorf("pending are %s", got)
	}
	plan, err := all.Plan(patient(t), client, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Migration.ID != "orders" || plan.Predecessor.ID != "users" || !slices.Equal(plan.Checksum, hasOrders.sum) {
		t.Errorf("the plan is %+v", plan)
	}
	if plan, err = migrate.NewSet(users).Plan(patient(t), client, "shop"); plan != nil || err != nil {
		t.Errorf("without a further migration there is the plan %+v, %v", plan, err)
	}
	for _, test := range []struct {
		live bool
		code shamir.Code
	}{{true, migrate.ErrInProgress}, {false, migrate.ErrInDoubt}} {
		l.mu.Lock()
		l.begin(hasOrders, test.live)
		l.mu.Unlock()
		state, err := all.Status(patient(t), client, "shop")
		if err != nil || state.AtWork == nil || state.AtWork.ID != "orders" || state.Running != test.live {
			t.Errorf("with a migration at work the state is %+v, %v", state, err)
		}
		_, err = all.Plan(patient(t), client, "shop")
		wantFailure(t, "a plan during a migration", err, test.code, shamir.NotApplied, "")
	}
}

// Mistakes are found without a server, and every method tells them.
func TestMistakesInASet(t *testing.T) {
	for name, test := range map[string]struct {
		set  migrate.Set
		want string
	}{
		"a gap":       {migrate.NewSet(users, invoices), "query: migration 1: it is number 3 and stands behind number 1: the numbers have no gaps"},
		"no order":    {migrate.NewSet(orders, users), "query: migration 1: it is number 1 and stands behind number 2: the numbers have no gaps"},
		"the same id": {migrate.NewSet(users, migration.New("users", 2, "")), "query: migration 1: another one has the same id"},
		"a mistake":   {migrate.NewSet(users, migration.New("bad", 2, "", ddl.CreateTable(""))), "query: migration 1: step 0: CreateTable: a table has no name"},
		"none":        {migrate.NewSet(migration.Migration{}), "query: migration 0: the migration is empty: it is made by New"},
		"no NewSet":   {migrate.Set{}, "query: nobody has made this Set: NewSet does, also one without migrations"},
	} {
		err := test.set.Check()
		var mistake *query.Error
		if !errors.As(err, &mistake) || err.Error() != test.want {
			t.Errorf("%s:\ngot  %v\nwant %s", name, err, test.want)
		}
		_, err = test.set.Up(patient(t), nil, "shop")
		wantFailure(t, name, err, shamir.ErrInvalid, shamir.NotApplied, "")
	}
	if err := errors.Join(all.Check(), migrate.NewSet().Check()); err != nil {
		t.Error(err)
	}
	if got := fmt.Sprintf("%v %+v", all, all); got != "migrate.Set{3 migrations} migrate.Set{3 migrations}" {
		t.Errorf("printed as %s", got)
	}
}
