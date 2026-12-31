package client_test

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
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
	"github.com/shamir-db/shamir-db-go/value"
)

func users(field string) query.Query {
	return query.From("users").Where(query.Field(field).Eq("Ada"))
}

func TestRowsHaveTheirNames(t *testing.T) {
	d := newDatabase("name", "address", "city")
	d.answer = func(a *asked) error {
		address := msgpack.Map{{Key: []byte{3}, Value: "Paris"}}
		return a.reply(batch(m(1, []any{row(someID, uint64(1), "Ada", uint64(2), address)})))
	}
	client, _ := start(t, d)
	result, err := client.Run(patient(t), "app", users("name"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0].ID.String() != someID || result.Rows[0].Fields["name"] != "Ada" {
		t.Fatalf("got %+v", result.Rows)
	}
	if inner, _ := result.Rows[0].Fields["address"].(map[string]any); inner["city"] != "Paris" || len(result.Rows[0].Fields) != 2 {
		t.Errorf("the fields are %v", result.Rows[0].Fields)
	}
	// One reading was enough, and the next request needs none.
	if _, err := client.Run(patient(t), "app", users("city")); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d, "read main")
}

// The names that a grant brings are not asked for.
func TestNamesOfTheGrant(t *testing.T) {
	d := newDatabase("name")
	server, addr := serve(t, d, func(s *peer.Server) {
		s.Dictionaries = []frame.Dictionary{{
			Database: "app", Repo: "main", Incarnation: d.repos["main"].incarnation, Watermark: 1, Complete: true,
			Entries: []frame.DictionaryEntry{{ID: 1, Name: "name"}},
		}}
	})
	client := open(t, server, addr)
	if _, err := client.Run(patient(t), "app", users("name")); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d)
	// One that is newer is looked for from there on.
	if _, err := client.Run(patient(t), "app", users("age")); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d, "read main")
}

// A name that nobody has written matches nothing. A read does not make it.
func TestAReadRegistersNothing(t *testing.T) {
	d := newDatabase("name")
	var filters []any
	d.answer = func(a *asked) error {
		queries := member(a.batch(), 7).(msgpack.Map)
		d.mu.Lock()
		filters = append(filters, member(member(member(queries[0].Value, 0), opFrom), 2))
		d.mu.Unlock()
		return a.reply(batch(m(1, []any{})))
	}
	client, _ := start(t, d)
	for range 2 {
		result, err := client.Run(patient(t), "app", users("nobody"))
		if err != nil || len(result.Rows) != 0 {
			t.Fatalf("got %+v, %v", result, err)
		}
	}
	// The first reading was that of the whole dictionary, and it began after the request.
	wantSeen(t, d, "read main", "read main")
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, filter := range filters {
		// {0: {0: [id], 1: value}}
		path, _ := member(member(filter, 0), 0).([]any)
		if len(path) != 1 || path[0].(uint64) < 1<<63 {
			t.Errorf("the name has the id %v, which some field may have", path)
		}
	}
}

// Two callers that need the same new name cause one registration.
func TestTwoCallersRegisterOnce(t *testing.T) {
	d := newDatabase("name")
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	d.before = func(_ *asked, event string) error {
		if strings.HasPrefix(event, "register") {
			once.Do(func() { close(reached) })
			peer.Held(release)
		}
		return nil
	}
	client, _ := start(t, d)
	insert := query.Insert("users", map[string]any{"name": "Ada", "age": 37})
	errs := make(chan error, 2)
	run := func() {
		_, err := client.Run(patient(t), "app", insert)
		errs <- err
	}
	go run()
	peer.Soon(t, "the registration at the server", reached)
	go run()
	wantWaiting(t, waitsForNames, 2)
	close(release)
	for range 2 {
		if err := peer.Soon(t, "the answer to a request", errs); err != nil {
			t.Error(err)
		}
	}
	wantSeen(t, d, "read main", "register main age")
}

func TestARefusedName(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		d.note("request")
		return a.reply(batch(m(1, []any{})))
	}
	d.refuseNames(faultDenied)
	client, _ := start(t, d)
	_, err := client.Run(patient(t), "app", query.Insert("users", map[string]any{"name": "Ada", "secret plan": 1}))
	failure := wantError(t, "a name that may not be registered", err, shamir.ErrAccessDenied, shamir.NotApplied)
	if !strings.Contains(failure.Message, `"secret plan"`) || failure.Retryable {
		t.Errorf("the error is %+v", failure)
	}
	// The write was not sent, and a read of the same name goes on.
	wantSeen(t, d, "read main", "register main secret plan")
	if _, err := client.Run(patient(t), "app", users("secret plan")); err != nil {
		t.Error(err)
	}
}

