package client_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
	"github.com/shamir-db/shamir-db-go/value"
)

func TestOpen(t *testing.T) {
	d := newDatabase()
	server, addr := serve(t, d)
	key := shamir.Key(peer.Account, peer.KeyID, server.Signer())
	pin := shamir.Pin(server.Pin())
	other := pin
	other[0]++

	client, err := shamir.Open(patient(t), addr+"&pin="+pin.String(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(patient(t)); err != nil {
		t.Error(err)
	}
	// A field without a capital letter is printed without the Format of its type.
	inside := struct{ login shamir.Credentials }{shamir.Password("alice", "secret")}
	if text := fmt.Sprintf("%v %+v %s %v %+v %s %q", client, key, inside.login, inside, inside, inside,
		shamir.NamedJSON(`{"password": "secret"}`)); strings.Contains(text, "secret") {
		t.Errorf("the log shows %s", text)
	}
	if err := client.Close(patient(t)); err != nil {
		t.Error(err)
	}
	if err := client.Close(patient(t)); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	wantError(t, "a request after Close", client.Ping(patient(t)), shamir.ErrClosed, shamir.NotApplied)
	wantError(t, "credentials after Close", client.SetCredentials(key), shamir.ErrClosed, shamir.NotApplied)
	if got := server.Events(); !slices.Equal(got, []string{"key", "logout"}) {
		t.Errorf("the server saw %q", got)
	}

	password := shamir.Password(peer.Account, peer.Password)
	_, err = shamir.Open(patient(t), addr, password)
	if failure := wantError(t, "an unknown server", err, shamir.ErrUnknownServer, shamir.NotApplied); failure.ServerPin == nil || *failure.ServerPin != pin {
		t.Errorf("the pin of the error is %v", failure.ServerPin)
	}
	_, err = shamir.Open(patient(t), addr, password, shamir.WithPin(other))
	wantError(t, "another server", err, shamir.ErrPinMismatch, shamir.NotApplied)
	_, err = shamir.Open(patient(t), addr, shamir.Password(peer.Account, "another one"), shamir.WithPin(pin))
	wantError(t, "a wrong password", err, shamir.ErrLoginRefused, shamir.NotApplied)

	known := func(context.Context, string) (*shamir.Pin, error) { return &pin, nil }
	for name, test := range map[string]struct {
		addr        string
		credentials shamir.Credentials
		options     []shamir.Option
	}{
		"no address":                        {"db", password, nil},
		"no credentials":                    {addr, shamir.Credentials{}, nil},
		"no account":                        {addr, shamir.Password("", "x"), nil},
		"two accounts":                      {strings.Replace(addr, "//", "//bob@", 1), password, nil},
		"two pins":                          {addr + "&pin=" + pin.String(), password, []shamir.Option{shamir.WithPin(pin)}},
		"a negative limit":                  {addr, password, []shamir.Option{shamir.WithLimits(shamir.Limits{Login: -1})}},
		"no place for a request":            {addr, password, []shamir.Option{shamir.WithLimits(shamir.Limits{Requests: 1})}},
		"a new server without a memory":     {addr, password, []shamir.Option{shamir.TrustNewServer()}},
		"the same in the address":           {addr + "&accept_new_host=1", password, nil},
		"a function that has to keep a pin": {addr, password, []shamir.Option{shamir.WithPinFunc(known), shamir.TrustNewServer()}},
		"a function and a pin":              {addr, password, []shamir.Option{shamir.WithPinFunc(known), shamir.WithPin(pin)}},
		"two stores":                        {addr, password, []shamir.Option{shamir.WithPinFunc(known), shamir.WithPinFile("pins.json")}},
	} {
		_, err := shamir.Open(patient(t), test.addr, test.credentials, test.options...)
		wantError(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
	}
	client, err = shamir.Open(patient(t), addr, key, shamir.WithPinFunc(known))
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(patient(t)); err != nil {
		t.Error(err)
	}
}

// As many requests as the server takes at once, answered from the last to the first. One of
// its 32 places is kept for the ping and the logout.
func TestManyRequestsAtOnce(t *testing.T) {
	const count = 31
	d := newDatabase("name", "number")
	waiting := []*asked{}
	d.answer = func(a *asked) error {
		if a.batchID() == 0 {
			return a.reply(batch(m(1, []any{})))
		}
		// Only the goroutine of the connection is here.
		if waiting = append(waiting, a); len(waiting) < count {
			return nil
		}
		for _, a := range slices.Backward(waiting) {
			if err := a.reply(batch(m(1, []any{row(someID, uint64(2), a.batchID())}))); err != nil {
				return err
			}
		}
		return nil
	}
	client, _ := start(t, d)
	read := query.NewBatch().Add("a", users("name"))
	if _, err := client.Execute(patient(t), "app", read.ID(0)); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, count)
	for i := range count {
		go func() {
			id := uint64(i + 1)
			results, err := client.Execute(patient(t), "app", read.ID(id))
			if err == nil && results.Get("a").Rows[0].Fields["number"] != int64(id) {
				err = fmt.Errorf("request %d got %v", id, results.Get("a").Rows)
			}
			errs <- err
		}()
	}
	for range count {
		if err := peer.Soon(t, "the answer to a request", errs); err != nil {
			t.Error(err)
		}
	}
}

// tagOfDropTable is written after src/security/hmac.rs, not with the code under test.
func tagOfDropTable(identity []byte, db, repo, table string) string {
	key := sha256.Sum256(append([]byte("shamir-db hmac key v1\x00"), identity...))
	message := []byte("shamir-db hmac canonical v2\x00\x00\x03")
	for _, text := range []string{db, repo, table} {
		message = append(binary.BigEndian.AppendUint32(message, uint32(len(text))), text...)
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write(append(message, 0, 0))
	return hex.EncodeToString(mac.Sum(nil))
}

// A confirmed operation gets the tag of the session that it is sent in.
func TestConfirmedOperations(t *testing.T) {
	d := newDatabase()
	d.answer = func(a *asked) error {
		queries := member(a.batch(), 7).(msgpack.Map)
		for _, entry := range queries {
			// {0: {13: {0: table, 2: tag}}}, or a batch inside: {0: {66: {0: body}}}.
			operation := member(entry.Value, 0)
			if inner := member(operation, 66); inner != nil {
				operation = member(member(member(inner, 0), 7).(msgpack.Map)[0].Value, 0)
			}
			table, _ := member(member(operation, 13), 0).(string)
			switch tag := member(member(operation, 13), 2); tag {
			case nil:
				d.note(table + " without a tag")
			case tagOfDropTable(a.Identity(), "app", "main", table):
				d.note(table + " confirmed")
			default:
				d.note(table + " with a wrong tag")
			}
		}
		return a.reply(batch(make([]any, 0)...))
	}
	client, server := start(t, d)
	request := shamir.NamedJSON(`{
		"op": "execute", "query_version": 5, "db": "app",
		"batch": {"id": 1, "queries": {
			"a": {"drop_table": "one", "hmac": "confirm"},
			"b": {"drop_table": "two"},
			"c": {"batch": {"id": 1, "queries": {"d": {"drop_table": "three", "hmac": "confirm"}}}}
		}}
	}`)
	if _, err := client.Do(patient(t), request); err != nil {
		t.Fatal(err)
	}
	// The same request in another session, which has another identity.
	server.ForgetSession()
	_, err := client.Do(patient(t), shamir.NamedJSON(`{"op": "status"}`))
	// The server of the test does not know this request and ends the connection.
	wantError(t, "a request that ends the connection", err, shamir.ErrConnection, shamir.NotApplied)
	if _, err := client.Do(patient(t), request); err != nil {
		t.Fatal(err)
	}
	if got := server.Events(); len(got) < 2 || got[len(got)-1] != "key" {
		t.Errorf("there was no second login: %q", got)
	}
	once := []string{"one confirmed", "two without a tag", "three confirmed"}
	wantSeen(t, d, append(slices.Clone(once), once...)...)
}

// Everything that a client has started ends with Close, also when requests are at work. The
// server is busy and does not confirm the logout: a context that is cancelled gives it no
// more than 2 seconds, however late its deadline is.
func TestCloseWithRequestsAtWork(t *testing.T) {
	for name, cancelled := range map[string]func(cancel func()){
		"before": func(cancel func()) { cancel() },
		"during": func(cancel func()) { time.AfterFunc(50*time.Millisecond, cancel) },
	} {
		d := newDatabase("name")
		reached, release := make(chan struct{}, 1), make(chan struct{})
		d.answer = func(a *asked) error {
			reached <- struct{}{}
			peer.Held(release)
			return errCut
		}
		client, _ := start(t, d)
		failed, closed := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := client.Execute(context.Background(), "app", inBatch["write"])
			failed <- err
		}()
		peer.Soon(t, "the write at the server", reached)
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		cancelled(cancel)
		go func() { closed <- client.Close(ctx) }()
		if err := peer.Soon(t, "the end of Close", closed); err == nil {
			t.Errorf("%s: the logout was not confirmed, and Close does not say so", name)
		}
		wantError(t, name+": a write at work", peer.Soon(t, "the error of the write", failed), shamir.ErrClosed, shamir.OutcomeUnknown)
		close(release)
		wantNoGoroutines(t)
		cancel()
	}
}

// Close ends the reading of names too, and the request that waits for them was never sent.
func TestCloseWhileNamesAreRead(t *testing.T) {
	d := newDatabase("name")
	reached, release := make(chan struct{}, 1), make(chan struct{})
	d.before = func(*asked, string) error {
		reached <- struct{}{}
		peer.Held(release)
		return errCut
	}
	client, _ := start(t, d)
	failed := make(chan error, 1)
	go func() {
		_, err := client.Execute(context.Background(), "app", inBatch["write"])
		failed <- err
	}()
	peer.Soon(t, "the reading of names at the server", reached)
	ended, end := context.WithCancel(context.Background())
	end()
	if err := client.Close(ended); err == nil {
		t.Error("the logout was not confirmed, and Close does not say so")
	}
	wantError(t, "a write that waits for names", peer.Soon(t, "the error of the write", failed), shamir.ErrClosed, shamir.NotApplied)
	close(release)
	wantNoGoroutines(t)
}

// waitsForNames is where a request waits for an answer about names.
const waitsForNames = "dictionary.(*question).wait"

// wantWaiting waits until so many goroutines are in a function: only then a test knows that
// they wait there.
func wantWaiting(t *testing.T, function string, count int, onlySelect ...bool) {
	t.Helper()
	selectOnly := len(onlySelect) > 0 && onlySelect[0]
	for end := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		waiting := countWaiting(stacks(), function, selectOnly)
		switch {
		case waiting == count:
			return
		case time.Now().After(end):
			t.Fatalf("%d goroutines are in %s, want %d", waiting, function, count)
		}
	}
}

func countWaiting(stacks, function string, onlySelect bool) int {
	waiting := 0
	for stack := range strings.SplitSeq(stacks, "\n\n") {
		header, _, _ := strings.Cut(stack, "\n")
		if onlySelect && !strings.Contains(header, "[select") {
			continue
		}
		if strings.Contains(stack, function+"(") {
			waiting++
		}
	}
	return waiting
}

func TestCountWaitingOnlySelects(t *testing.T) {
	stack := "goroutine 1 [select]:\nlink.(*Link).do()\n\ngoroutine 2 [runnable]:\nlink.(*Link).do()"
	if got := countWaiting(stack, "link.(*Link).do", true); got != 1 {
		t.Errorf("selecting goroutines = %d, want 1", got)
	}
}

func stacks() string {
	all := make([]byte, 4<<20)
	return string(all[:runtime.Stack(all, true)])
}

// wantNoGoroutines waits until no goroutine of a client is left. Those of the server in the
// test do not count, whatever test they belong to.
func wantNoGoroutines(t *testing.T) {
	t.Helper()
	const module = "github.com/shamir-db/shamir-db-go"
	for end := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		var left []string
		for stack := range strings.SplitSeq(stacks(), "\n\n") {
			if strings.Contains(stack, module+"/internal/") && !strings.Contains(stack, module+"/tests/") {
				left = append(left, stack)
			}
		}
		switch {
		case len(left) == 0:
			return
		case time.Now().After(end):
			t.Fatalf("goroutines of a client are left:\n%s", strings.Join(left, "\n\n"))
		}
	}
}

