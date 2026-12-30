package dictionary

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

// server plays the dictionary of the repository `main`.
type server struct {
	mu          sync.Mutex
	incarnation byte
	names       []string
	// refuse, if it is set, refuses every request, and refuseNames every registration.
	refuse, refuseNames string
	// before runs when a request arrives.
	before func(ctx context.Context) error
	log    []string
}

var errRefused = errors.New("refused")

func (s *server) send(ctx context.Context, request *named.Request) (any, string, error) {
	if s.before != nil {
		if err := s.before(ctx); err != nil {
			return nil, "", err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	op := request.Operations()[0]
	since, _ := request.Get("batch", "queries", "names", "since").(uint64)
	event := "read all"
	switch {
	case op.Name == "interner_touch":
		event = fmt.Sprintf("register %d", len(op.Registers))
	case since > 0:
		event = fmt.Sprintf("read after %d", since)
	}
	s.log = append(s.log, event)
	declared, _ := request.Get("batch", "queries", "names", "incarnation").([]byte)
	switch {
	case s.refuse != "":
		return nil, s.refuse, errRefused
	case s.refuseNames != "" && op.Name == "interner_touch":
		return nil, s.refuseNames, errRefused
	case len(declared) == 16 && declared[0] != s.incarnation:
		return nil, codeMismatch, errRefused
	}
	incarnation := [16]byte{s.incarnation}
	var receipt msgpack.Map
	if op.Name == "interner_touch" {
		ids := make([]any, len(op.Registers))
		for i, name := range op.Registers {
			if !slices.Contains(s.names, name) {
				s.names = append(s.names, name)
			}
			ids[i] = uint64(slices.Index(s.names, name) + 1)
		}
		receipt = m(0, 61, 1, incarnation[:], 2, len(s.names), 3, ids)
	} else {
		entries := []any{}
		for i := since; i < uint64(len(s.names)); i++ {
			entries = append(entries, []any{i + 1, s.names[i]})
		}
		receipt = m(0, 60, 1, incarnation[:], 2, len(s.names), 3, entries)
	}
	return m(3, m(0, m(1, m(0, m(1, []any{m(21, receipt)}))))), "", nil
}

func m(items ...any) msgpack.Map {
	out := msgpack.Map{}
	for i := 0; i < len(items); i += 2 {
		v := items[i+1]
		if number, ok := v.(int); ok {
			v = uint64(number)
		}
		out = append(out, msgpack.Entry{Key: uint64(items[i].(int)), Value: v})
	}
	return out
}

// opened is a cache that the test closes.
func opened(t *testing.T, s *server) *Cache {
	c := New(s.send)
	t.Cleanup(func() { c.Close(errClosed) })
	return c
}

var errClosed = errors.New("closed")

func (s *server) wantLog(t *testing.T, want ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.log, want) {
		t.Errorf("the server was asked %q, want %q", s.log, want)
	}
	s.log = nil
}

func wanted(use named.Use, names ...string) named.Wanted {
	repo := named.WantedRepo{Repo: "main"}
	for _, name := range names {
		repo.Fields = append(repo.Fields, named.WantedField{Name: name, Use: use})
	}
	return named.Wanted{repo}
}

func resolve(t *testing.T, c *Cache, use named.Use, names ...string) *Scope {
	t.Helper()
	scope, err := c.Resolve(context.Background(), "app", wanted(use, names...))
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func grant(incarnation byte, complete bool, names ...string) []frame.Dictionary {
	d := frame.Dictionary{Database: "app", Repo: "main", Incarnation: [16]byte{incarnation}, Watermark: uint64(len(names)), Complete: complete}
	for i, name := range names {
		d.Entries = append(d.Entries, frame.DictionaryEntry{ID: uint64(i + 1), Name: name})
	}
	return []frame.Dictionary{d}
}

func TestManyCallersAskOnce(t *testing.T) {
	s := &server{incarnation: 1, names: []string{"name"}}
	c := opened(t, s)
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			scope, err := c.Resolve(context.Background(), "app", wanted(named.Write, "name", "age"))
			if err != nil {
				t.Error(err)
				return
			}
			if ids := scope.Names()["main"].IDs; ids["name"] != 1 || ids["age"] != 2 {
				t.Errorf("the ids are %v", ids)
			}
		})
	}
	group.Wait()
	s.wantLog(t, "read all", "register 1")
}