func TestAReplacedRepository(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		d.note("request")
		return a.reply(batch(m(1, []any{row(someID, d.id("name"), "Ada")})))
	}
	client, _ := start(t, d)
	if _, err := client.Run(patient(t), "app", users("name")); err != nil {
		t.Fatal(err)
	}
	// Now `name` has another number, and 1 is `age`.
	d.replace("main", "age", "name")
	result, err := client.Run(patient(t), "app", users("name"))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0].Fields; got["name"] != "Ada" || len(got) != 1 {
		t.Errorf("the fields are %v", got)
	}
	wantSeen(t, d, "read main", "request", "stale main", "read main", "request")
}

// A request is sent once more, not again and again.
func TestARepositoryThatIsAlwaysAnother(t *testing.T) {
	d := newDatabase("name")
	var requests atomic.Int32
	d.answer = func(a *asked) error {
		requests.Add(1)
		return a.reply(refusal(faultDictionary))
	}
	client, _ := start(t, d)
	_, err := client.Run(patient(t), "app", query.Insert("users", map[string]any{"name": "Ada"}))
	wantError(t, "a dictionary that is never right", err, shamir.ErrDictionaryMismatch, shamir.NotApplied)
	if sent := requests.Swap(0); sent != 2 {
		t.Errorf("the request was sent %d times", sent)
	}
	// A function may have run before the refusal of one of its own requests.
	_, err = client.Run(patient(t), "app", query.Call("pay", 40))
	wantError(t, "a function that was refused", err, shamir.ErrDictionaryMismatch, shamir.OutcomeUnknown)
	if sent := requests.Load(); sent != 1 {
		t.Errorf("a function was called %d times", sent)
	}
}

// A call may have run before it was refused for its dictionary, so it is not sent again. The
// dictionary is given up all the same, or every later call would be refused.
func TestACallAfterAReplacedRepository(t *testing.T) {
	d := newDatabase("name")
	client, _ := start(t, d)
	if _, err := client.Run(patient(t), "app", query.Call("pay", 40)); err != nil {
		t.Fatal(err)
	}
	d.replace("main", "other")
	_, err := client.Run(patient(t), "app", query.Call("pay", 40))
	wantError(t, "a call with the former dictionary", err, shamir.ErrDictionaryMismatch, shamir.OutcomeUnknown)
	if _, err := client.Run(patient(t), "app", query.Call("pay", 40)); err != nil {
		t.Errorf("the next call: %v", err)
	}
	wantSeen(t, d, "read main", "stale main", "read main")

	// The server knows an id no more that the client has.
	d.swap(func(a *asked) error { return a.reply(refusal(faultUnknownID)) })
	_, err = client.Run(patient(t), "app", users("other"))
	wantError(t, "an id that the server does not know", err, "unknown_field_id", shamir.NotApplied)
	d.swap(nil)
	if _, err := client.Run(patient(t), "app", users("other")); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "read main", "stale main", "read main", "read main")
}