// The logout has a place of its own, and its own time when the context has ended.
func TestCloseWithoutAPlace(t *testing.T) {
	d := newDatabase("name")
	reached := make(chan struct{}, 2)
	d.answer = func(*asked) error {
		// The server works on it and reads on.
		reached <- struct{}{}
		return nil
	}
	client, server := start(t, d, shamir.WithLimits(shamir.Limits{Requests: 3}))
	failed := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := client.Execute(patient(t), "app", inBatch["write"])
			failed <- err
		}()
	}
	peer.Soon(t, "the first write at the server", reached)
	peer.Soon(t, "the second write at the server", reached)
	// A third one waits for a place until its context ends.
	soon, cancel := context.WithTimeout(patient(t), 10*time.Millisecond)
	defer cancel()
	_, err := client.Execute(soon, "app", inBatch["write"])
	wantError(t, "a write without a place", err, shamir.ErrCanceled, shamir.NotApplied)
	if err := client.Close(soon); err != nil {
		t.Errorf("the logout: %v", err)
	}
	for range 2 {
		wantError(t, "a write at work", peer.Soon(t, "the error of the write", failed), shamir.ErrClosed, shamir.OutcomeUnknown)
	}
	if got := server.Events(); !slices.Equal(got, []string{"key", "logout"}) {
		t.Errorf("the server saw %q", got)
	}
}

