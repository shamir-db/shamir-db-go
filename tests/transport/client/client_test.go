package client_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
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
func wantWaiting(t *testing.T, function string, count int) {
	t.Helper()
	for end := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		waiting := 0
		for stack := range strings.SplitSeq(stacks(), "\n\n") {
			if strings.Contains(stack, function+"(") {
				waiting++
			}
		}
		switch {
		case waiting == count:
			return
		case time.Now().After(end):
			t.Fatalf("%d goroutines are in %s, want %d", waiting, function, count)
		}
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