// A batch that drops a repository and makes it again, or gives its name to another one,
// declares neither: the old one is gone when its last operations run, and nobody knows the
// names of the new one yet.
func TestARepositoryThatTheBatchMakes(t *testing.T) {
	for name, made := range map[string]string{
		"a repository that is made again": `{"create_repo": "main"}`,
		"another one that gets its name":  `{"rename_repo": "other", "to": "main"}`,
	} {
		d := newDatabase("name")
		client, _ := start(t, d)
		if _, err := client.Run(patient(t), "app", users("name")); err != nil {
			t.Fatal(err)
		}
		var scopes atomic.Int32
		d.swap(func(a *asked) error {
			scopes.Store(int32(len(a.scopes())))
			return a.reply(batch(m(1, []any{}), m(1, []any{}), m(1, []any{})))
		})
		again := func(table string) shamir.NamedJSON {
			return shamir.NamedJSON(`{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1, "queries": {
				"a": {"drop_repo": "main", "cascade": true}, "b": ` + made + `, "c": {"create_table": "users"` + table + `}
			}}}`)
		}
		if _, err := client.Do(patient(t), again(`, "retention": {"max_count": 5}`)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if declared := scopes.Load(); declared != 0 {
			t.Errorf("%s: the batch declares %d dictionaries", name, declared)
		}
		_, err := client.Do(patient(t), again(`, "schema": [{"path": ["name"], "type": "string"}]`))
		failure := wantError(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
		if !strings.Contains(failure.Message, `"main"`) {
			t.Errorf("%s: the message is %q", name, failure.Message)
		}
		wantSeen(t, d, "read main")
	}
}

// The server gives the versions of a record their number and time only under names that have
// ids, so this read makes them. A user who may not do that gets the versions without.
func TestAFullHistory(t *testing.T) {
	d := newDatabase("name")
	client, _ := start(t, d)
	history := query.From("users").History()
	result, err := client.Run(patient(t), "app", history)
	if err != nil || result.Unnumbered {
		t.Errorf("got %+v, %v", result, err)
	}
	wantSeen(t, d, "read main", "register main _version _ts")
	if _, err = client.Run(patient(t), "app", history); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d, "read main", "register main _version _ts")

	d = newDatabase("name")
	d.refuseNames(faultDenied)
	client, server := start(t, d)
	for range 2 {
		if result, err = client.Run(patient(t), "app", history); err != nil || !result.Unnumbered {
			t.Errorf("without the right to register: got %+v, %v", result, err)
		}
	}
	// The second time the client looks whether somebody else has made the names, and does
	// not ask for them again.
	wantSeen(t, d, "read main", "register main _version _ts", "read main")
	if result, err = client.Run(patient(t), "app", history.Select(query.Field("name"))); err != nil || result.Unnumbered {
		t.Errorf("a history of one column: got %+v, %v", result, err)
	}

	// The user gets the right, and the next session asks again.
	d.refuseNames(0)
	before := d.swap(func(a *asked) error { return errors.Join(a.Refuse(a.id, "session_expired"), errCut) })
	_, err = client.Run(patient(t), "app", users("name"))
	wantError(t, "a request in a session that is over", err, shamir.ErrSessionExpired, shamir.NotApplied)
	d.swap(before)
	server.ForgetSession()
	if result, err = client.Run(patient(t), "app", history); err != nil || result.Unnumbered {
		t.Errorf("with the right to register: got %+v, %v", result, err)
	}
}

func TestCorruptRecords(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		corrupt := []any{m(0, "users", 1, someID), m(0, "users", 1, someID)}
		return a.reply(batch(m(1, []any{row(someID, uint64(1), "Ada")}, 8, corrupt)))
	}
	client, _ := start(t, d)
	_, err := shamir.Fetch[[]map[string]any](patient(t), client, "app", users("name"))
	if failure := wantError(t, "a result that lacks records", err, shamir.ErrDecode, shamir.Applied); !strings.Contains(failure.Message, "2 records") {
		t.Errorf("the message is %q", failure.Message)
	}
	result, err := client.Run(patient(t), "app", users("name"))
	if err != nil || len(result.Corrupt) != 2 || len(result.Rows) != 1 {
		t.Fatalf("got %+v, %v", result, err)
	}
	if good, err := shamir.Decode[map[string]string](result.Rows[0]); err != nil || good["name"] != "Ada" {
		t.Errorf("the good record is %v, %v", good, err)
	}
}

// Another writer has made a field since the names were read.
func TestAFieldOfAnotherWriter(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		return a.reply(batch(m(1, []any{row(someID, uint64(1), "Ada", d.id("age"), uint64(37))})))
	}
	client, _ := start(t, d)
	result, err := client.Run(patient(t), "app", users("name"))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0].Fields; got["age"] != int64(37) {
		t.Errorf("the fields are %v", got)
	}
	wantSeen(t, d, "read main", "read main")
}

// An id that nobody knows is an error, and the error says that the request has run.
func TestAnUnknownID(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		return a.reply(batch(m(1, []any{row(someID, uint64(99), "Ada")})))
	}
	client, _ := start(t, d)
	_, err := client.Run(patient(t), "app", query.Insert("users", map[string]any{"name": "Ada"}))
	failure := wantError(t, "an id without a name", err, shamir.ErrProtocol, shamir.Applied)
	if !strings.Contains(failure.Message, "99") {
		t.Errorf("the message is %q", failure.Message)
	}
}

// The repository goes between the request and the reading of a new name.
func TestARepositoryThatGoesAfterTheRequest(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		age := d.id("age")
		d.replace("main", "other")
		return a.reply(batch(m(1, []any{row(someID, age, uint64(37))})))
	}
	client, _ := start(t, d)
	_, err := client.Run(patient(t), "app", users("name"))
	wantError(t, "ids of a dictionary that is gone", err, shamir.ErrDictionaryMismatch, shamir.Applied)
}

// What a request drops is not known any more, so the next request asks and is not refused.
func TestADroppedRepository(t *testing.T) {
	d := newDatabase("name")
	d.answer = func(a *asked) error {
		if len(a.scopes()) == 0 {
			d.replace("main", "other", "name")
			d.note("dropped")
		}
		return a.reply(batch(m(1, []any{})))
	}
	client, _ := start(t, d)
	if _, err := client.Run(patient(t), "app", users("name")); err != nil {
		t.Fatal(err)
	}
	drop := shamir.NamedJSON(`{
		"op": "execute", "query_version": 5, "db": "app",
		"batch": {"id": 1, "queries": {"a": {"drop_repo": "main"}}}
	}`)
	if _, err := client.Do(patient(t), drop); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Run(patient(t), "app", users("name")); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, d, "read main", "dropped", "read main")
}