func TestKeepAlive(t *testing.T) {
	d := newDatabase()
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Quiet: 20 * time.Millisecond}))
	for end := time.Now().Add(patience); len(d.seen()) < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the client does not ask whether the server is there")
		}
	}
	if err := client.Ping(patient(t)); err != nil {
		t.Error(err)
	}
}

// The session ends while the client is idle: the request that meets that is refused, and the
// next one logs in again.
func TestAnExpiredSession(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error { return errors.Join(a.Refuse(a.id, "session_expired"), errCut) }
	client, server := start(t, d)
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	if failure := wantError(t, "a request in a session that is over", err, shamir.ErrSessionExpired, shamir.NotApplied); !failure.Retryable {
		t.Error("the error does not say that another try helps")
	}
	d.swap(nil)
	server.ForgetSession()
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Fatal(err)
	}
	if got := server.Events(); got[len(got)-1] != "key" {
		t.Errorf("the server saw %q", got)
	}
}

// wantLast wants these to be the last events of the server.
func wantLast(t *testing.T, d *database, want ...string) {
	t.Helper()
	got := d.seen()
	if got = got[max(0, len(got)-len(want)):]; !slices.Equal(got, want) {
		t.Errorf("at last the server saw %q, want %q", got, want)
	}
}

func cutNow(a *asked) (any, error) {
	a.Cut()
	return nil, errCut
}