// A name of a read that is not there is looked for once more in the next request, because
// somebody may have made it meanwhile.
func TestNamesThatAreNotThere(t *testing.T) {
	s := &server{incarnation: 1, names: []string{"name"}}
	c := opened(t, s)
	if ids := resolve(t, c, named.Read, "name", "late").Names()["main"].IDs; len(ids) != 1 {
		t.Errorf("the ids are %v", ids)
	}
	s.wantLog(t, "read all")
	resolve(t, c, named.Read, "late")
	s.wantLog(t, "read after 1")
	s.names = append(s.names, "late")
	if ids := resolve(t, c, named.Read, "late").Names()["main"].IDs; ids["late"] != 2 {
		t.Errorf("the ids are %v", ids)
	}
	s.wantLog(t, "read after 1")
	resolve(t, c, named.Read, "name", "late")
	s.wantLog(t)
}

// One registration has at most 256 names and 60 KiB of them.
func TestSizeOfARegistration(t *testing.T) {
	for _, test := range []struct {
		count, width int
		want         []string
	}{
		{256, 8, []string{"register 256"}},
		{600, 8, []string{"register 256", "register 256", "register 88"}},
		{250, 256, []string{"register 240", "register 10"}},
	} {
		s := &server{incarnation: 1}
		c := opened(t, s)
		names := make([]string, test.count)
		for i := range names {
			names[i] = fmt.Sprintf("%0*d", test.width, i)
		}
		ids := resolve(t, c, named.Write, names...).Names()["main"].IDs
		if len(ids) != test.count || ids[names[test.count-1]] != uint64(test.count) {
			t.Errorf("%d names became %d", test.count, len(ids))
		}
		s.wantLog(t, append([]string{"read all"}, test.want...)...)
	}
}

func TestNamesOfAGrant(t *testing.T) {
	s := &server{incarnation: 1, names: []string{"name", "age"}}
	c := opened(t, s)
	c.Apply(grant(1, true, "name"))
	if ids := resolve(t, c, named.Read, "name").Names()["main"].IDs; ids["name"] != 1 {
		t.Errorf("the ids are %v", ids)
	}
	s.wantLog(t)
	// A later grant of the same repository adds what is new.
	c.Apply(grant(1, true, "name", "age"))
	resolve(t, c, named.Read, "age")
	s.wantLog(t)

	// Another instance has another dictionary, and what is written by the old one is read by
	// the old one.
	old := resolve(t, c, named.Read, "name")
	c.Apply(grant(2, true, "city"))
	if name, _ := old.Name("main", 1); name != "name" {
		t.Errorf("the name of the old id is %q", name)
	}
	if name, _ := resolve(t, c, named.Read).Name("main", 1); name != "city" {
		t.Errorf("the name of the new id is %q", name)
	}
	s.wantLog(t)

	// Names that did not fit into the grant are read when they are needed.
	c = opened(t, s)
	c.Apply(grant(1, false))
	scope := resolve(t, c, named.Read)
	if scope.Names()["main"].Incarnation != [16]byte{1} {
		t.Errorf("the incarnation is %x", scope.Names()["main"].Incarnation)
	}
	s.wantLog(t)
	resolve(t, c, named.Read, "age")
	s.wantLog(t, "read all")
}