// Only the request that has opened a cursor knows how its rows are named.
func TestPagesOfACursor(t *testing.T) {
	d := newDatabase("name")
	const cursor = 7
	page := func(name string, more bool) any {
		return m(22, m(0, cursor, 1, m(1, []any{row(someID, uint64(1), name)}), 2, more))
	}
	d.answer = func(a *asked) error {
		if a.kind == requestFetchNext {
			return a.reply(page("Kim", false))
		}
		return a.reply(page("Ada", true))
	}
	client, _ := start(t, d)
	reply, err := client.Do(patient(t), query.CreateCursorRequest("app", users("name"), 1))
	if err != nil {
		t.Fatal(err)
	}
	if reply.Cursor != cursor || !reply.More || reply.Page.Rows[0].Fields["name"] != "Ada" {
		t.Errorf("the first page: %+v", reply)
	}
	if reply, err = client.Do(patient(t), query.FetchNextRequest(cursor, 0)); err != nil {
		t.Fatal(err)
	}
	if reply.More || reply.Page.Rows[0].Fields["name"] != "Kim" {
		t.Errorf("the second page: %+v", reply)
	}
	// The cursor is at its end, so nothing is remembered of it. To close it is no error.
	_, err = client.Do(patient(t), query.FetchNextRequest(cursor, 0))
	wantError(t, "a page of a cursor at its end", err, shamir.ErrCursorNotFound, shamir.NotApplied)
	reply, err = client.Do(patient(t), query.CancelCursorRequest(cursor))
	if err != nil || reply.Kind != "cursor_closed" || reply.Members["cursor_id"] != int64(cursor) {
		t.Errorf("closing a cursor at its end: %+v, %v", reply, err)
	}
	text, err := client.DoNamed(patient(t), []byte(`{"op": "cancel_cursor", "cursor_id": 7}`))
	if err != nil || string(text) != `{"kind":"cursor_closed","cursor_id":7}` {
		t.Errorf("the same as text: %s, %v", text, err)
	}
}

// The numbers of cursors begin anew when the server does, so an old one may be the number of
// another cursor then.
func TestCursorsOfASession(t *testing.T) {
	d := newDatabase("name")
	var fetched, requests atomic.Int32
	d.answer = func(a *asked) error {
		requests.Add(1)
		if a.kind == requestFetchNext && fetched.Add(1) == 1 {
			return a.reply(refusal(faultCursorExpired))
		}
		return a.reply(m(22, m(0, 7, 1, m(1, []any{}), 2, true)))
	}
	client, server := start(t, d)
	opening, next := query.CreateCursorRequest("app", users("name"), 1), query.FetchNextRequest(7, 0)
	open := func() {
		t.Helper()
		if _, err := client.Do(patient(t), opening); err != nil {
			t.Fatal(err)
		}
	}
	open()
	_, err := client.Do(patient(t), next)
	wantError(t, "a cursor that the server has ended", err, shamir.ErrCursorExpired, shamir.NotApplied)
	_, err = client.Do(patient(t), next)
	wantError(t, "the same once more", err, shamir.ErrCursorNotFound, shamir.NotApplied)
	open()
	if _, err := client.Do(patient(t), next); err != nil {
		t.Error(err)
	}

	before := d.swap(func(a *asked) error { return errors.Join(a.Refuse(a.id, "session_expired"), errCut) })
	_, err = client.Run(patient(t), "app", users("name"))
	wantError(t, "a request in a session that is over", err, shamir.ErrSessionExpired, shamir.NotApplied)
	d.swap(before)
	server.ForgetSession()
	sent := requests.Load()
	_, err = client.Do(patient(t), next)
	wantError(t, "a cursor of the last session", err, shamir.ErrCursorNotFound, shamir.NotApplied)
	// It has ended with its session, and the number may be that of another one now.
	if reply, err := client.Do(patient(t), query.CancelCursorRequest(7)); err != nil || reply.Kind != "cursor_closed" {
		t.Errorf("closing a cursor of the last session: %+v, %v", reply, err)
	}
	if requests.Load() != sent {
		t.Error("the server was asked for a cursor of another session")
	}
}

func TestSubscriptionsAreRefused(t *testing.T) {
	d := newDatabase("name")
	client, _ := start(t, d)
	watch := query.Subscribe(query.Watch("users"))
	_, err := client.Run(patient(t), "app", watch)
	wantError(t, "a subscription", err, shamir.ErrInvalid, shamir.NotApplied)
	_, err = client.Execute(patient(t), "app", query.NewBatch().Add("a", query.SubBatch(query.NewBatch().Add("b", watch))))
	wantError(t, "a subscription inside of a batch", err, shamir.ErrInvalid, shamir.NotApplied)
	wantSeen(t, d)
}

