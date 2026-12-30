// Package client_test runs the public client against a server within the test.
package client_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of wire-dictionary.json.
const (
	requestExecute      = 2
	requestCreateCursor = 17
	requestFetchNext    = 18

	replyBatch = 3
	replyError = 14

	opFrom      = 0
	opDump      = 60
	opTouch     = 61
	recordNames = 21
	recordFull  = 22

	faultInvalid       = 0
	faultUnknownID     = 1
	faultDictionary    = 2
	faultValidation    = 6
	faultDenied        = 3
	faultUnique        = 7
	faultInternal      = 10
	faultConflict      = 15
	faultReopen        = 17
	faultCursorExpired = 34
	faultBusy          = 70
)

// pong is the reply to a ping, and pingBody the ping.
var (
	pong     = []byte{0x00}
	pingBody = []byte{0x00}
)

func m(pairs ...any) msgpack.Map {
	out := msgpack.Map{}
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, msgpack.Entry{Key: unsigned(pairs[i]), Value: unsigned(pairs[i+1])})
	}
	return out
}

// unsigned lets a test write 3 for the uint64 that the wire has.
func unsigned(v any) any {
	if number, ok := v.(int); ok {
		return uint64(number)
	}
	return v
}

func member(v any, number int) any {
	entries, _ := v.(msgpack.Map)
	for _, entry := range entries {
		if entry.Key == any(uint64(number)) {
			return entry.Value
		}
	}
	return nil
}

// repository is one instance of a repository.
type repository struct {
	incarnation [16]byte
	names       []string
}

func (r *repository) id(name string) uint64 { return uint64(slices.Index(r.names, name) + 1) }

// register gives the id of a name, as a new writer would get it.
func (r *repository) register(name string) uint64 {
	if r.id(name) == 0 {
		r.names = append(r.names, name)
	}
	return r.id(name)
}

// database plays the dictionaries of one database, `app`, and leaves the rest to answer.
type database struct {
	// answer gives the reply to what is no operation of a dictionary. It runs on the
	// goroutine of the connection.
	answer func(a *asked) error
	// before, if it is set, runs before an operation of a dictionary. An error ends the
	// connection.
	before func(a *asked, event string) error

	mu    sync.Mutex
	repos map[string]*repository
	// refuse is the fault of every registration, when it is not zero.
	refuse int
	events []string
	made   byte
}

// asked is one request.
type asked struct {
	*peer.Session
	id   uint32
	kind uint64
	// members are those of the request.
	members any
	db      *database
}

func newDatabase(names ...string) *database {
	d := &database{repos: map[string]*repository{}}
	d.replace("main", names...)
	return d
}

// replace puts another instance in the place of a repository.
func (d *database) replace(name string, names ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.made++
	d.repos[name] = &repository{incarnation: [16]byte{15: d.made}, names: names}
}

func (d *database) note(event string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, event)
}

// seen are the events so far: "read main", "register main a b", and what the answers note.
func (d *database) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.events)
}

// id gives the id of a name in `main`.
func (d *database) id(name string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.repos["main"].register(name)
}

func (d *database) refuseNames(fault int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refuse = fault
}

// Handle is for peer.Server.
func (d *database) Handle(s *peer.Session, r peer.Request) error {
	if string(r.Body) == string(pingBody) {
		d.note("ping")
		return s.Reply(r.ID, pong)
	}
	decoded, err := wire.DecodeRequest(r.Body)
	if err != nil {
		return err
	}
	entries, _ := decoded.(msgpack.Map)
	if len(entries) != 1 {
		return fmt.Errorf("a request without members: %v", decoded)
	}
	a := &asked{Session: s, id: r.ID, kind: entries[0].Key.(uint64), members: entries[0].Value, db: d}
	if a.kind == requestExecute {
		queries, _ := member(a.batch(), 7).(msgpack.Map)
		if len(queries) == 1 {
			operation, _ := member(queries[0].Value, 0).(msgpack.Map)
			if kind := operation[0].Key; kind == any(uint64(opDump)) || kind == any(uint64(opTouch)) {
				return d.ofNames(a, kind == any(uint64(opTouch)), operation[0].Value)
			}
		}
	}
	if stale := d.stale(a); stale != nil {
		return a.reply(stale)
	}
	d.mu.Lock()
	answer := d.answer
	d.mu.Unlock()
	if answer == nil {
		return a.reply(batch(m(1, []any{})))
	}
	return answer(a)
}

// swap changes how requests are answered while the server is at work.
func (d *database) swap(answer func(a *asked) error) (before func(a *asked) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	before, d.answer = d.answer, answer
	return before
}

// ofNames answers an operation of a dictionary.
func (d *database) ofNames(a *asked, registers bool, operation any) error {
	name, _ := member(operation, 0).(string)
	event, names := "read "+name, []any(nil)
	if registers {
		event = "register " + name
		names, _ = member(operation, 1).([]any)
		for _, name := range names {
			event += " " + name.(string)
		}
	}
	if d.before != nil {
		if err := d.before(a, event); err != nil {
			return err
		}
	}
	return a.reply(d.answerNames(event, registers, name, names, operation))
}

