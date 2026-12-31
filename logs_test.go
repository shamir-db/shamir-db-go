package shamir_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	for page, err := range client.FollowLog(patient(t), "app", admin.ReadLog().MinLevel(admin.LogWarn), often) {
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
	for page, err := range client.FollowLog(patient(t), "app", admin.ReadLog().After(last), often) {
		if err != nil || told(page) != "3" {
			t.Errorf("got %q, %v", told(page), err)
		}
		break
	}
	if all := asked(); all[len(all)-1] != "h" {
		t.Errorf("another loop has begun after %q", all[len(all)-1])
	}
}

// After a full page more lines may be there, and they are asked for at once. After any other one
// the client pauses: the request itself may have written the new line.
func TestPauseOfFollowLog(t *testing.T) {
	for name, test := range map[string]struct {
		op admin.ReadLogOp
		// The client pauses after the last page.
		pages []logPage
	}{
		"full pages": {admin.ReadLog().Limit(2), []logPage{
			{lines: []int{2, 1}, next: "a"}, {lines: []int{3, 4}, next: "b"}, {lines: []int{5}, next: "c"},
		}},
		"a full page without a new line": {admin.ReadLog().Limit(1), []logPage{{lines: []int{2}, next: "a"}, {lines: []int{2}, next: "a"}}},
		"a page that is not full":        {admin.ReadLog(), []logPage{{lines: []int{2, 1}, next: "a"}}},
		"the largest limit":              {admin.ReadLog().Limit(5000), []logPage{{lines: numbers(1, 1024), next: "a"}, {lines: numbers(1025, 1026), next: "b"}}},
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
			for _, err := range client.FollowLog(ctx, "app", test.op, shamir.WaitEvery(time.Hour)) {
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
		"the ring, by its name":     {admin.ReadLog().Source(admin.LogRing), []any{page, peer.Refusal(faultInternal)}, nil, "internal", 1, 2},
		"an option that is nothing": {admin.ReadLog(), []any{page, peer.Refusal(faultInternal)}, []shamir.WaitOption{nil}, "internal", 1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			client, asked := followed(t, scripted(test.answers...))
			pages := 0
			var last error
			for _, err := range client.FollowLog(patient(t), "app", test.op, append([]shamir.WaitOption{often}, test.options...)...) {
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