func TestRequestsThatAreWrong(t *testing.T) {
	d := newDatabase()
	client, _ := start(t, d)
	_, err := client.Execute(patient(t), "app", query.NewBatch().Add("a", query.From("")))
	failure := wantError(t, "a mistake of a builder", err, shamir.ErrInvalid, shamir.NotApplied)
	var mistake *query.Error
	if !errors.As(err, &mistake) || failure.Place != mistake.Place || failure.Place == "" {
		t.Errorf("the place is %q: %v", failure.Place, err)
	}
	_, err = client.DoNamed(patient(t), []byte(`{"op": "execute", "query_version": 5, "db": "app", "batch": {"id": 1}}`))
	if failure = wantError(t, "a mistake in a text", err, shamir.ErrInvalid, shamir.NotApplied); failure.Place != "$.batch.queries" {
		t.Errorf("the place is %q", failure.Place)
	}
	_, err = client.Do(patient(t), nil)
	wantError(t, "no request", err, shamir.ErrInvalid, shamir.NotApplied)
	wantSeen(t, d)
}

// shelf plays cursors. Each has the rows of all pages, by their names in the one field `name`,
// and the database notes what it was asked: "open 7", "page of 7", "cancel 7".
type shelf struct {
	d     *database
	pages [][]string
	// own answers in the place of a page, unless it gives nil. An error ends the connection.
	own func(a *asked) (any, error)
	// size is the size of the pages that were asked for, given is how many pages are gone.
	size  atomic.Uint64
	given atomic.Int32
}

const shelfID = 7

func playCursors(d *database, pages ...[]string) *shelf {
	s := &shelf{d: d, pages: pages}
	d.answer = s.answer
	return s
}

func (s *shelf) answer(a *asked) error {
	word := "page of"
	switch a.kind {
	case requestCreateCursor:
		word = "open"
		size, _ := member(a.members, 3).(uint64)
		s.size.Store(size)
		s.given.Store(0)
	case requestFetchNext:
	case requestCancel:
		s.d.note(fmt.Sprintf("cancel %d", member(a.members, 0)))
		return a.reply(m(replyClosed, m(0, shelfID)))
	default:
		return a.reply(batch(m(1, []any{})))
	}
	s.d.note(fmt.Sprintf("%s %d", word, shelfID))
	if s.own != nil {
		if other, err := s.own(a); err != nil {
			return err
		} else if other != nil {
			return a.reply(other)
		}
	}
	return a.reply(s.next())
}

// next is the next page.
func (s *shelf) next(more ...any) any {
	at := int(s.given.Add(1)) - 1
	rows := []any{}
	for _, name := range s.pages[at] {
		rows = append(rows, row(someID, uint64(1), name))
	}
	return m(replyPage, m(0, shelfID, 1, m(append([]any{1, rows}, more...)...), 2, at+1 < len(s.pages)))
}