// The server has opened a transaction, and nobody has heard of it. It ends that by itself, and
// until then the client asks again.
func TestACutWhileATransactionBegins(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	l.begin = func(a *asked) (any, error) {
		if l.last == 1 {
			return cutNow(a)
		}
		return nil, nil
	}
	refused := 0
	l.occupied = func() {
		if refused++; refused == 2 {
			l.open = 0
		}
	}
	client, _ := start(t, d)
	_, err := client.Begin(patient(t), "app")
	wantError(t, "a transaction that nobody has heard of", err, shamir.ErrConnection, shamir.NotApplied)
	if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "begin refused", "begin refused", "begin 2", "rollback 2")

	// Another one than its own is nothing to wait for.
	if _, err := client.Do(patient(t), shamir.NamedJSON(`{"op": "tx_begin", "query_version": 5, "db": "app", "repo": "main"}`)); err != nil {
		t.Fatal(err)
	}
	_, err = client.Begin(patient(t), "app")
	wantError(t, "a session with a transaction of somebody else", err, "tx_already_open", shamir.NotApplied)
	wantLast(t, d, "begin 3", "begin refused")
}

// The session has the transaction still, so the next one begins with its end.
func TestACutWhileATransactionIsRolledBack(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	cuts := 0
	l.rollback = func(a *asked) (any, error) {
		if cuts++; cuts == 1 {
			return cutNow(a)
		}
		return nil, nil
	}
	client, _ := start(t, d)
	tx := mustBegin(t, client)
	wantError(t, "a rollback without an answer", tx.Rollback(patient(t)), shamir.ErrConnection, shamir.NotApplied)
	if err := tx.Rollback(patient(t)); err != nil {
		t.Errorf("once more: %v", err)
	}
	_, err := tx.Commit(patient(t))
	wantError(t, "a commit after that", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "rollback 1", "rollback 1", "begin 2", "rollback 2")
}

// The answer to an opening comes when nobody waits for it, and the rollback after it is cut off.
// The session has the transaction still, so the next one begins with its end.
func TestACutWhileALateTransactionIsRolledBack(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	cuts := 0
	l.rollback = func(a *asked) (any, error) {
		if cuts++; cuts == 1 {
			return cutNow(a)
		}
		return nil, nil
	}
	reached := make(chan struct{}, 1)
	var late *asked
	d.answer = func(a *asked) error {
		switch {
		case a.kind == requestBegin && late == nil:
			late = a
			reached <- struct{}{}
			return nil
		case a.kind == requestExecute:
			// The word that the late reply can go.
			return errors.Join(a.reply(batch(m(1, []any{}))), l.answer(late))
		}
		return l.answer(a)
	}
	client, _ := start(t, d)
	ctx, cancel := context.WithCancel(patient(t))
	failed := make(chan error, 1)
	go func() {
		_, err := client.Begin(ctx, "app")
		failed <- err
	}()
	peer.Soon(t, "the request for a transaction", reached)
	cancel()
	wantError(t, "a transaction that nobody waits for", peer.Soon(t, "the end of the call", failed), shamir.ErrCanceled, shamir.NotApplied)
	if _, err := client.Execute(patient(t), "app", inBatch["read"]); err != nil {
		t.Fatal(err)
	}
	if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	// The server refuses the next one as long as the client does not know of the cut.
	got := slices.DeleteFunc(d.seen(), func(event string) bool { return event == "begin refused" })
	if want := []string{"read main", "begin 1", "rollback 1", "rollback 1", "begin 2", "rollback 2"}; !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

// A request about a transaction is refused, or the server fails over it, and mostly nobody waits
// for that any more. What it proves decides how the next transaction begins, and there is a next
// one in any case.
func TestRefusalsAroundATransaction(t *testing.T) {
	refused := func(code string) func(l *ledger, a *asked) error {
		return func(_ *ledger, a *asked) error { return a.Refuse(a.id, code) }
	}
	const noRoom, failure = "rate_limited", "internal_error"
	for name, test := range map[string]struct {
		prior  bool
		kind   uint64
		answer func(l *ledger, a *asked) error
		// code is that of a refusal that its caller still hears.
		code shamir.Code
		// want is what the server sees from the answer on.
		want string
	}{
		"an opening without room": {kind: requestBegin, answer: refused(noRoom), want: "begin 1, rollback 1"},
		"an opening that fails":   {kind: requestBegin, answer: refused(failure), want: "begin 1, rollback 1"},
		"an opening that fails and has opened one": {kind: requestBegin, answer: func(l *ledger, a *asked) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.last, l.open = 1, 1
			times := 0
			l.occupied = func() {
				if times++; times == 2 {
					l.open = 0
				}
			}
			return a.Refuse(a.id, failure)
		}, want: "begin refused, begin refused, begin 2, rollback 2"},
		"still open after a loss": {prior: true, kind: requestBegin, answer: func(_ *ledger, a *asked) error {
			return a.reply(refusal(faultTxOpen))
		}, want: "begin refused, begin 2, rollback 2"},
		"no room after a loss":          {prior: true, kind: requestBegin, answer: refused(noRoom), want: "begin refused, begin 2, rollback 2"},
		"an opening that fails at once": {kind: requestBegin, answer: refused(failure), code: failure, want: "begin 1, rollback 1"},
		"a commit without room":         {kind: requestCommit, answer: refused(noRoom), want: "rollback 1, begin 2, rollback 2"},
		"a commit that fails":           {kind: requestCommit, answer: refused(failure), want: "rollback 1, begin 2, rollback 2"},
		"a commit that fails at once":   {kind: requestCommit, answer: refused(failure), code: failure, want: "rollback 1, begin 2, rollback 2"},
		"a commit that only a rollback can follow": {kind: requestCommit, answer: func(l *ledger, a *asked) error {
			l.commit = func(*asked) (any, error) { return refusal(faultRollbackOnly), nil }
			return l.answer(a)
		}, want: "commit 1, rollback 1, begin 2, rollback 2"},
		"a commit that is carried out":  {kind: requestCommit, answer: (*ledger).answer, want: "commit 1, begin 2, rollback 2"},
		"a rollback without room":       {kind: requestRollback, answer: refused(noRoom), want: "rollback 1, begin 2, rollback 2"},
		"a rollback that fails":         {kind: requestRollback, answer: refused(failure), want: "rollback 1, begin 2, rollback 2"},
		"a rollback that fails at once": {kind: requestRollback, answer: refused(failure), code: failure, want: "rollback 1, begin 2, rollback 2"},
	} {
		t.Run(name, func(t *testing.T) {
			// A rollback has two seconds in any case.
			t.Parallel()
			d := newDatabase("name")
			l := playTransactions(d)
			reached := make(chan struct{}, 1)
			var waiting *asked
			prior := test.prior
			d.answer = func(a *asked) error {
				if prior && a.kind == requestBegin {
					prior = false
					l.mu.Lock()
					l.last, l.open = 1, 1
					l.occupied = func() { l.open = 0 }
					l.mu.Unlock()
					return a.Refuse(a.id, failure)
				}
				switch {
				case a.kind == test.kind && waiting == nil:
					waiting = a
					reached <- struct{}{}
					if test.code != "" {
						return test.answer(l, a)
					}
					return nil
				case a.kind == requestExecute:
					// The word that the late answer can go.
					return errors.Join(test.answer(l, waiting), a.reply(batch(m(1, []any{}))))
				}
				return l.answer(a)
			}
			client, _ := start(t, d)
			if test.prior {
				_, err := client.Begin(patient(t), "app")
				wantError(t, name, err, failure, shamir.NotApplied)
			}
			var tx *shamir.Tx
			if test.kind != requestBegin {
				tx = mustBegin(t, client)
			}
			ctx, cancel := context.WithCancel(patient(t))
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				var err error
				switch test.kind {
				case requestBegin:
					_, err = client.Begin(ctx, "app")
				case requestCommit:
					_, err = tx.Commit(ctx)
				case requestRollback:
					err = tx.Rollback(ctx)
				}
				ended <- err
			}()
			peer.Soon(t, "the request at the server", reached)
			code, outcome := test.code, shamir.NotApplied
			if test.kind == requestCommit {
				outcome = shamir.OutcomeUnknown
			}
			if code == "" {
				code = shamir.ErrCanceled
				cancel()
			}
			wantError(t, name, peer.Soon(t, "the end of the call", ended), code, outcome)
			before := len(d.seen())
			if test.code == "" {
				if _, err := client.Execute(patient(t), "app", inBatch["read"]); err != nil {
					t.Fatal(err)
				}
			}
			if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			seen := slices.DeleteFunc(d.seen()[before:], func(event string) bool { return event == "read main" })
			if got := strings.Join(seen, ", "); got != test.want {
				t.Errorf("the server saw %q, want %q", got, test.want)
			}
		})
	}
}