func (d *database) answerNames(event string, registers bool, name string, names []any, operation any) any {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, event)
	repo := d.repos[name]
	if repo == nil {
		return refusal(faultInvalid)
	}
	if fence, given := member(operation, 2).([]byte); given && string(fence) != string(repo.incarnation[:]) {
		return refusal(faultDictionary)
	}
	entries, kind := []any{}, opDump
	switch since, isDelta := member(operation, 1).(uint64); {
	case registers && d.refuse != 0:
		return refusal(d.refuse)
	case registers:
		kind = opTouch
		for _, name := range names {
			entries = append(entries, repo.register(name.(string)))
		}
	default:
		for i, name := range repo.names {
			if id := uint64(i + 1); !isDelta || id > since {
				entries = append(entries, []any{id, name})
			}
		}
	}
	return batch(m(1, []any{m(recordNames, m(0, kind, 1, repo.incarnation[:], 2, len(repo.names), 3, entries))}))
}

// stale refuses a request with the dictionary of a former instance, before anything runs.
func (d *database) stale(a *asked) any {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, item := range a.scopes() {
		scope := item.([]any)
		repo := d.repos[scope[0].(string)]
		if repo == nil || string(scope[1].([]byte)) != string(repo.incarnation[:]) {
			d.events = append(d.events, "stale "+scope[0].(string))
			return refusal(faultDictionary)
		}
	}
	return nil
}

func (a *asked) batch() any { return member(a.members, 2) }

func (a *asked) scopes() []any {
	var scopes any
	switch a.kind {
	case requestExecute:
		scopes = member(a.batch(), 13)
	case requestCreateCursor:
		scopes = member(a.members, 4)
	}
	list, _ := scopes.([]any)
	return list
}

// batchID tells the requests of one test apart.
func (a *asked) batchID() uint64 {
	id, _ := member(a.batch(), 0).(uint64)
	return id
}

func (a *asked) reply(tree any) error {
	body, err := msgpack.Encode(tree)
	if err != nil {
		// An error would only end the connection, and the test would take that for a cut.
		panic(fmt.Sprintf("the test makes a reply that can not be written: %v", err))
	}
	return a.Reply(a.id, body)
}

// batch is the reply to a batch with one result for each of its operations.
func batch(results ...any) any {
	bySlot, plan := msgpack.Map{}, []any{}
	for i, result := range results {
		bySlot = append(bySlot, msgpack.Entry{Key: uint64(i), Value: result})
		plan = append(plan, uint64(i))
	}
	return m(replyBatch, m(0, m(0, 1, 1, bySlot, 2, []any{plan}, 4, 5)))
}

func refusal(code int) any { return m(replyError, m(0, code)) }

const someID = "8C2kCzsB2fJy9MiZos1mS"

// row is a stored record: {id of a field: value}.
func row(id string, fields ...any) any {
	record := msgpack.Map{}
	for i := 0; i < len(fields); i += 2 {
		record = append(record, msgpack.Entry{Key: ids.FieldKey(fields[i].(uint64)), Value: unsigned(fields[i+1])})
	}
	return m(recordFull, m(0, msgpack.Packed{Value: record}, 1, id))
}

// patience is how long a test waits for what must happen. It passes only when something is
// broken.
const patience = 20 * time.Second

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	return ctx
}

// serve starts a server with these answers, over TCP without TLS.
func serve(t testing.TB, d *database, change ...func(s *peer.Server)) (*peer.Server, string) {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = d.Handle
	for _, change := range change {
		change(server)
	}
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	return server, l.Endpoint.String()
}

// open connects with the login key: no Argon2id for each test.
func open(t testing.TB, server *peer.Server, addr string, options ...shamir.Option) *shamir.Client {
	t.Helper()
	options = append([]shamir.Option{shamir.WithPin(shamir.Pin(server.Pin()))}, options...)
	client, err := shamir.Open(patient(t), addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()), options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })
	return client
}

func start(t testing.TB, d *database, options ...shamir.Option) (*shamir.Client, *peer.Server) {
	t.Helper()
	server, addr := serve(t, d)
	return open(t, server, addr, options...), server
}

func wantSeen(t testing.TB, d *database, want ...string) {
	t.Helper()
	if got := d.seen(); !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

// wantError checks the code and the outcome of an error, and that it says something.
func wantError(t testing.TB, what string, err error, code shamir.Code, outcome shamir.Outcome) *shamir.Error {
	t.Helper()
	var failure *shamir.Error
	switch {
	case !errors.As(err, &failure):
		t.Errorf("%s: got %v, want a *shamir.Error with %s", what, err, code)
		return &shamir.Error{Code: "none", Message: "there was no *shamir.Error"}
	case !errors.Is(err, code) || failure.Outcome != outcome:
		t.Errorf("%s: got %v, want %s with the outcome %s", what, err, code, outcome)
	case failure.Code == "" || failure.Message == "":
		t.Errorf("%s: the error says nothing: %#v", what, failure)
	}
	return failure
}
