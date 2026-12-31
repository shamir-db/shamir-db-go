package shamir_test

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
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of wire-dictionary.json.
const (
	requestVisibility  = 1
	requestIndexStatus = 20

	replyVisibility  = 1
	replyActivity    = 11
	replyIndexStatus = 24

	opList         = 21
	opReplication  = 79
	opBackupStatus = 82
	opListActivity = 84
	opExportStatus = 86

	recordExport      = 1
	recordReplication = 8
	recordIndexes     = 13
	recordBackup      = 27

	faultUniqueViolation = 7
	faultInternal        = 10
	faultExportNotFound  = 45
)

// often is a pause that a test need not wait for.
var often = shamir.WaitEvery(time.Millisecond)

// script gives one answer after another, and the last one again and again.
type script struct {
	answers []func(a *peer.Asked) (any, error)

	mu    sync.Mutex
	times int
}

func (s *script) answer(a *peer.Asked) (any, error) {
	s.mu.Lock()
	next := s.answers[min(s.times, len(s.answers)-1)]
	s.times++
	s.mu.Unlock()
	return next(a)
}

// asked is how many answers were given.
func (s *script) asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.times
}

// scripted plays answers that are always the same. An error ends the connection.
func scripted(answers ...any) *script {
	s := &script{}
	for _, answer := range answers {
		s.answers = append(s.answers, func(*peer.Asked) (any, error) {
			if err, isError := answer.(error); isError {
				return nil, err
			}
			return answer, nil
		})
	}
	return s
}

// only is a server that knows one operation.
func only(operation uint64, s *script) func(a *peer.Asked) (any, error) {
	return func(a *peer.Asked) (any, error) {
		if number, _ := a.Operation(); number != operation {
			return nil, fmt.Errorf("the server of the test does not know the operation %d", number)
		}
		return s.answer(a)
	}
}

// Without an option the server is asked once a second. That a timer is late does no harm here.
func TestPauseOfWait(t *testing.T) {
	began, asked := time.Now(), 0
	got, err := shamir.Wait(patient(t), func(context.Context) (int, bool, error) {
		asked++
		return asked, asked == 2, nil
	})
	if took := time.Since(began); err != nil || got != 2 || took < time.Second {
		t.Errorf("asked %d times within %v, %v", got, took, err)
	}
	_, err = shamir.Wait(patient(t), func(context.Context) (int, bool, error) { return 0, true, nil }, shamir.WaitEvery(0))
	wantFailure(t, "no pause", err, shamir.ErrInvalid, shamir.NotApplied)
}

