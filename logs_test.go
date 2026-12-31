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
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of wire-dictionary.json.
const (
	opReadLog = 95

	replyReadLog = 35

	faultServerBusy = 70
)

// logPage is what a test says of a page of the ring.
type logPage struct {
	lines               []int
	next                string
	lost                int
	restarted, isCut    bool
	withoutContinuation bool
}

func (p logPage) reply() any {
	lines := []any{}
	for _, seq := range p.lines {
		lines = append(lines, peer.Tree(0, seq, 2, 5, 3, 3, 4, "shamir_server", 5, fmt.Sprintf("line %d", seq), 6, false))
	}
	members := peer.Tree(0, lines, 1, p.next, 2, 7, 3, p.lost, 4, p.restarted, 6, 0, 7, 0, 8, 0, 9, p.isCut)
	if p.withoutContinuation {
		members = slices.Delete(members, 1, 2)
	}
	return peer.Tree(replyReadLog, members)
}

// told writes a page as a word for each of its lines and of what it says.
func told(page receipt.Log) string {
	var words []string
	if page.Truncated {
		words = append(words, "cut")
	}
	if page.Restarted {
		words = append(words, "restarted")
	}
	if page.Lost > 0 {
		words = append(words, fmt.Sprintf("lost %d", page.Lost))
	}
	for _, line := range page.Lines {
		words = append(words, strings.TrimPrefix(line.Message, "line "))
	}
	return strings.Join(words, " ")
}

// followed is a server of these answers, and the continuations that it was asked with.
func followed(t *testing.T, s *script) (client *shamir.Client, asked func() []string) {
	t.Helper()
	var mu sync.Mutex
	var all []string
	client, _ = startWithKey(t, only(opReadLog, &script{answers: []func(a *peer.Asked) (any, error){func(a *peer.Asked) (any, error) {
		_, members := a.Operation()
		after, _ := peer.Member(members, 7).(string)
		mu.Lock()
		all = append(all, after)
		mu.Unlock()
		return s.answer(a)
	}}}))
	return client, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(all)
	}
}

// The first page has the newest line in front and later ones the oldest. A line that comes twice,
// because an earlier one was still being written, is given once.
func TestFollowLog(t *testing.T) {
	s := scripted(
		logPage{lines: []int{5, 4, 2}, next: "a", isCut: true}.reply(),
		logPage{lines: []int{3, 4, 5}, next: "b"}.reply(),
		logPage{lines: []int{5}, next: "c"}.reply(),
		logPage{next: "d"}.reply(),
		peer.Refusal(faultServerBusy),
		logPage{lines: []int{9, 10}, next: "e", lost: 3}.reply(),
		errCut,
		logPage{lines: []int{1, 2}, next: "f", restarted: true}.reply(),
		logPage{next: "g", lost: 2}.reply(),
		logPage{lines: []int{3}, next: "h"}.reply(),
	)
	client, asked := followed(t, s)
	var got []string
	last := ""
	for page, err := range client.FollowLog("app", admin.ReadLog().MinLevel(admin.LogWarn), often).Pages(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		got, last = append(got, told(page)), page.Continuation
		if last == "h" {
			break
		}
	}
	if want := []string{"cut 2 4 5", "3", "lost 3 9 10", "restarted 1 2", "lost 2", "3"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// A question without an answer is asked again.
	if want := []string{"", "a", "b", "c", "d", "d", "e", "e", "f", "g"}; !slices.Equal(asked(), want) {
		t.Errorf("the server was asked after %q, want %q", asked(), want)
	}
	// Another program goes on there, and so does another loop of this one.
	for page, err := range client.FollowLog("app", admin.ReadLog().After(last), often).Pages(patient(t)) {
		if err != nil || told(page) != "3" {
			t.Errorf("got %q, %v", told(page), err)
		}
		break
	}
	if all := asked(); all[len(all)-1] != "h" {
		t.Errorf("another loop has begun after %q", all[len(all)-1])
	}
}

// The client pauses after an idle page or 1024 new lines since the last pause. It repolls
// immediately after any non-empty page, even when it is shorter than Limit.
func TestPauseOfFollowLog(t *testing.T) {
	for name, test := range map[string]struct {
		op admin.ReadLogOp
		// The client pauses after the last page.
		pages []logPage
	}{
		"full pages": {admin.ReadLog().Limit(2), []logPage{
			{lines: []int{2, 1}, next: "a"}, {lines: []int{3, 4}, next: "b"}, {lines: []int{5}, next: "c"}, {next: "d"},
		}},
		"a full page without a new line": {admin.ReadLog().Limit(1), []logPage{{lines: []int{2}, next: "a"}, {lines: []int{2}, next: "a"}}},
		"a page that is not full":        {admin.ReadLog(), []logPage{{lines: []int{2, 1}, next: "a"}, {lines: []int{3}, next: "b"}, {next: "c"}}},
		"the largest limit":              {admin.ReadLog().Limit(5000), []logPage{{lines: numbers(1, 1024), next: "a"}}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, leave := context.WithCancel(patient(t))
			defer leave()
			s := &script{}
			for i, page := range test.pages {
				s.answers = append(s.answers, func(*peer.Asked) (any, error) {
					if i == len(test.pages)-1 {
						// The pause has no end of its own.
						time.AfterFunc(20*time.Millisecond, leave)
					}
					return page.reply(), nil
				})
			}
			client, asked := followed(t, s)
			var last error
			for _, err := range client.FollowLog("app", test.op, shamir.WaitEvery(time.Hour)).Pages(ctx) {
				last = err
			}
			wantFailure(t, "a pause that is cut short", last, shamir.ErrCanceled, shamir.NotApplied)
			if !errors.Is(last, context.Canceled) {
				t.Errorf("the error does not say that the context has ended: %v", last)
			}
			if got := len(asked()); got != len(test.pages) {
				t.Errorf("the server was asked %d times, want %d", got, len(test.pages))
			}
		})
	}
}