func TestAReplacedDictionaryIsReadAgain(t *testing.T) {
	s := &server{incarnation: 1, names: []string{"name"}}
	c := opened(t, s)
	resolve(t, c, named.Read, "name")
	s.incarnation, s.names = 2, []string{"city", "name"}
	scope := resolve(t, c, named.Write, "name", "age")
	if d := scope.Names()["main"]; d.Incarnation != [16]byte{2} || d.IDs["name"] != 2 || d.IDs["age"] != 3 {
		t.Errorf("the dictionary is %+v", d)
	}
	s.wantLog(t, "read all", "register 1", "read all", "register 1")

	// The server has refused the request for its dictionary, or has dropped the repository.
	c.Forget(scope)
	again := resolve(t, c, named.Read, "name")
	c.ForgetRepo("app", "main")
	resolve(t, c, named.Read, "name")
	c.ForgetRepo("app", "")
	resolve(t, c, named.Read, "name")
	c.ForgetRepo("other", "")
	// It is the present one that counts, not the one of an old request.
	c.Forget(again)
	resolve(t, c, named.Read, "name")
	s.wantLog(t, "read all", "read all", "read all")
}

func TestARefusingServer(t *testing.T) {
	s := &server{incarnation: 1, refuse: "unknown_repo"}
	c := opened(t, s)
	// Then it is for the server to judge the request, which may create the repository.
	if scope := resolve(t, c, named.Read); len(scope.Names()) != 0 {
		t.Errorf("the scope is %v", scope.Names())
	}
	_, err := c.Resolve(context.Background(), "app", wanted(named.Read, "name"))
	var failed *Error
	if !errors.As(err, &failed) || failed.Refused != "unknown_repo" || failed.Repo != "main" || !errors.Is(err, errRefused) {
		t.Errorf("got %v", err)
	}
	c.Apply(grant(1, true))
	s.refuse = "interner_quota_exceeded"
	_, err = c.Resolve(context.Background(), "app", wanted(named.Write, "a", "b", "c", "d", "e", "f"))
	const want = `new field names of the repository "main" can not be registered ("a", "b", "c", and 3 more): refused`
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
	// Another try is another chance.
	s.refuse = ""
	resolve(t, c, named.Write, "a")
}

func TestNamesOfAReply(t *testing.T) {
	ctx := context.Background()
	s := &server{incarnation: 1, names: []string{"name"}}
	c := opened(t, s)
	scope := resolve(t, c, named.Read, "name")
	s.names = append(s.names, "late")
	if err := c.Read(ctx, scope, map[string][]uint64{"main": {2}}); err != nil {
		t.Fatal(err)
	}
	if name, _ := scope.Name("main", 2); name != "late" {
		t.Errorf("the name is %q", name)
	}
	s.wantLog(t, "read all", "read after 1")
	// Somebody else has asked meanwhile.
	if err := c.Read(ctx, scope, map[string][]uint64{"main": {1, 2}}); err != nil {
		t.Fatal(err)
	}
	s.wantLog(t)
	// A refusal that says nothing about the dictionary leaves it as it is.
	var failed *Error
	s.refuse = "server_busy"
	if err := c.Read(ctx, scope, map[string][]uint64{"main": {3}}); errors.Is(err, ErrReplaced) || !errors.As(err, &failed) || failed.Refused != "server_busy" {
		t.Errorf("a server that is busy: %v", err)
	}
	if _, err := c.Resolve(ctx, "app", wanted(named.Read, "unknown")); !errors.As(err, &failed) || failed.Refused != "server_busy" {
		t.Errorf("a server that is busy: %v", err)
	}
	s.refuse = ""
	resolve(t, c, named.Read, "name", "late")
	s.wantLog(t, "read after 2", "read after 2")
	s.incarnation = 2
	if err := c.Read(ctx, scope, map[string][]uint64{"main": {3}}); !errors.Is(err, ErrReplaced) {
		t.Errorf("got %v", err)
	}

	// The request has made the repository, so it has declared no dictionary.
	fresh := opened(t, s)
	s.refuse = "unknown_repo"
	made := resolve(t, fresh, named.Read)
	s.refuse = ""
	if err := fresh.Read(ctx, made, map[string][]uint64{"main": {1}}); err != nil {
		t.Fatal(err)
	}
	if name, _ := made.Name("main", 1); name != "name" {
		t.Errorf("the name is %q", name)
	}
}