// One question without an answer is passed over, two are not. A failure of what was waited for
// comes with its state.
func TestErrorsWhileWaiting(t *testing.T) {
	lost := &shamir.Error{Code: shamir.ErrConnection, Message: "lost", Outcome: shamir.NotApplied, Retryable: true}
	refused := &shamir.Error{Code: shamir.ErrAccessDenied, Message: "refused", Outcome: shamir.NotApplied}
	late := &shamir.Error{Code: shamir.ErrCanceled, Message: "no connection yet", Outcome: shamir.NotApplied}
	unanswered := &shamir.Error{Code: shamir.ErrCanceled, Message: "no answer", Outcome: shamir.OutcomeUnknown}
	canceled := &shamir.Error{Code: shamir.ErrCanceled, Message: "canceled by ask", Outcome: shamir.NotApplied, Err: context.Canceled}
	type turn struct {
		state string
		done  bool
		err   error
	}
	for name, test := range map[string]struct {
		turns []turn
		state string
		err   error
	}{
		"one lost":              {[]turn{{"a", false, nil}, {"", false, lost}, {"b", true, nil}}, "b", nil},
		"one lost, twice":       {[]turn{{"", false, lost}, {"a", false, nil}, {"", false, lost}, {"b", true, nil}}, "b", nil},
		"two lost":              {[]turn{{"a", false, nil}, {"", false, lost}, {"", false, lost}, {"b", true, nil}}, "a", lost},
		"away for long":         {[]turn{{"", false, lost}, {"", false, late}, {"", false, late}, {"", false, late}, {"b", true, nil}}, "b", nil},
		"away for too long":     {[]turn{{"a", false, nil}, {"", false, lost}, {"", false, late}, {"", false, lost}, {"b", true, nil}}, "a", lost},
		"one without an answer": {[]turn{{"", false, unanswered}, {"b", true, nil}}, "b", nil},
		"two without an answer": {[]turn{{"a", false, nil}, {"", false, unanswered}, {"", false, unanswered}, {"b", true, nil}}, "a", unanswered},
		"lost and no answer":    {[]turn{{"a", false, nil}, {"", false, lost}, {"", false, unanswered}, {"b", true, nil}}, "a", unanswered},
		"its own context":       {[]turn{{"a", false, nil}, {"", false, canceled}, {"b", true, nil}}, "a", canceled},
		"a refusal":             {[]turn{{"a", false, nil}, {"", false, refused}, {"b", true, nil}}, "a", refused},
		"a failure":             {[]turn{{"a", false, nil}, {"b", true, refused}}, "b", refused},
		"a failure that passes": {[]turn{{"b", true, lost}, {"c", true, nil}}, "b", lost},
	} {
		at := 0
		state, err := shamir.Wait(patient(t), func(context.Context) (string, bool, error) {
			turn := test.turns[at]
			at++
			return turn.state, turn.done, turn.err
		}, often)
		if state != test.state || !errors.Is(err, test.err) || (err == nil) != (test.err == nil) {
			t.Errorf("%s: got %q, %v, want %q, %v", name, state, err, test.state, test.err)
		}
	}
	// Whoever gives up hears why the last question had no answer.
	ctx, leave := context.WithCancel(patient(t))
	_, err := shamir.Wait(ctx, func(context.Context) (string, bool, error) {
		if ctx.Err() == nil {
			defer leave()
		}
		return "", false, late
	}, often)
	if failure := wantFailure(t, "a wait that is given up", err, shamir.ErrCanceled, shamir.OutcomeUnknown); strings.Contains(failure.Message, late.Message) {
		t.Errorf("the first question was cut short, and the error says %v", failure)
	}
	asked := 0
	ctx, leave = context.WithCancel(patient(t))
	defer leave()
	_, err = shamir.Wait(ctx, func(context.Context) (string, bool, error) {
		if asked++; asked == 2 {
			leave()
		}
		return "", false, late
	}, often)
	if failure := wantFailure(t, "a wait during an outage", err, shamir.ErrCanceled, shamir.OutcomeUnknown); !strings.Contains(failure.Message, late.Message) {
		t.Errorf("the error does not say that nobody was there: %v", failure)
	}
}

// A server that answers pings and not the question gets it twice. More of them would take all
// places on the connection.
func TestQuestionsWithoutAnAnswer(t *testing.T) {
	var asked atomic.Int32
	server, addr := serve(t, func(*peer.Asked) (any, error) {
		asked.Add(1)
		return nil, nil
	})
	client, err := shamir.Open(patient(t), addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()),
		shamir.WithPin(shamir.Pin(server.Pin())), shamir.WithLimits(shamir.Limits{Request: 50 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })
	// The context has no deadline, else the limit of the client would not count.
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	defer time.AfterFunc(peer.Patience, leave).Stop()
	_, err = client.WaitBackup(ctx, "app", "ob-1", often)
	wantFailure(t, "a question without an answer", err, shamir.ErrCanceled, shamir.NotApplied)
	if ctx.Err() != nil || asked.Load() > 2 {
		t.Errorf("the server was asked %d times", asked.Load())
	}
}

func backup(id string, running, cancelled bool, stage, failed string) any {
	progress := peer.Tree(0, stage, 2, "1", 3, []any{})
	members := peer.Tree(0, id, 1, "/backups", 3, "1", 4, running, 5, cancelled, 6, stage, 7, progress, 8, []any{}, 9, 1, 10, 0)
	if failed != "" {
		members[6].Value = peer.Tree(0, stage, 1, failed, 2, "1", 3, []any{}, 4, "no room")
		members = append(members, peer.Tree(11, "no room")...)
	}
	return peer.Batch(peer.Tree(recordBackup, peer.Tree(0, 1, 1, members)))
}