// An empty page still advances the position. A later follower can resume there, but has no
// duplicate history of its own.
func TestFollowLogPosition(t *testing.T) {
	client, asked := followed(t, scripted(
		logPage{next: "filtered-progress"}.reply(),
		peer.Refusal(faultPermissionDenied),
		logPage{lines: []int{7}, next: "resumed"}.reply(),
	))
	follower := client.FollowLog("app", admin.ReadLog().MinLevel(admin.LogWarn), often)
	var last error
	for _, err := range follower.Pages(patient(t)) {
		last = err
	}
	if !errors.Is(last, shamir.ErrPermissionDenied) || follower.Position() != "filtered-progress" {
		t.Fatalf("position after a filtered page and error: %q, %v", follower.Position(), last)
	}
	resume := client.FollowLog("app", admin.ReadLog().MinLevel(admin.LogWarn).After(follower.Position()), often)
	for page, err := range resume.Pages(patient(t)) {
		if err != nil || told(page) != "7" {
			t.Fatalf("resumed page %q, %v", told(page), err)
		}
		break
	}
	if got, want := asked(), []string{"", "filtered-progress", "filtered-progress"}; !slices.Equal(got, want) {
		t.Errorf("asked after %q, want %q", got, want)
	}
}

// A first request can fail before there is a position; the next loop starts without After.
func TestFollowLogInitialErrorHasEmptyPosition(t *testing.T) {
	client, asked := followed(t, scripted(
		peer.Refusal(faultPermissionDenied),
		logPage{lines: []int{7}, next: "restarted"}.reply(),
		peer.Refusal(faultPermissionDenied),
	))
	op := admin.ReadLog()
	follower := client.FollowLog("app", op, often)
	var firstErr error
	for _, err := range follower.Pages(patient(t)) {
		firstErr = err
	}
	if !errors.Is(firstErr, shamir.ErrPermissionDenied) || follower.Position() != "" {
		t.Fatalf("initial position after error: %q, %v", follower.Position(), firstErr)
	}

	var lastErr error
	for page, err := range follower.Pages(patient(t)) {
		if err == nil && told(page) != "7" {
			t.Errorf("restarted page %q", told(page))
		}
		lastErr = err
	}
	if !errors.Is(lastErr, shamir.ErrPermissionDenied) || follower.Position() != "restarted" {
		t.Errorf("restarted position after error: %q, %v", follower.Position(), lastErr)
	}
	if got, want := asked(), []string{"", "", "restarted"}; !slices.Equal(got, want) {
		t.Errorf("asked after %q, want %q", got, want)
	}
}