// A rollback does not wait for the batch that it is to stop. The server ends the batch
// with the transaction, or comes to its end when it has begun already.
func TestARollbackBesideABatch(t *testing.T) {
	for name, succeeds := range map[string]bool{"refused": false, "carried out": true} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			reached := make(chan struct{}, 1)
			var waiting *asked
			d.answer = func(a *asked) error {
				switch {
				case a.kind == requestInTx:
					waiting = a
					reached <- struct{}{}
					return nil
				case a.kind != requestRollback || waiting == nil:
					return l.answer(a)
				}
				both := []*asked{a, waiting}
				if waiting = nil; succeeds {
					slices.Reverse(both)
				}
				return errors.Join(l.answer(both[0]), l.answer(both[1]))
			}
			client, _ := start(t, d)
			tx := mustBegin(t, client)
			failed := make(chan error, 1)
			go func() {
				results, err := tx.Execute(patient(t), inBatch["write"])
				if succeeds != (results != nil) {
					err = errors.Join(err, fmt.Errorf("the results are %v", results))
				}
				failed <- err
			}()
			peer.Soon(t, "the batch at the server", reached)
			if err := tx.Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			err := peer.Soon(t, "the end of the batch", failed)
			if !succeeds {
				if failure := wantError(t, "the batch", err, shamir.ErrTransactionNotFound, shamir.NotApplied); !strings.Contains(failure.Message, "was rolled back") {
					t.Errorf("the error does not say why: %v", failure)
				}
			} else if err != nil {
				t.Error(err)
			}
			// Whatever the batch has said, nothing is in effect.
			_, err = tx.Commit(patient(t))
			if failure := wantError(t, "a commit after that", err, shamir.ErrTransactionNotFound, shamir.NotApplied); !strings.Contains(failure.Message, "nothing of it is in effect") {
				t.Errorf("the error does not say what is left: %v", failure)
			}
			if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
				t.Error(err)
			}
			want := []string{"begin 1", "read main", "rollback 1", "batch in 1", "begin 2", "rollback 2"}
			if succeeds {
				want[2], want[3] = want[3], want[2]
			}
			wantSeen(t, d, want...)
		})
	}
}