func mustOpen(t *testing.T, client *shamir.Client, options ...shamir.CursorOption) *shamir.Cursor {
	t.Helper()
	cursor, err := client.Cursor(patient(t), "app", query.From("users"), options...)
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

type named struct {
	Name string `shamir:"name"`
}

// readAll gives the names of the rows, and the error that ends them.
func readAll(ctx context.Context, cursor *shamir.Cursor) (names string, err error) {
	for user, failure := range shamir.Rows[named](ctx, cursor) {
		if err = failure; err == nil {
			names += user.Name + " "
		}
	}
	return names, err
}

func TestRowsOfACursor(t *testing.T) {
	d := newDatabase("name")
	s := playCursors(d, []string{"Ada", "Bo"}, []string{}, []string{"Kim"})
	client, _ := start(t, d)
	cursor := mustOpen(t, client, shamir.PageSize(2))
	if names, err := readAll(patient(t), cursor); names != "Ada Bo Kim " || err != nil {
		t.Errorf("read %q, %v", names, err)
	}
	if size := s.size.Load(); size != 2 {
		t.Errorf("the pages have %d rows", size)
	}
	// The rows are given once, and a loop that expects them again hears of it.
	names, err := readAll(patient(t), cursor)
	wantError(t, "a second loop", err, shamir.ErrInvalid, shamir.NotApplied)
	if err := cursor.Close(patient(t)); err != nil || names != "" {
		t.Errorf("after the end: %q, %v", names, err)
	}
	wantSeen(t, d, "read main", "open 7", "page of 7", "page of 7")
}

// Whoever leaves the loop, or never begins one, ends the cursor on the server.
func TestACursorThatIsLeft(t *testing.T) {
	for name, leave := range map[string]func(ctx context.Context, cursor *shamir.Cursor) error{
		"in the first page": func(ctx context.Context, cursor *shamir.Cursor) error {
			for row, err := range cursor.Rows(ctx) {
				if err != nil || row.Fields["name"] == "Bo" {
					return fmt.Errorf("the loop goes on: %v, %w", row, err)
				}
				if row.Fields["name"] == "Ada" {
					break
				}
			}
			return nil
		},
		"with the end of the context": func(ctx context.Context, cursor *shamir.Cursor) error {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			var last error
			for _, err := range cursor.Rows(ctx) {
				cancel()
				last = err
			}
			if !errors.Is(last, shamir.ErrCanceled) {
				return fmt.Errorf("the loop has ended with %w", last)
			}
			return nil
		},
		"without a loop": func(ctx context.Context, cursor *shamir.Cursor) error { return cursor.Close(ctx) },
	} {
		d := newDatabase("name")
		playCursors(d, []string{"Ada", "Bo"}, []string{"Kim"})
		client, _ := start(t, d)
		cursor := mustOpen(t, client)
		if err := leave(patient(t), cursor); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := cursor.Close(patient(t)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		wantSeen(t, d, "read main", "open 7", "cancel 7")
	}
}

// What is wrong with one row is told, and the others still come.
func TestRowsThatCanNotBeRead(t *testing.T) {
	d := newDatabase("name")
	s := playCursors(d, []string{"Ada"}, []string{"Bo"})
	s.own = func(a *asked) (any, error) {
		if a.kind == requestCreateCursor {
			return s.next(8, []any{m(0, "users", 1, someID)}), nil
		}
		return nil, nil
	}
	client, _ := start(t, d)
	var got []string
	for row, err := range mustOpen(t, client).Rows(patient(t)) {
		if err != nil {
			wantError(t, "a corrupt record", err, shamir.ErrDecode, shamir.Applied)
			got = append(got, "error")
			continue
		}
		got = append(got, row.Fields["name"].(string))
	}
	if want := []string{"Ada", "error", "Bo"}; !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
	type wrong struct {
		Name int `shamir:"name"`
	}
	d, got = newDatabase("name"), nil
	playCursors(d, []string{"Ada"}, []string{"Bo"})
	client, _ = start(t, d)
	for _, err := range shamir.Rows[wrong](patient(t), mustOpen(t, client)) {
		got = append(got, wantError(t, "a text for a number", err, shamir.ErrDecode, shamir.Applied).Place)
	}
	if want := []string{`field "name"`, `field "name"`}; !slices.Equal(got, want) {
		t.Errorf("the errors are at %q, want %q", got, want)
	}
}

// Without one page there would be a gap, so the loop ends with an error, however often the
// client may repeat other requests.
func TestAPageThatIsLost(t *testing.T) {
	for name, own := range map[string]func(a *asked) (any, error){
		"with the connection": func(a *asked) (any, error) {
			a.Cut()
			return nil, errCut
		},
		"refused": func(*asked) (any, error) { return refusal(faultCursorExpired), nil },
	} {
		d := newDatabase("name")
		s := playCursors(d, []string{"Ada"}, []string{"Bo"}, []string{"Kim"})
		s.own = func(a *asked) (any, error) {
			if a.kind == requestCreateCursor {
				return nil, nil
			}
			return own(a)
		}
		client, _ := start(t, d, shamir.WithLimits(shamir.Limits{Retries: 3}))
		names, err := readAll(patient(t), mustOpen(t, client))
		code := shamir.ErrConnection
		if name == "refused" {
			code = shamir.ErrCursorExpired
		}
		if failure := wantError(t, name, err, code, shamir.NotApplied); names != "Ada " || failure.Retryable {
			t.Errorf("%s: read %q, retryable is %v", name, names, failure.Retryable)
		}
		wantSeen(t, d, "read main", "open 7", "page of 7")
	}
}

// A cursor belongs to its session. It goes on when that outlives a connection, and never
// takes a page of the cursor that has its number in another one.
func TestACursorAndItsSession(t *testing.T) {
	for name, forgotten := range map[string]bool{"the session goes on": false, "another session": true} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			s := playCursors(d, []string{"Ada"}, []string{"Bo"})
			client, server := start(t, d)
			cursor := mustOpen(t, client)
			before := d.swap(func(a *asked) error {
				a.Cut()
				return errCut
			})
			_, err := client.Run(patient(t), "app", users("name"))
			wantError(t, "a read that is cut", err, shamir.ErrConnection, shamir.NotApplied)
			d.swap(before)
			if !forgotten {
				if names, err := readAll(patient(t), cursor); names != "Ada Bo " || err != nil {
					t.Errorf("read %q, %v", names, err)
				}
				return
			}
			server.ForgetSession()
			other := mustOpen(t, client)
			sent := s.given.Load()
			names, err := readAll(patient(t), cursor)
			wantError(t, "a cursor of the last session", err, shamir.ErrCursorNotFound, shamir.NotApplied)
			if names != "Ada " || s.given.Load() != sent {
				t.Errorf("read %q, and the server has given %d pages", names, s.given.Load())
			}
			if names, err := readAll(patient(t), other); names != "Ada Bo " || err != nil {
				t.Errorf("the other cursor: read %q, %v", names, err)
			}
		})
	}
}