func TestFollowLogRetriesOnSameFollower(t *testing.T) {
	client, asked := followed(t, scripted(
		logPage{lines: []int{1}, next: "first"}.reply(),
		peer.Refusal(faultPermissionDenied),
		logPage{lines: []int{1, 2}, next: "second"}.reply(),
	))
	follower := client.FollowLog("app", admin.ReadLog(), often)
	var first []string
	var firstErr error
	for page, err := range follower.Pages(patient(t)) {
		if err != nil {
			firstErr = err
			break
		}
		first = append(first, told(page))
	}
	if !slices.Equal(first, []string{"1"}) || !errors.Is(firstErr, shamir.ErrPermissionDenied) || follower.Position() != "first" {
		t.Fatalf("first iteration: pages %q, position %q, error %v", first, follower.Position(), firstErr)
	}
	var retried []string
	for page, err := range follower.Pages(patient(t)) {
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		retried = append(retried, told(page))
		break
	}
	if !slices.Equal(retried, []string{"2"}) {
		t.Errorf("same-follower retry repeated old lines: %q", retried)
	}
	if got, want := asked(), []string{"", "first", "first"}; !slices.Equal(got, want) {
		t.Errorf("asked after %q, want %q", got, want)
	}
}

// A supplied After replaces an earlier one in the builder and advances over multiple pages.
func TestFollowLogSuppliedAfter(t *testing.T) {
	client, asked := followed(t, scripted(
		logPage{lines: []int{1}, next: "first-page"}.reply(),
		logPage{lines: []int{2}, next: "second-page"}.reply(),
		peer.Refusal(faultPermissionDenied),
	))
	op := admin.ReadLog().After("earlier").After("supplied")
	follower := client.FollowLog("app", op, often)
	if got := follower.Position(); got != "supplied" {
		t.Fatalf("initial position: %q, want supplied", got)
	}
	var got []string
	var lastErr error
	for page, err := range follower.Pages(patient(t)) {
		if err == nil {
			got = append(got, told(page))
		}
		lastErr = err
	}
	if want := []string{"1", "2"}; !slices.Equal(got, want) {
		t.Errorf("pages %q, want %q", got, want)
	}
	if !errors.Is(lastErr, shamir.ErrPermissionDenied) || follower.Position() != "second-page" {
		t.Errorf("position after two pages and error: %q, %v", follower.Position(), lastErr)
	}
	if want := []string{"supplied", "first-page", "second-page"}; !slices.Equal(asked(), want) {
		t.Errorf("asked after %q, want %q", asked(), want)
	}
}

// An overlapping Pages loop is refused without disturbing the active loop's progress.
func TestFollowLogOverlappingPages(t *testing.T) {
	client, asked := followed(t, scripted(
		logPage{lines: []int{1}, next: "active-progress"}.reply(),
		logPage{lines: []int{2}, next: "active-progress-2"}.reply(),
		peer.Refusal(faultPermissionDenied),
	))
	follower := client.FollowLog("app", admin.ReadLog(), often)
	var got []string
	var overlapErr error
	var lastErr error
	for page, err := range follower.Pages(patient(t)) {
		if err != nil {
			lastErr = err
			continue
		}
		got = append(got, told(page))
		if len(got) == 1 {
			for _, err := range follower.Pages(patient(t)) {
				overlapErr = err
			}
			if position := follower.Position(); position != "active-progress" {
				t.Errorf("overlapping loop changed active position to %q", position)
			}
		}
	}
	if !errors.Is(overlapErr, shamir.ErrInvalid) {
		t.Errorf("overlapping loop error: %v, want ErrInvalid", overlapErr)
	}
	if want := []string{"1", "2"}; !slices.Equal(got, want) {
		t.Errorf("active pages %q, want %q", got, want)
	}
	if !errors.Is(lastErr, shamir.ErrPermissionDenied) || follower.Position() != "active-progress-2" {
		t.Errorf("active loop ended at %q with %v", follower.Position(), lastErr)
	}
	if want := []string{"", "active-progress", "active-progress-2"}; !slices.Equal(asked(), want) {
		t.Errorf("asked after %q, want %q", asked(), want)
	}
}