func TestWaitBackup(t *testing.T) {
	copying := backup("ob-1", true, false, "Copying", "")
	for name, test := range map[string]struct {
		last    any
		stage   string
		code    shamir.Code
		outcome shamir.Outcome
		says    string
	}{
		"done":      {backup("ob-1", false, false, "Done", ""), "Done", "", 0, ""},
		"failed":    {backup("ob-1", false, false, "Failed", "Sealing"), "Failed", shamir.ErrJobFailed, shamir.NotApplied, `"Sealing"`},
		"cancelled": {backup("ob-1", false, true, "Failed", "Copying"), "Failed", shamir.ErrJobFailed, shamir.NotApplied, "cancelled"},
		"another":   {backup("ob-2", true, false, "Copying", ""), "Copying", shamir.ErrNotFound, shamir.OutcomeUnknown, `"ob-1"`},
	} {
		t.Run(name, func(t *testing.T) {
			s := scripted(copying, copying, test.last)
			client, _ := startWithKey(t, only(opBackupStatus, s))
			got, err := client.WaitBackup(patient(t), "app", "ob-1", often)
			if test.code == "" {
				if err != nil {
					t.Error(err)
				}
			} else if failure := wantFailure(t, "the end", err, test.code, test.outcome); !strings.Contains(failure.Message, test.says) {
				t.Errorf("the error does not say %s: %v", test.says, failure)
			}
			if got == nil || got.Stage != test.stage || s.asked() != 3 {
				t.Errorf("after %d questions the backup is %+v", s.asked(), got)
			}
			if got != nil && got.Stage == "Failed" && got.LastError != "no room" {
				t.Errorf("the state does not say why: %+v", got)
			}
		})
	}
}

// A program that gives up leaves the backup alone, and knows how far it was.
func TestWaitThatIsGivenUp(t *testing.T) {
	ctx, leave := context.WithCancel(patient(t))
	defer leave()
	copying := backup("ob-1", true, false, "Copying", "")
	s := scripted(copying)
	s.answers = append(s.answers, func(*peer.Asked) (any, error) {
		leave()
		return copying, nil
	})
	client, server := startWithKey(t, only(opBackupStatus, s))
	got, err := client.WaitBackup(ctx, "app", "ob-1", often)
	wantFailure(t, "the waiting", err, shamir.ErrCanceled, shamir.OutcomeUnknown)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the error does not say that the context has ended: %v", err)
	}
	if got == nil || !got.Running {
		t.Errorf("the last state is %+v", got)
	}
	// Any other request would have ended the connection.
	mustPing(t, client)
	wantEvents(t, server, "key")
}

// The waiting outlives a connection.
func TestWaitAcrossALostConnection(t *testing.T) {
	copying, done := backup("ob-1", true, false, "Copying", ""), backup("ob-1", false, false, "Done", "")
	client, server := startWithKey(t, only(opBackupStatus, scripted(copying, errCut, done)))
	if _, err := client.WaitBackup(patient(t), "app", "ob-1", often); err != nil {
		t.Error(err)
	}
	wantEvents(t, server, "key", "reconnect")
}

func export(id string, phase int, more ...any) any {
	members := append([]any{0, id, 1, phase, 2, 1, 3, 2, 4, 3}, more...)
	return peer.Batch(peer.Tree(recordExport, peer.Tree(members...)))
}

func TestWaitExport(t *testing.T) {
	const waitsForGate, exporting, done, failed, cancelled, io = 0, 1, 3, 4, 5, 2
	for name, test := range map[string]struct {
		last any
		code shamir.Code
		says string
	}{
		"done":      {export("ex-1", done, 5, "export-1"), "", ""},
		"failed":    {export("ex-1", failed, 6, io), shamir.ErrJobFailed, "io"},
		"cancelled": {export("ex-1", cancelled), shamir.ErrJobFailed, "cancelled"},
		"another":   {export("ex-2", exporting), shamir.ErrNotFound, `"ex-1"`},
		// The client has logged in again meanwhile.
		"none": {peer.Refusal(faultExportNotFound), shamir.ErrNotFound, "session"},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startWithKey(t, only(opExportStatus, scripted(export("ex-1", waitsForGate), export("ex-1", exporting), test.last)))
			got, err := client.WaitExport(patient(t), "app", "ex-1", often)
			switch {
			case test.code == "":
				if err != nil || got.Artifact != "export-1" {
					t.Errorf("the export is %+v, %v", got, err)
				}
			case !errors.Is(err, test.code) || !strings.Contains(err.Error(), test.says) || (got == nil) != (name == "none"):
				t.Errorf("got %+v, %v, want %s that says %s", got, err, test.code, test.says)
			}
		})
	}
}