// Nobody waits any more for the reply that opens a cursor. It is ended all the same.
func TestACursorThatComesLate(t *testing.T) {
	d := newDatabase("name")
	s := playCursors(d, []string{"Ada"}, []string{"Bo"})
	reached := make(chan struct{}, 1)
	var late *asked
	ended := make(chan struct{}, 1)
	d.answer = func(a *asked) error {
		switch a.kind {
		case requestCreateCursor:
			late = a
			reached <- struct{}{}
			return nil
		case requestExecute:
			return errors.Join(s.answer(late), a.reply(batch(m(1, []any{}))))
		case requestCancel:
			ended <- struct{}{}
		}
		return s.answer(a)
	}
	client, _ := start(t, d)
	ctx, cancel := context.WithCancel(patient(t))
	failed := make(chan error, 1)
	go func() {
		_, err := client.Cursor(ctx, "app", query.From("users"))
		failed <- err
	}()
	arrives(t, "the request for a cursor", reached)
	cancel()
	wantError(t, "a cursor that nobody waits for", arrives(t, "the end of the call", failed), shamir.ErrCanceled, shamir.NotApplied)
	if _, err := client.Execute(patient(t), "app", inBatch["read"]); err != nil {
		t.Fatal(err)
	}
	arrives(t, "the end of the cursor", ended)
}