// A server that does not answer a log request ends it by the request timeout, not ctx.
func TestFollowLogSilentServer(t *testing.T) {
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
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	defer time.AfterFunc(peer.Patience, leave).Stop()
	var last error
	for _, err := range client.FollowLog("app", admin.ReadLog(), often).Pages(ctx) {
		last = err
	}
	if !errors.Is(last, shamir.ErrCanceled) || ctx.Err() != nil || asked.Load() > 2 {
		t.Errorf("got %v with ctx error %v after %d unanswered requests", last, ctx.Err(), asked.Load())
	}
}

// A self-feeding request does not poll without pause beyond 1024 new lines.
func TestFollowLogSelfFeedingPause(t *testing.T) {
	ctx, leave := context.WithCancel(patient(t))
	defer leave()
	var mu sync.Mutex
	count := 0
	client, _ := startWithKey(t, only(opReadLog, &script{answers: []func(*peer.Asked) (any, error){func(*peer.Asked) (any, error) {
		mu.Lock()
		count++
		current := count
		mu.Unlock()
		return logPage{lines: []int{current}, next: fmt.Sprintf("p%d", current)}.reply(), nil
	}}}))
	pages := 0
	for page, err := range client.FollowLog("app", admin.ReadLog().Limit(1), shamir.WaitEvery(time.Hour)).Pages(ctx) {
		if err != nil {
			break
		}
		pages += len(page.Lines)
		if pages == maxLogLinesForTest {
			time.AfterFunc(50*time.Millisecond, leave)
		}
		if pages > maxLogLinesForTest {
			t.Errorf("self-feeding follower continued past %d lines", maxLogLinesForTest)
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if count != maxLogLinesForTest || pages != maxLogLinesForTest {
		t.Errorf("got %d requests and %d lines; want consumer cancellation at %d", count, pages, maxLogLinesForTest)
	}
}

const maxLogLinesForTest = 1024

// numbers are all of them from the first to the last one.
func numbers(first, last int) []int {
	var all []int
	for number := first; number <= last; number++ {
		all = append(all, number)
	}
	return all
}

func TestErrorsOfFollowLog(t *testing.T) {
	page := logPage{lines: []int{1}, next: "a"}.reply()
	for name, test := range map[string]struct {
		op      admin.ReadLogOp
		answers []any
		options []shamir.WaitOption
		code    shamir.Code
		pages   int
		asked   int
	}{
		"the log file":              {admin.ReadLog().Source(admin.LogFile), []any{page}, nil, shamir.ErrInvalid, 0, 0},
		"no pause":                  {admin.ReadLog(), []any{page}, []shamir.WaitOption{shamir.WaitEvery(0)}, shamir.ErrInvalid, 0, 0},
		"a wrong operation":         {admin.ReadLog().Limit(0), []any{page}, nil, shamir.ErrInvalid, 0, 0},
		"no right":                  {admin.ReadLog(), []any{peer.Refusal(faultPermissionDenied)}, nil, shamir.ErrPermissionDenied, 0, 1},
		"busy for too long":         {admin.ReadLog(), []any{page, peer.Refusal(faultServerBusy)}, nil, shamir.ErrServerBusy, 1, 3},
		"a page without its end":    {admin.ReadLog(), []any{page, logPage{withoutContinuation: true}.reply()}, nil, shamir.ErrProtocol, 1, 2},
		"Until":                     {admin.ReadLog().Until(time.Now()), nil, nil, shamir.ErrInvalid, 0, 0},
		"the ring, by its name":     {admin.ReadLog().Source(admin.LogRing), []any{page, peer.Refusal(faultInternal)}, nil, "internal", 1, 2},
		"an option that is nothing": {admin.ReadLog(), []any{page, peer.Refusal(faultInternal)}, []shamir.WaitOption{nil}, "internal", 1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			client, asked := followed(t, scripted(test.answers...))
			pages := 0
			var last error
			for _, err := range client.FollowLog("app", test.op, append([]shamir.WaitOption{often}, test.options...)...).Pages(patient(t)) {
				if last != nil {
					t.Fatalf("the loop goes on after %v", last)
				}
				if last = err; err == nil {
					pages++
				}
			}
			if !errors.Is(last, test.code) || pages != test.pages || len(asked()) != test.asked {
				t.Errorf("after %d pages and %d questions: %v, want %s after %d and %d", pages, len(asked()), last, test.code, test.pages, test.asked)
			}
		})
	}
}
