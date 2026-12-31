package shamir

import (
	"cmp"
	"context"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/receipt"
)

const (
	// logLines is how many lines a page has without a Limit, and maxLogLines with a large one.
	logLines    = 100
	maxLogLines = 1024
	// ringLines is far more than the server keeps in its memory: no line with a number so far
	// below the newest one comes again.
	ringLines = 16 * maxLogLines
)

// FollowLog gives the lines of the log of the server as they are written: the newest ones that
// are there already, and then what follows, until ctx ends or the loop is left. db is any
// database that is there. It is for a superuser.
//
//	warnings := admin.ReadLog().MinLevel(admin.LogWarn)
//	for page, err := range client.FollowLog(ctx, "app", warnings) {
//		if err != nil {
//			return err
//		}
//		for _, line := range page.Lines {
//			...
//		}
//	}
//
// A page has at least one line, or says that some are missing. Its lines are in the order in
// which they were written, the first page too, and none comes twice. What is missing shows in
// receipt.Log:
//
//	Lost       so many lines were pushed out of the memory of the server before they were read
//	Restarted  the server was started again, and the lines from before that are gone
//	Truncated  the first page has no room for all lines that are there: a larger Limit has
//
// The client asks again at once after a full page, else after a pause, which WaitEvery changes.
// An error ends the loop, and ErrCanceled is the end of ctx. A lost connection and a server that
// is busy are passed over once, as Wait does it. To go on after an error or in another program,
// op gets After with the Continuation of the last page. The filters are not in it: op has them.
//
// Only the lines in the memory of the server can be followed, not its log file.
func (c *Client) FollowLog(ctx context.Context, db string, op admin.ReadLogOp, options ...WaitOption) iter.Seq2[receipt.Log, error] {
	return func(yield func(receipt.Log, error) bool) {
		w := waiting{every: waitPause}
		for _, option := range options {
			if option != nil {
				option(&w)
			}
		}
		asked := op.Operation().Tree
		if source, _ := tree.Get(asked, "source"); source == string(admin.LogFile) {
			w.err = invalid("FollowLog: only the lines in the memory of the server can be followed, not admin.LogFile", nil)
		}
		if w.err != nil {
			yield(receipt.Log{}, w.err)
			return
		}
		full := logLines
		if limit, given := tree.Get(asked, "limit"); given {
			full = int(min(unsigned(limit), maxLogLines))
		}
		op, seen := op, map[uint64]struct{}{}
		for {
			page, err := Wait(ctx, func(ctx context.Context) (receipt.Log, bool, error) {
				page, err := Fetch[receipt.Log](ctx, c, db, op)
				return page, err == nil, err
			}, options...)
			switch {
			case err != nil && ctx.Err() != nil:
				err = failed(ctx.Err(), outcome.Effects{}, NotApplied)
			case err == nil && page.Continuation == "":
				err = &Error{Code: ErrProtocol, Message: "the server does not say where the log goes on", Outcome: NotApplied}
			}
			if err != nil {
				yield(receipt.Log{}, err)
				return
			}
			op = op.After(page.Continuation)
			if page.Restarted {
				clear(seen)
			}
			isFull := len(page.Lines) >= full
			page.Lines = unseen(page.Lines, seen)
			isNews := len(page.Lines) > 0 || page.Lost > 0 || page.Restarted || page.Truncated
			if isNews && !yield(page, nil) {
				return
			}
			// A request may write a line itself, so new lines alone are no reason to hurry.
			if isFull && len(page.Lines) > 0 {
				continue
			}
			timer := time.NewTimer(w.every)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				yield(receipt.Log{}, failed(ctx.Err(), outcome.Effects{}, NotApplied))
				return
			}
		}
	}
}

// unseen gives the lines that no page had before, in the order in which they were written. While
// a line is still being written the server goes on before it, so that later ones come again.
func unseen(lines []receipt.LogLine, seen map[uint64]struct{}) []receipt.LogLine {
	number := func(line receipt.LogLine) uint64 {
		if line.Seq == nil {
			return 0
		}
		return *line.Seq
	}
	lines = slices.DeleteFunc(lines, func(line receipt.LogLine) bool {
		_, twice := seen[number(line)]
		return twice
	})
	slices.SortStableFunc(lines, func(a, b receipt.LogLine) int { return cmp.Compare(number(a), number(b)) })
	var newest uint64
	for _, line := range lines {
		// The numbers begin with 1.
		if newest = number(line); newest > 0 {
			seen[newest] = struct{}{}
		}
	}
	if len(seen) > 2*ringLines {
		maps.DeleteFunc(seen, func(seq uint64, _ struct{}) bool { return seq+ringLines < newest })
	}
	return lines
}
