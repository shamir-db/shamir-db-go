package shamir

import (
	"cmp"
	"context"
	"iter"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/receipt"
)

const (
	// maxLogLines is the largest page the server can return from its ring.
	maxLogLines = 1024
	// ringLines is far more than the server keeps in its memory: no line with a number so far
	// below the newest one comes again.
	ringLines = 16 * maxLogLines
)

// LogFollower follows the in-memory log of a server. Its position and duplicate tracking are
// kept between calls to Pages; a new follower does not share that tracking and may repeat lines.
// The database name is needed by the request but otherwise has no bearing on the log.
//
// Only lines in the server's memory can be followed, not its log file. The server keeps at most
// 1024 lines of all levels; filters may leave fewer. Limit is capped at 1024, and the reply
// budget may make a page shorter still.
//
// A request that times out is an error too. Check ctx.Err to tell a timeout of that request from
// a context that ended; the follower retains its latest position after either kind of error. Only
// one Pages loop may read a follower at a time; an overlapping loop gets ErrInvalid and does not
// change the active loop's position.
type LogFollower struct {
	client  *Client
	db      string
	op      admin.ReadLogOp
	options []WaitOption
	every   time.Duration
	invalid error

	mu       sync.RWMutex
	reading  atomic.Bool
	position string
	seen     map[uint64]struct{}
}

// FollowLog makes a follower for the in-memory log of the server. Pages asks for the newest
// available lines and then follows new ones. The database name is supplied with each request but
// need not name an existing database. It is for a superuser.
//
// Filters are applied by the server. Position advances even when a page has no lines because all
// its lines were filtered out, so it can be used with ReadLog().After to resume after an error.
// Lost may include lines at levels omitted by the filters, because the ring keeps all levels.
// Until is refused: a bounded time range cannot be followed. The ring may lose lines while a
// follower is paused.
//
// The request is repolled immediately whenever it returns new lines, including a short page,
// until 1024 new lines have been seen since the last pause. An idle page or that threshold causes
// a pause, one second by default. A request may write its own log line, so the threshold prevents
// self-feeding immediate polls. The server's reply budget caps pages at 1024 lines.
func (c *Client) FollowLog(db string, op admin.ReadLogOp, options ...WaitOption) *LogFollower {
	w := waiting{every: waitPause}
	for _, option := range options {
		if option != nil {
			option(&w)
		}
	}
	asked := op.Operation().Tree
	position, _ := tree.Get(asked, "continuation")
	f := &LogFollower{client: c, db: db, op: op, options: options, every: w.every, invalid: w.err,
		position: logPosition(position), seen: map[uint64]struct{}{}}
	if source, _ := tree.Get(asked, "source"); source == string(admin.LogFile) {
		f.invalid = invalid("FollowLog: only the lines in the memory of the server can be followed, not admin.LogFile", nil)
	}
	if _, bounded := tree.Get(asked, "through_time_ns"); bounded {
		f.invalid = invalid("FollowLog: Until can not be used for a log that is followed", nil)
	}
	return f
}

// Position is the continuation of the latest successfully received page, including a page whose
// lines were all filtered out. Before a page succeeds, it is the continuation supplied in After,
// or empty when none was supplied. It stays available after Pages yields an error. An empty
// Position means no page has succeeded and no After was supplied; restart without adding After. A
// non-empty Position can be passed to admin.ReadLog().After to resume with another follower.
func (f *LogFollower) Position() string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.position
}

// Pages gives pages of the log until ctx ends or the loop is left. Only one Pages loop may be
// active on a follower; another loop yields ErrInvalid without changing the active loop's
// position. Lines within a page are in write order; a Lost count means lines disappeared between
// positions and may include levels omitted by the filters, so no uninterrupted order is promised
// across such a gap. Lost, Restarted and Truncated report gaps in the in-memory ring.
//
// Position can be passed to admin.ReadLog().After to resume with another follower. That new
// follower has its own duplicate tracking, so it may repeat lines already yielded here.
func (f *LogFollower) Pages(ctx context.Context) iter.Seq2[receipt.Log, error] {
	return func(yield func(receipt.Log, error) bool) {
		if !f.reading.CompareAndSwap(false, true) {
			yield(receipt.Log{}, invalid("another loop reads this log follower", nil))
			return
		}
		defer f.reading.Store(false)
		if f.invalid != nil {
			yield(receipt.Log{}, f.invalid)
			return
		}
		linesSincePause := 0
		for {
			page, err := Wait(ctx, func(ctx context.Context) (receipt.Log, bool, error) {
				op := f.op
				if position := f.Position(); position != "" {
					op = op.After(position)
				}
				page, err := Fetch[receipt.Log](ctx, f.client, f.db, op)
				return page, err == nil, err
			}, f.options...)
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

			f.mu.Lock()
			f.position = page.Continuation
			if page.Restarted {
				clear(f.seen)
			}
			page.Lines = unseen(page.Lines, f.seen)
			f.mu.Unlock()

			linesSincePause += len(page.Lines)
			isNews := len(page.Lines) > 0 || page.Lost > 0 || page.Restarted || page.Truncated
			if isNews && !yield(page, nil) {
				return
			}
			if len(page.Lines) > 0 && linesSincePause < maxLogLines {
				continue
			}
			timer := time.NewTimer(f.every)
			select {
			case <-timer.C:
				linesSincePause = 0
			case <-ctx.Done():
				timer.Stop()
				yield(receipt.Log{}, failed(ctx.Err(), outcome.Effects{}, NotApplied))
				return
			}
		}
	}
}

// unseen gives lines no page of this follower had before, in write order. While a line is still
// being written, the server goes on before it, so that later ones may come again.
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

func logPosition(value any) string {
	position, _ := value.(string)
	return position
}