// The server would drop a limit without a word, and refuse the rest later.
func TestCursorsThatAreRefused(t *testing.T) {
	d := newDatabase("name")
	client, _ := start(t, d)
	all := query.From("users").OrderBy(query.Field("name").Asc())
	for name, read := range map[string]query.Query{
		"a limit": all.Limit(5), "an offset": all.Offset(5), "a page": all.Page(1, 5), "a key": all.After("Ada"),
		"another moment": all.AsOf(query.AtVersion(3)), "a history": all.History(), "versions": all.WithVersion(),
	} {
		_, err := client.Cursor(patient(t), "app", read)
		wantError(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
	}
	_, err := client.Cursor(patient(t), "app", all, shamir.PageSize(0))
	wantError(t, "pages without a row", err, shamir.ErrInvalid, shamir.NotApplied)
	_, err = client.DoNamed(patient(t), []byte(`{
		"op": "create_cursor", "query_version": 5, "db": "app", "page_size": 5,
		"query": {"from": "users", "pagination": {"mode": "LimitOffset", "limit": 5}}
	}`))
	wantError(t, "a limit in a text", err, shamir.ErrInvalid, shamir.NotApplied)
	wantSeen(t, d)
}

// playJournal answers `changes_since` with the pages that begin after a version.
func playJournal(d *database, pages map[uint64]any) {
	d.answer = func(a *asked) error {
		number, members := a.operation()
		if number != opChanges {
			return a.reply(batch(m(1, []any{})))
		}
		since, _ := member(members, 0).(uint64)
		d.note(fmt.Sprintf("changes since %d", since))
		page := pages[since]
		if page == nil {
			page = m(0, since, 1, []any{}, 3, 40)
		}
		return a.reply(batch(m(1, []any{m(4, page)})))
	}
}

// commitOf is one commit of the journal by a user with the number 9.
func commitOf(version uint64, changes ...any) any {
	return m(0, "main", 1, version, 2, version+100, 3, m(2, 9), 4, 1000, 5, changes)
}

func recordKey(id string) []byte {
	key, err := value.ParseRecordID(id)
	if err != nil {
		panic(err)
	}
	return key[:]
}

func packed(t *testing.T, fields ...any) any {
	t.Helper()
	record := msgpack.Map{}
	for i := 0; i < len(fields); i += 2 {
		record = append(record, msgpack.Entry{Key: []byte{byte(fields[i].(int))}, Value: fields[i+1]})
	}
	data, err := msgpack.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTheJournal(t *testing.T) {
	d := newDatabase("name")
	key := recordKey(someID)
	put := m(0, "users", 1, key, 2, 0, 3, packed(t, 1, "Ada"))
	removed := m(0, "users", 1, key, 2, 1, 3, nil)
	playJournal(d, map[uint64]any{
		0: m(0, 0, 1, []any{commitOf(3, put, removed), commitOf(5, put)}, 3, 40),
		3: m(0, 3, 1, []any{commitOf(5, put)}, 3, 40),
		5: m(0, 5, 1, []any{commitOf(8, removed)}, 3, 40),
	})
	client, _ := start(t, d)
	journal := client.ChangesSince("app", 0)
	var got []string
	read := func(until uint64) {
		t.Helper()
		for commit, err := range journal.Commits(patient(t)) {
			if err != nil {
				t.Fatal(err)
			}
			if commit.Repo != "main" || commit.Transaction != commit.Version+100 || commit.Actor != (shamir.Actor{Role: "user", ID: 9}) {
				t.Errorf("the commit is %+v", commit)
			}
			text := fmt.Sprint(commit.Version)
			for _, change := range commit.Changes {
				if change.Table != "users" || change.ID.String() != someID {
					t.Errorf("the change is %+v", change)
				}
				text += fmt.Sprintf(" %v %v", change.Kind, change.Fields["name"])
			}
			got = append(got, text)
			if commit.Version == until {
				break
			}
		}
	}
	// A commit at which the loop was left counts as handled, and nothing is asked for twice.
	read(5)
	if position := journal.Position(); position != 5 {
		t.Errorf("after the break the position is %d", position)
	}
	read(0)
	read(0)
	if position := journal.Position(); position != 8 {
		t.Errorf("at the end the position is %d", position)
	}
	want := []string{"3 put Ada delete <nil>", "5 put Ada", "8 delete <nil>"}
	if !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
	wantSeen(t, d, "read main", "changes since 0", "changes since 5", "changes since 8", "changes since 8")

	left := client.ChangesSince("app", 0)
	for commit, err := range left.Commits(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		user, err := shamir.Decode[named](commit.Changes[0])
		if err != nil || user.Name != "Ada" {
			t.Errorf("the record is %+v, %v", user, err)
		}
		if commit.Version == 3 {
			_, err = shamir.Decode[named](commit.Changes[1])
			wantError(t, "a record that was removed", err, shamir.ErrDecode, shamir.Applied)
			break
		}
	}
	// It was left before the end of a page.
	for what, journal := range map[string]*shamir.Journal{"the same journal": left, "another one": client.ChangesSince("app", left.Position())} {
		var next uint64
		for commit, err := range journal.Commits(patient(t)) {
			if err != nil {
				t.Fatal(err)
			}
			if next = commit.Version; next > 0 {
				break
			}
		}
		if next != 5 {
			t.Errorf("%s goes on with the version %d", what, next)
		}
	}
}

func TestJournalCommitTimeBeyondMaxInt64Nanoseconds(t *testing.T) {
	const timestampNS = uint64(9_223_372_036_854_775_809)
	want := time.Unix(9_223_372_036, 854_775_809).UTC()
	d := newDatabase("name")
	commit := m(0, "main", 1, 1, 2, 101, 3, m(2, 9), 4, timestampNS, 5, []any{})
	playJournal(d, map[uint64]any{0: m(0, 0, 1, []any{commit}, 3, 40)})
	client, _ := start(t, d)
	for got, err := range client.ChangesSince("app", 0).Commits(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		if !got.Time.Equal(want) || got.Time.Location() != time.UTC {
			t.Errorf("commit time is %v (%v), want %v (UTC)", got.Time, got.Time.Location(), want)
		}
		return
	}
	t.Fatal("journal did not yield its commit")
}

// The journal does not go back so far, and nothing of what it has left may hide that.
func TestAGapInTheJournal(t *testing.T) {
	d := newDatabase("name")
	playJournal(d, map[uint64]any{2: m(0, 2, 1, []any{commitOf(9)}, 2, 3, 3, 40)})
	client, _ := start(t, d)
	journal := client.ChangesSince("app", 2)
	for range 2 {
		loops := 0
		for commit, err := range journal.Commits(patient(t)) {
			loops++
			failure := wantError(t, "a gap", err, shamir.ErrJournalGap, shamir.NotApplied)
			if gap := failure.Gap; gap == nil || *gap.At != 3 || *gap.VisibleThrough != 40 || commit.Version != 0 {
				t.Errorf("the gap is %+v beside %+v", gap, commit)
			}
		}
		if loops != 1 || journal.Position() != 2 {
			t.Errorf("%d turns, and the position is %d", loops, journal.Position())
		}
	}
	for range client.ChangesSince("app", 7).Commits(patient(t)) {
		t.Error("an empty journal has a commit")
	}
	for range client.ChangesSince("app", 2, shamir.ChangesPage(1)).Commits(patient(t)) {
		for _, err := range journal.Commits(patient(t)) {
			wantError(t, "a loop of another journal", err, shamir.ErrJournalGap, shamir.NotApplied)
			for _, err := range journal.Commits(patient(t)) {
				wantError(t, "a second loop inside of the first", err, shamir.ErrInvalid, shamir.NotApplied)
			}
		}
	}
}