// The answer belongs to all who wait: whoever has asked goes when its context ends, and the
// others get what it has begun. The clock of synctest tells that both of them wait.
func TestAReadingOutlivesItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		answer := make(chan struct{})
		s := &server{incarnation: 1, names: []string{"name"}, before: func(context.Context) error {
			<-answer
			return nil
		}}
		c := opened(t, s)
		ask := func(ctx context.Context) chan error {
			answered := make(chan error, 1)
			go func() {
				_, err := c.Resolve(ctx, "app", wanted(named.Read, "name"))
				answered <- err
			}()
			synctest.Wait()
			return answered
		}
		asking, end := context.WithCancel(context.Background())
		first, second := ask(asking), ask(context.Background())
		end()
		if err := <-first; !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), `"main"`) {
			t.Errorf("the caller that has ended: %v", err)
		}
		close(answer)
		if err := <-second; err != nil {
			t.Errorf("the other one: %v", err)
		}
		s.wantLog(t, "read all")
	})
}

// Two callers need the same new name: the second one waits for the registration of the first.
func TestTwoCallersRegisterOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		answer := make(chan struct{}, 1)
		s := &server{incarnation: 1, before: func(context.Context) error {
			<-answer
			return nil
		}}
		c := opened(t, s)
		c.Apply(grant(1, true))
		answered := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := c.Resolve(context.Background(), "app", wanted(named.Write, "age"))
				answered <- err
			}()
			synctest.Wait()
		}
		answer <- struct{}{}
		for range 2 {
			if err := <-answered; err != nil {
				t.Error(err)
			}
		}
		s.wantLog(t, "register 1")
	})
}

// A question that fails for one name is no answer for who needs another one, and a reading
// that fails is one for all.
func TestAnAnswerThatIsAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		answer := make(chan struct{})
		s := &server{incarnation: 1, names: []string{"name"}, refuseNames: "access_denied", before: func(context.Context) error {
			<-answer
			return nil
		}}
		c := opened(t, s)
		c.Apply(grant(1, true))
		ask := func(use named.Use, name string) chan error {
			answered := make(chan error, 1)
			go func() {
				_, err := c.Resolve(context.Background(), "app", wanted(use, name))
				answered <- err
			}()
			synctest.Wait()
			return answered
		}
		writer, reader := ask(named.Write, "age"), ask(named.Read, "name")
		close(answer)
		if err := <-writer; err == nil || !strings.Contains(err.Error(), `"age"`) {
			t.Errorf("the refused name: %v", err)
		}
		if err := <-reader; err != nil {
			t.Errorf("a read of another name: %v", err)
		}
		s.wantLog(t, "register 1", "read all")

		s.refuse = "unknown_repo"
		c.ForgetRepo("app", "main")
		answer = make(chan struct{})
		first, second := ask(named.Read, "name"), ask(named.Read, "age")
		close(answer)
		for _, answered := range []chan error{first, second} {
			var failed *Error
			if err := <-answered; !errors.As(err, &failed) || failed.Refused != "unknown_repo" {
				t.Errorf("a reading that is refused: %v", err)
			}
		}
		s.wantLog(t, "read all")
	})
}