// activity is a page of requests, each a database and an operation, with a next page or without.
func activity(next string, requests ...[2]string) any {
	rows := []any{}
	for i, request := range requests {
		rows = append(rows, peer.Tree(1, peer.Tree(0, i+1, 2, "alice", 3, request[0], 4, request[1], 5, 0, 6, 9)))
	}
	page := peer.Tree(0, rows)
	if next != "" {
		page = append(page, peer.Tree(1, next)...)
	}
	return peer.Tree(replyActivity, peer.Tree(0, page))
}

func indexes(names ...string) any {
	list := []any{}
	for _, name := range names {
		list = append(list, peer.Tree(0, name, 1, false))
	}
	return peer.Batch(peer.Tree(recordIndexes, peer.Tree(0, 3, 1, list)))
}

// withNames lets the login bring a dictionary: the request for the list of indexes declares the
// repository (list_indexes in named_vectors.json), so the client needs it.
func withNames(server *peer.Server) {
	server.Dictionaries = []frame.Dictionary{{Database: "app", Repo: "main", Incarnation: [16]byte{1}, Complete: true}}
}

// The build is over when no request of the user makes an index in this database. The list of
// indexes has it before that, so it is asked only then.
func TestWaitIndex(t *testing.T) {
	for name, test := range map[string]struct {
		list any
		code shamir.Code
	}{
		"built":     {indexes("by_date", "by_name"), ""},
		"not built": {indexes("by_date"), shamir.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			activities := scripted(
				activity("page 2", [2]string{"other", "admin:create_index"}, [2]string{"app", "read"}),
				activity("", [2]string{"app", "admin:create_index"}),
				activity("", [2]string{"other", "admin:create_index"}),
			)
			var mu sync.Mutex
			var asked []string
			client, _ := startWithKey(t, func(a *peer.Asked) (any, error) {
				mu.Lock()
				defer mu.Unlock()
				switch number, members := a.Operation(); number {
				case opListActivity:
					after, _ := peer.Member(members, 3).(string)
					asked = append(asked, "activity "+after)
					return activities.answer(a)
				case opList:
					asked = append(asked, "list")
					return test.list, nil
				}
				return nil, errCut
			}, withNames)
			err := client.WaitIndex(patient(t), "app", "main", "orders", "by_name", often)
			if test.code == "" && err != nil {
				t.Error(err)
			} else if test.code != "" {
				wantFailure(t, "the end", err, test.code, shamir.OutcomeUnknown)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"activity ", "activity page 2", "activity ", "list"}; !slices.Equal(asked, want) {
				t.Errorf("the server was asked for %q, want %q", asked, want)
			}
		})
	}
}

// A batch with other operations beside the index does not say so. One that was there at first is
// waited for, and not those that come later.
func TestWaitIndexInABatchWithOthers(t *testing.T) {
	batch := func(number int) any {
		return peer.Tree(1, peer.Tree(0, number, 2, "alice", 3, "app", 4, "write", 5, 0, 6, 9))
	}
	page := func(rows ...any) any { return peer.Tree(replyActivity, peer.Tree(0, peer.Tree(0, rows))) }
	activities := scripted(page(batch(4), batch(5)), page(batch(5), batch(6)), page(batch(6), batch(7)))
	lists := scripted(indexes("by_name"))
	client, _ := startWithKey(t, func(a *peer.Asked) (any, error) {
		if number, _ := a.Operation(); number == opListActivity {
			return activities.answer(a)
		}
		return lists.answer(a)
	}, withNames)
	if err := client.WaitIndex(patient(t), "app", "main", "orders", "by_name", often); err != nil {
		t.Error(err)
	}
	if activities.asked() != 3 || lists.asked() != 1 {
		t.Errorf("the activities were asked for %d times, and the list %d times", activities.asked(), lists.asked())
	}
}

func indexStatus(state any) any {
	status := any(nil)
	if state != nil {
		status = peer.Tree(0, ada.String(), 1, 10, 2, state)
	}
	return peer.Tree(replyIndexStatus, peer.Tree(0, status))
}