// The commit was at work, so the rollback has left the end to it. But it was never sent, so the
// transaction is rolled back after all: here by the next one, because there is no place before.
func TestARollbackBesideACommitThatIsNotSent(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	reached, release := make(chan struct{}, 1), make(chan struct{})
	d.answer = func(a *asked) error {
		if a.kind == requestExecute {
			reached <- struct{}{}
			peer.Held(release)
		}
		return l.answer(a)
	}
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Requests: 2}))
	tx := mustBegin(t, client)
	read, failed := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := client.Execute(patient(t), "app", inBatch["read"])
		read <- err
	}()
	peer.Soon(t, "the request that takes the place", reached)
	ctx, cancel := context.WithCancel(patient(t))
	defer cancel()
	go func() {
		_, err := tx.Commit(ctx)
		failed <- err
	}()
	wantWaiting(t, "exchange.(*Exchange).DoLate", 1)
	if err := tx.Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "read main")
	cancel()
	failure := wantError(t, "the commit", peer.Soon(t, "the end of the commit", failed), shamir.ErrCanceled, shamir.NotApplied)
	if failure.Retryable {
		t.Error("the error says that another commit may succeed")
	}
	close(release)
	if err := peer.Soon(t, "the other request", read); err != nil {
		t.Error(err)
	}
	_, err := tx.Commit(patient(t))
	wantError(t, "another commit", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "read main", "rollback 1", "begin 2", "rollback 2")
}

// When a rollback can not be sent, because every place of the connection is taken, the next
// transaction begins with it.
func TestARollbackWithoutAPlace(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	reached, release := make(chan struct{}, 1), make(chan struct{})
	d.answer = func(a *asked) error {
		if a.kind == requestExecute {
			reached <- struct{}{}
			peer.Held(release)
		}
		return l.answer(a)
	}
	client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Requests: 2}))
	tx := mustBegin(t, client)
	read := make(chan error, 1)
	go func() {
		_, err := client.Execute(patient(t), "app", inBatch["read"])
		read <- err
	}()
	peer.Soon(t, "the request that takes the place", reached)
	ended, cancel := context.WithCancel(patient(t))
	cancel()
	wantError(t, "a rollback without a place", tx.Rollback(ended), shamir.ErrCanceled, shamir.NotApplied)
	close(release)
	if err := peer.Soon(t, "the other request", read); err != nil {
		t.Error(err)
	}
	if err := mustBegin(t, client).Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "begin 1", "read main", "rollback 1", "begin 2", "rollback 2")
}

// The end of a context stops Transact at every step, and leaves nothing open.
func TestTransactWithAnEndedContext(t *testing.T) {
	for name, test := range map[string]struct {
		before bool
		// fault is that of the commit.
		fault int
		code  shamir.Code
		want  []string
	}{
		"before":                {before: true, code: shamir.ErrCanceled},
		"within the function":   {code: shamir.ErrCanceled, want: []string{"begin 1", "rollback 1"}},
		"after a conflict only": {fault: faultConflict, code: shamir.ErrTransactionConflict, want: []string{"begin 1", "commit 1"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			l := playTransactions(d)
			client, _ := start(t, d)
			ctx, cancel := context.WithCancel(patient(t))
			defer cancel()
			l.mu.Lock()
			l.commit = func(*asked) (any, error) { return aborted(1, test.fault), nil }
			l.mu.Unlock()
			if test.before {
				cancel()
			}
			runs := 0
			_, err := shamir.Transact(ctx, client, "app", func(ctx context.Context, tx *shamir.Tx) error {
				runs++
				if test.fault == 0 {
					cancel()
					return nil
				}
				// The context ends once the commit is answered, before another try.
				_, err := tx.Commit(ctx)
				cancel()
				return err
			}, shamir.TxRepeats(3))
			wantError(t, name, err, test.code, shamir.NotApplied)
			if test.before != (runs == 0) || runs > 1 {
				t.Errorf("the function has run %d times", runs)
			}
			wantSeen(t, d, test.want...)
		})
	}
}

// What a transaction says of itself when the connection is lost.
func TestWhatIsLeftOfATransaction(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	batches := 0
	l.batch = func(a *asked) (any, error) {
		if batches++; batches%2 == 0 {
			return cutNow(a)
		}
		return nil, nil
	}
	client, _ := start(t, d)
	for _, test := range []struct {
		first query.Batch
		says  string
	}{
		{inBatch["write"], "nothing of it is in effect"},
		{query.NewBatch().Add("a", ddl.CreateTable("new")), "only its administrative operations are in effect"},
	} {
		tx := mustBegin(t, client)
		if _, err := tx.Execute(patient(t), test.first); err != nil {
			t.Fatal(err)
		}
		_, err := tx.Execute(patient(t), inBatch["read"])
		if failure := wantError(t, "a read that is cut", err, shamir.ErrConnection, shamir.NotApplied); failure.Retryable {
			t.Error("the same request can not succeed in a transaction that is gone")
		}
		_, err = tx.Execute(patient(t), inBatch["read"])
		if failure := wantError(t, "another one", err, shamir.ErrTransactionNotFound, shamir.NotApplied); !strings.Contains(failure.Message, test.says) {
			t.Errorf("the error does not say that %s: %v", test.says, failure)
		}
	}
}