// Somebody else may have read the dictionary between the look of a caller and its question.
// Then the question is about a name of that caller, and its failure is nobody else's.
func TestWhoseFailureItIs(t *testing.T) {
	ctx, at := context.Background(), address{"app", "main"}
	for _, test := range []struct {
		refuse, refuseNames string
		isKnown, forAll     bool
	}{
		{refuseNames: "access_denied", isKnown: true, forAll: false},
		{refuse: "access_denied", isKnown: false, forAll: true},
	} {
		s := &server{incarnation: 1, refuse: test.refuse, refuseNames: test.refuseNames}
		c := opened(t, s)
		if test.isKnown {
			c.Apply(grant(1, true, "name"))
		}
		p := c.enter(at)
		forAll, err := c.learnMore(ctx, at, p, wanted(named.Write, "age")[0].Fields, c.tick())
		c.exit(at, p)
		var failed *Error
		if forAll != test.forAll || !errors.As(err, &failed) || failed.Refused != "access_denied" {
			t.Errorf("%+v: got %v, %v", test, forAll, err)
		}
	}
}

// A name that is only wished for is registered, and where that is refused the read goes on.
func TestNamesThatAreWished(t *testing.T) {
	s := &server{incarnation: 1, names: []string{"name"}}
	c := opened(t, s)
	if scope := resolve(t, c, named.Wish, "_version", "_ts"); scope.Lacks("main", "_version", "_ts") {
		t.Error("the names were not registered")
	}
	s.wantLog(t, "read all", "register 2")
	for _, code := range []string{"access_denied", "read_only_replica"} {
		s = &server{incarnation: 1, names: []string{"name"}, refuseNames: code}
		c = opened(t, s)
		for range 2 {
			if scope := resolve(t, c, named.Wish, "_version", "_ts"); !scope.Lacks("main", "_ts") {
				t.Error("names that nobody has made are there")
			}
		}
		// They are not asked for again, but somebody else may have made them.
		s.wantLog(t, "read all", "register 2", "read after 1")
		// In a new session the user may have the right.
		c.AskAgain()
		resolve(t, c, named.Wish, "_version", "_ts")
		s.wantLog(t, "read after 1", "register 2")
		s.names = append(s.names, "_version", "_ts")
		if scope := resolve(t, c, named.Wish, "_version", "_ts"); scope.Lacks("main", "_version", "_ts") {
			t.Error("the names of another writer were not found")
		}
	}
	s = &server{incarnation: 1, refuseNames: "internal"}
	if _, err := opened(t, s).Resolve(context.Background(), "app", wanted(named.Wish, "_ts")); err == nil {
		t.Error("a server that fails is no server that refuses")
	}
}

// What is not used for longest goes, and what was never learned is not kept at all.
func TestTheCacheIsBounded(t *testing.T) {
	s := &server{incarnation: 1, names: []string{"name"}}
	c := opened(t, s)
	ask := func(db string) error {
		_, err := c.Resolve(context.Background(), db, wanted(named.Read, "name"))
		return err
	}
	for i := range maxPlaces + 10 {
		if err := errors.Join(ask(fmt.Sprint("db", i)), ask("db0")); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.places) != maxPlaces {
		t.Errorf("%d repositories are kept", len(c.places))
	}
	s.mu.Lock()
	s.log = nil
	s.mu.Unlock()
	if err := errors.Join(ask("db0"), ask("db1")); err != nil {
		t.Fatal(err)
	}
	s.wantLog(t, "read all")
	s.refuse = "unknown_db"
	if err := ask("nobody"); err == nil || len(c.places) != maxPlaces {
		t.Errorf("an unknown database is kept: %v, %d", err, len(c.places))
	}
}

func TestCloseEndsTheQuestions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &server{incarnation: 1, before: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}
		c := New(s.send)
		answered := make(chan error, 1)
		go func() {
			_, err := c.Resolve(context.Background(), "app", wanted(named.Read, "name"))
			answered <- err
		}()
		synctest.Wait()
		c.Close(errClosed)
		if err := <-answered; !errors.Is(err, errClosed) {
			t.Errorf("a question that was ended: %v", err)
		}
		if _, err := c.Resolve(context.Background(), "app", wanted(named.Read, "name")); !errors.Is(err, errClosed) {
			t.Errorf("a question after the end: %v", err)
		}
	})
}