func TestWaitIndexChange(t *testing.T) {
	inProgress, succeeded := indexStatus(uint64(0)), indexStatus(peer.Tree(1, peer.Tree(0, 5)))
	quiet, busy, mixed := activity(""), activity("", [2]string{"app", "admin:drop_index"}), activity("", [2]string{"app", "write"})
	for name, test := range map[string]struct {
		// states and activities are asked in turn. asked is -1 where the same has to stay for a
		// second.
		states, activities []any
		code, fault        shamir.Code
		asked              int
	}{
		"succeeded":                 {[]any{inProgress, succeeded}, []any{busy}, "", "", 2},
		"succeeded after a restart": {[]any{indexStatus(peer.Tree(2, peer.Tree(0, 5)))}, []any{errCut}, "", "", 1},
		"not begun yet":             {[]any{indexStatus(nil), succeeded}, []any{busy}, "", "", 2},
		"done between":              {[]any{inProgress, succeeded}, []any{quiet}, "", "", 2},
		"begun and done between":    {[]any{indexStatus(nil), inProgress, succeeded}, []any{quiet}, "", "", 3},
		"failed":                    {[]any{indexStatus(peer.Tree(3, peer.Tree(0, peer.Tree(0, faultUniqueViolation))))}, []any{errCut}, shamir.ErrJobFailed, shamir.ErrUniqueViolation, 1},
		"not known":                 {[]any{indexStatus(nil)}, []any{quiet}, shamir.ErrNotFound, "", -1},
		"beside others":             {[]any{inProgress, inProgress, inProgress, succeeded}, []any{mixed, mixed, quiet}, "", "", 4},
		"behind others":             {[]any{indexStatus(nil), indexStatus(nil), succeeded}, []any{mixed}, "", "", 3},
		"others come later":         {[]any{inProgress}, []any{quiet, mixed}, shamir.ErrJobFailed, "", -1},
		// The server writes no end for these (shamir-db, admin_ddl/admin_index_ops.rs).
		"refused":           {[]any{inProgress}, []any{quiet}, shamir.ErrJobFailed, "", -1},
		"stopped half way":  {[]any{inProgress}, []any{busy, busy, quiet}, shamir.ErrJobFailed, "", -1},
		"at work in pauses": {[]any{inProgress, inProgress, inProgress, succeeded}, []any{quiet, busy, quiet}, "", "", 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			states, activities := scripted(test.states...), scripted(test.activities...)
			client, _ := startWithKey(t, func(a *peer.Asked) (any, error) {
				if a.Kind == requestIndexStatus {
					if peer.Member(a.Members, 3) != any(ada.String()) {
						return nil, errCut
					}
					return states.answer(a)
				}
				return activities.answer(a)
			})
			began := time.Now()
			err := client.WaitIndexChange(patient(t), "app", "main", "orders", ada, shamir.WaitEvery(20*time.Millisecond))
			if test.code == "" && err != nil {
				t.Error(err)
			} else if test.code != "" {
				wantFailure(t, "the end", err, test.code, shamir.OutcomeUnknown)
			}
			if test.fault != "" && !errors.Is(err, test.fault) {
				t.Errorf("the error does not say why: %v", err)
			}
			switch got, took := states.asked(), time.Since(began); {
			case test.asked < 0 && took < time.Second:
				t.Errorf("the end was told after %v", took)
			case test.asked >= 0 && got != test.asked:
				t.Errorf("the state was asked for %d times, want %d", got, test.asked)
			}
		})
	}
}

// replicated is the state of subscriptions: a repository, the state and the version of each.
func replicated(rows ...any) any {
	list := []any{}
	for i := 0; i < len(rows); i += 3 {
		row := peer.Tree(0, "app", 1, rows[i], 2, "copy", 3, rows[i+1], 4, rows[i+1])
		for number := 5; number < 22; number++ {
			row = append(row, peer.Tree(number, nil)...)
		}
		row[5].Value, row[6].Value, row[9].Value = "why it is so", "an old stop", uint64(rows[i+2].(int))
		list = append(list, peer.Tree(0, append(row, peer.Tree(22, 2)...)))
	}
	return peer.Batch(peer.Tree(recordReplication, peer.Tree(0, list)))
}

