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
	"sync/atomic"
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
	client, err = shamir.Open(patient(t), addr, password, shamir.TrustNewServer())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(patient(t)); err != nil {
		t.Error(err)
	}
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
		"a function that has to keep a pin": {addr, password, []shamir.Option{shamir.WithPinFunc(known), shamir.TrustNewServer()}},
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

// As many requests as the server takes at once, answered from the last to the first.
func TestManyRequestsAtOnce(t *testing.T) {
	const count = 32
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
		if err := <-errs; err != nil {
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

// Everything that a client has started ends with Close, also when requests are at work.
func TestCloseWithRequestsAtWork(t *testing.T) {
	d := newDatabase("name")
	reached, release := make(chan struct{}, 1), make(chan struct{})
	d.answer = func(a *asked) error {
		reached <- struct{}{}
		<-release
		return errCut
	}
	server, addr := serve(t, d)
	before := settled()
	client, err := shamir.Open(patient(t), addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()), shamir.WithPin(shamir.Pin(server.Pin())))
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan error, 1)
	go func() {
		_, err := client.Execute(patient(t), "app", inBatch["write"])
		failed <- err
	}()
	<-reached
	// The server is busy and does not confirm the logout.
	ctx, cancel := context.WithTimeout(patient(t), 100*time.Millisecond)
	defer cancel()
	if err := client.Close(ctx); err == nil {
		t.Error("the logout was not confirmed, and Close does not say so")
	}
	wantError(t, "a write at work", <-failed, shamir.ErrClosed, shamir.OutcomeUnknown)
	close(release)
	for end := time.Now().Add(patience); runtime.NumGoroutine() > before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			stacks := make([]byte, 1<<20)
			t.Fatalf("%d goroutines, not %d:\n%s", runtime.NumGoroutine(), before, stacks[:runtime.Stack(stacks, true)])
		}
	}
}

// settled is the number of goroutines when those of earlier tests have left.
func settled() int {
	count := runtime.NumGoroutine()
	for range 100 {
		time.Sleep(time.Millisecond)
		count = min(count, runtime.NumGoroutine())
	}
	return count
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

// A server that has gone without a word is noticed by the ping it does not answer.
func TestASilentServer(t *testing.T) {
	d := newDatabase("name")
	var isGone atomic.Bool
	server, addr := serve(t, d, func(s *peer.Server) {
		s.Handle = func(session *peer.Session, r peer.Request) error {
			if isGone.Load() {
				return nil
			}
			return d.Handle(session, r)
		}
	})
	d.answer = func(a *asked) error {
		isGone.Store(true)
		return nil
	}
	client := open(t, server, addr, shamir.WithLimits(shamir.Limits{Quiet: time.Second, Answer: time.Second}))
	_, err := client.Execute(patient(t), "app", inBatch["write"])
	failure := wantError(t, "a write to a server that is gone", err, shamir.ErrConnection, shamir.OutcomeUnknown)
	if !strings.Contains(failure.Message, "ping") {
		t.Errorf("the message is %q", failure.Message)
	}
	isGone.Store(false)
	d.swap(nil)
	if _, err := client.Execute(patient(t), "app", inBatch["write"]); err != nil {
		t.Errorf("the next request: %v", err)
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