// Close ends what is open, and each of them says so.
func TestCloseWithATransactionAndACursor(t *testing.T) {
	d := newDatabase("name")
	l := playTransactions(d)
	s := playCursors(d, []string{"Ada"}, []string{"Bo"})
	d.answer = func(a *asked) error {
		if a.kind == requestBegin {
			return l.answer(a)
		}
		return s.answer(a)
	}
	client, server := start(t, d)
	tx, cursor := mustBegin(t, client), mustOpen(t, client)
	if err := client.Close(patient(t)); err != nil {
		t.Error(err)
	}
	names, err := readAll(patient(t), cursor)
	if wantError(t, "the cursor", err, shamir.ErrClosed, shamir.NotApplied); names != "Ada " {
		t.Errorf("the cursor gives %q", names)
	}
	_, err = tx.Commit(patient(t))
	wantError(t, "the transaction", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	if err := tx.Rollback(patient(t)); err != nil {
		t.Error(err)
	}
	_, err = client.Begin(patient(t), "app")
	wantError(t, "another transaction", err, shamir.ErrClosed, shamir.NotApplied)
	if got := server.Events(); !slices.Equal(got, []string{"key", "logout"}) {
		t.Errorf("the server saw %q", got)
	}
	wantNoGoroutines(t)
}

// The program gets no cursor when the first page can not be named, so the client ends it on the
// server.
func TestACursorWhoseRowsHaveNoNames(t *testing.T) {
	d := newDatabase("name")
	s := playCursors(d, []string{"Ada"}, []string{"Bo"})
	s.own = func(a *asked) (any, error) {
		if a.kind != requestCreateCursor {
			return nil, nil
		}
		return m(replyPage, m(0, shelfID, 1, m(1, []any{row(someID, uint64(99), "a field without a name")}), 2, true)), nil
	}
	client, _ := start(t, d)
	_, err := client.Cursor(patient(t), "app", query.From("users"))
	wantError(t, "a page without names", err, shamir.ErrProtocol, shamir.Applied)
	wantLast(t, d, "open 7", "read main", "cancel 7")
}

// echo gives the records of an insert back, as the server stores them.
func echo(a *asked) error {
	number, members := a.operation()
	records, _ := member(members, 2).([]any)
	if number != opInsert || len(records) == 0 {
		return fmt.Errorf("the request %d is no insert of records", number)
	}
	rows := make([]any, len(records))
	for i, record := range records {
		rows[i] = m(recordFull, m(0, record, 1, someID))
	}
	return a.reply(batch(m(1, rows)))
}

type (
	class string
	digit uint8
	stage struct {
		City string    `shamir:"city"`
		Days *int32    `shamir:"days"`
		At   time.Time `shamir:"at"`
	}
	travel struct {
		Stages []stage `shamir:"stages"`
		Next   *travel `shamir:"next"`
	}
	// traveller has a field of each type.
	traveller struct {
		travel
		ID       value.RecordID       `shamir:"_id"`
		Name     string               `shamir:"name"`
		Nick     string               `shamir:"nick,nullzero"`
		Phone    string               `shamir:"phone,omitzero"`
		Active   bool                 `shamir:"active"`
		Age      *int                 `shamir:"age"`
		Small    int8                 `shamir:"small"`
		Most     uint64               `shamir:"most"`
		Wait     time.Duration        `shamir:"wait"`
		Class    class                `shamir:"class"`
		Score    float64              `shamir:"score"`
		Share    float32              `shamir:"share"`
		Balance  value.Decimal        `shamir:"balance"`
		Huge     big.Int              `shamir:"huge"`
		Host     netip.Addr           `shamir:"host"`
		Friend   *value.RecordID      `shamir:"friend"`
		Key      []byte               `shamir:"key"`
		Digest   [2]byte              `shamir:"digest"`
		Digits   [2]digit             `shamir:"digits"`
		Classes  []class              `shamir:"classes"`
		Pair     [2]float64           `shamir:"pair"`
		Counts   map[class]int64      `shamir:"counts"`
		Moments  map[string]time.Time `shamir:"moments"`
		List     value.List           `shamir:"list"`
		Anything any                  `shamir:"anything"`
		Rest     map[string]any       `shamir:",rest"`
	}
)

// A struct that is written is read as it was, whatever stands in it.
func TestStructsThereAndBack(t *testing.T) {
	d := newDatabase()
	d.answer = echo
	client, _ := start(t, d)
	id, err := value.ParseRecordID(someID)
	if err != nil {
		t.Fatal(err)
	}
	age, days, at := 37, int32(-3), time.Date(2026, time.March, 1, 9, 30, 0, 1, time.UTC)
	full := traveller{
		travel: travel{Stages: []stage{{City: "Paris", Days: &days, At: at}, {}}, Next: &travel{Next: &travel{}}},
		Name:   "Ada", Nick: "a", Phone: "1", Active: true, Age: &age, Small: math.MinInt8, Most: math.MaxUint64, Wait: -time.Second,
		Class: "first", Score: 5, Share: 0.1, Balance: "12.50", Huge: *big.NewInt(math.MinInt64), Host: netip.MustParseAddr("10.0.0.1"),
		Friend: &id, Key: []byte{0, 255}, Digest: [2]byte{1, 2}, Digits: [2]digit{3, 4}, Classes: []class{"a", ""}, Pair: [2]float64{0.5, 1},
		Counts: map[class]int64{"$i64": 1, "b": 2}, Moments: map[string]time.Time{"end": at}, List: value.List{int64(1), "b", nil},
		Anything: map[string]any{"list": []any{int64(1), 1.5, uint64(math.MaxUint64), []byte{1}, map[string]any{"$map": true}}},
		Rest:     map[string]any{"more": []any{}, "none": nil},
	}
	empty := traveller{Balance: "0", Rest: map[string]any{}}
	hollow := traveller{
		travel: travel{Stages: []stage{}}, Balance: "0", Friend: new(value.RecordID), Key: []byte{}, Classes: []class{},
		Counts: map[class]int64{}, Moments: map[string]time.Time{}, List: value.List{}, Anything: []any{}, Rest: map[string]any{},
	}
	given := []traveller{full, empty, hollow}
	got, err := shamir.Fetch[[]traveller](patient(t), client, "app", query.Insert("travellers", given))
	if err != nil {
		t.Fatal(err)
	}
	for i := range given {
		given[i].ID = id
		if i >= len(got) || !reflect.DeepEqual(got[i], given[i]) {
			t.Errorf("record %d:\ngot  %+v\nwant %+v", i, got, given[i])
		}
	}
	// The mistake is placed before anything is sent.
	given[1].ID, given[0].ID, given[1].Balance = value.RecordID{}, value.RecordID{}, ""
	_, err = client.Run(patient(t), "app", query.Insert("travellers", given))
	if failure := wantError(t, "a wrong record", err, shamir.ErrInvalid, shamir.NotApplied); failure.Place != `operation "result": record 1: "balance"` {
		t.Errorf("the mistake is at %q", failure.Place)
	}
}

func FuzzStruct(f *testing.F) {
	type fuzzed struct {
		Text   string           `shamir:"text"`
		Kept   string           `shamir:"kept,omitzero"`
		Null   class            `shamir:"null,nullzero"`
		Number int64            `shamir:"number"`
		Short  *int16           `shamir:"short"`
		Count  uint32           `shamir:"count"`
		Float  float64          `shamir:"float"`
		Single float32          `shamir:"single"`
		Data   []byte           `shamir:"data"`
		Flag   bool             `shamir:"flag"`
		List   []class          `shamir:"list"`
		Map    map[string]int64 `shamir:"map"`
		Any    any              `shamir:"any"`
		Rest   map[string]any   `shamir:",rest"`
	}
	d := newDatabase()
	d.answer = echo
	client, _ := start(f, d)
	f.Add("Ada", int64(37), 2.5, []byte{0, 255}, true)
	f.Add("", int64(math.MinInt64), math.Copysign(0, -1), []byte(nil), false)
	f.Add("0", int64(0), math.Copysign(0, -1), []byte{}, true)
	f.Add("\xff", int64(math.MaxInt64), 1e300, []byte{}, true)
	f.Fuzz(func(t *testing.T, text string, number int64, float float64, data []byte, flag bool) {
		short := int16(number)
		given := fuzzed{
			Text: text, Kept: text, Null: class(text), Number: number, Short: &short, Count: uint32(number), Float: float, Single: float32(float),
			Data: data, Flag: flag, List: []class{class(text)}, Map: map[string]int64{"$i64": number}, Any: []any{number, text, float, data},
			Rest: map[string]any{"more": text, "flag too": flag},
		}
		if data == nil {
			// In an any it is empty bytes, as in a map.
			given.Any = nil
		}
		got, err := shamir.Fetch[fuzzed](patient(t), client, "app", query.Insert("fuzzed", given))
		if single := float64(given.Single); !utf8.ValidString(text) || math.IsNaN(single) || math.IsInf(single, 0) {
			wantError(t, "a value without a form", err, shamir.ErrInvalid, shamir.NotApplied)
			return
		}
		if err != nil || !reflect.DeepEqual(got, given) {
			t.Fatalf("got  %+v, %v\nwant %+v", got, err, given)
		}
		// Zero and minus zero are equal, and not the same.
		floats := map[string][2]float64{"float": {got.Float, float}, "single": {float64(got.Single), float64(given.Single)}}
		if data != nil {
			floats["float in an any"] = [2]float64{got.Any.([]any)[2].(float64), float}
		}
		for name, pair := range floats {
			if math.Float64bits(pair[0]) != math.Float64bits(pair[1]) {
				t.Errorf("the %s %v became %v", name, pair[1], pair[0])
			}
		}
	})
}
