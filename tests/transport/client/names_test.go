package client_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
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