func TestWaitReplica(t *testing.T) {
	then := func(states ...any) []any { return states }
	for name, test := range map[string]struct {
		then    []any
		has     uint64
		code    shamir.Code
		outcome shamir.Outcome
	}{
		"caught up":              {then(replicated("main", "active", 8)), 8, "", 0},
		"further":                {then(replicated("main", "active", 9)), 9, "", 0},
		"by the second of two":   {then(replicated("main", "paused", 7, "main", "active", 7), replicated("main", "paused", 8, "main", "active", 8)), 8, "", 0},
		"paused":                 {then(replicated("main", "paused", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"paused, and far enough": {then(replicated("main", "paused", 8)), 8, "", 0},
		"a new first copy":       {then(replicated("main", "resync_required", 7)), 7, shamir.ErrResyncRequired, shamir.NotApplied},
		"another repository":     {then(replicated("other", "active", 9)), 0, shamir.ErrNotFound, shamir.OutcomeUnknown},
		// The other states in which the server has stopped (shamir-sync, supervisor/start.rs, and
		// shamir-db, replication_seed/error.rs), and one that nobody knows yet.
		"another schema":        {then(replicated("main", "schema_refused", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"another table":         {then(replicated("main", "table_replaced", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"two owners":            {then(replicated("main", "duplicate_owner", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"closed":                {then(replicated("main", "reopen_required", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"a wrong first copy":    {then(replicated("main", "seed_wrong_identity", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"a state of the future": {then(replicated("main", "another_state", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
		"being made":            {then(replicated("main", "pending_durable", 7), replicated("main", "active", 8)), 8, "", 0},
		"never made":            {then(replicated("main", "pending_durable", 7)), 7, shamir.ErrJobFailed, shamir.NotApplied},
	} {
		t.Run(name, func(t *testing.T) {
			states := append(then(replicated("other", "active", 9, "main", "active", 5), replicated("main", "active", 7)), test.then...)
			client, _ := startWithKey(t, only(opReplication, scripted(states...)))
			state, err := client.WaitReplica(patient(t), "app", "main", 8, often)
			if test.code == "" && err != nil {
				t.Error(err)
			} else if test.code != "" {
				failure := wantFailure(t, "the end", err, test.code, test.outcome)
				if test.code != shamir.ErrNotFound && !strings.Contains(failure.Message, "why it is so") || strings.Contains(failure.Message, "an old stop") {
					t.Errorf("the error does not say what the server says: %v", failure)
				}
			}
			has := uint64(0)
			if state != nil && state.UpstreamBookmark != nil {
				has = *state.UpstreamBookmark
			}
			if has != test.has {
				t.Errorf("the replica is at %d, want %d", has, test.has)
			}
		})
	}
}

func TestWaitVisible(t *testing.T) {
	observed := func(visibility any) any { return peer.Tree(replyVisibility, peer.Tree(0, 7, 1, visibility)) }
	pending := func(reason int) any { return observed(peer.Tree(1, peer.Tree(0, 3, 1, 4, 2, reason))) }
	const timeout, reopen = 0, 1
	for name, test := range map[string]struct {
		last    any
		code    shamir.Code
		outcome shamir.Outcome
	}{
		"seen":    {observed(uint64(0)), "", 0},
		"reopen":  {pending(reopen), shamir.ErrJobFailed, shamir.Applied},
		"refused": {peer.Refusal(faultInternal), "internal", shamir.NotApplied},
	} {
		t.Run(name, func(t *testing.T) {
			answers := scripted(pending(timeout), test.last)
			client, _ := startWithKey(t, func(a *peer.Asked) (any, error) {
				if a.Kind != requestVisibility || peer.Member(a.Members, 3) != any(uint64(7)) {
					return nil, errCut
				}
				return answers.answer(a)
			})
			err := client.WaitVisible(patient(t), "app", "main", 7, often)
			if test.code == "" && err != nil {
				t.Error(err)
			} else if test.code != "" {
				wantFailure(t, "the end", err, test.code, test.outcome)
			}
		})
	}
	client, _ := startWithKey(t, func(*peer.Asked) (any, error) { return nil, errCut })
	wantFailure(t, "no repository", client.WaitVisible(patient(t), "app", "", 7), shamir.ErrInvalid, shamir.NotApplied)
}
