package exchange

import (
	"context"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

const (
	// Bounds of one Queue. More than that means that nobody reads it.
	maxQueued      = 1 << 14
	maxQueuedBytes = 64 << 20
	// maxQueues bounds the subscriptions of one link.
	maxQueues = 1 << 12
)

// Pushes keeps what the server sends for subscriptions. The first push may come right behind
// the reply that names the subscription, before anybody has read that reply; so every push
// is kept from the first on, and whoever has the reply takes the queue or drops it. The
// numbers of subscriptions begin anew on every link.
type Pushes struct {
	mu     sync.Mutex
	queues map[*link.Link]map[uint64]*Queue
}

func newPushes() *Pushes { return &Pushes{queues: map[*link.Link]map[uint64]*Queue{}} }

// deliver is called by the goroutine that reads the link, so it never waits.
func (p *Pushes) deliver(l *link.Link, push frame.Push) {
	p.queue(l, push.Subscription).add(push)
}

func (p *Pushes) queue(l *link.Link, subscription uint64) *Queue {
	p.mu.Lock()
	defer p.mu.Unlock()
	queues := p.queues[l]
	if queues == nil {
		for old := range p.queues {
			// Whoever has taken a queue of it holds it.
			select {
			case <-old.Gone():
				delete(p.queues, old)
			default:
			}
		}
		queues = map[uint64]*Queue{}
		p.queues[l] = queues
	}
	q := queues[subscription]
	if q == nil {
		q = &Queue{link: l, more: make(chan struct{}, 1), full: len(queues) >= maxQueues}
		if !q.full {
			queues[subscription] = q
		}
	}
	return q
}

// Take gives the pushes of a subscription that the server has granted on l, from the first
// on.
func (p *Pushes) Take(l *link.Link, subscription uint64) *Queue { return p.queue(l, subscription) }

// Drop is for a subscription that nobody reads: what has come and what comes is thrown
// away.
func (p *Pushes) Drop(l *link.Link, subscription uint64) { p.queue(l, subscription).Drop() }

// Queue has the pushes of one subscription in their order.
type Queue struct {
	link *link.Link
	// more has room for the word that there is another push.
	more chan struct{}

	mu      sync.Mutex
	waiting []frame.Push
	bytes   int
	// full: a push was lost, and none is kept after it.
	full    bool
	dropped bool
}

// ErrOverflow says that pushes were lost because nobody has read the queue.
var ErrOverflow error = fault.New(fault.Local, "push_overflow", "", "pushes of a subscription were lost: nobody has read them")

func (q *Queue) add(push frame.Push) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.dropped || q.full:
		return
	case len(q.waiting) >= maxQueued || q.bytes+len(push.Data) > maxQueuedBytes:
		q.full = true
	default:
		q.waiting = append(q.waiting, push)
		q.bytes += len(push.Data)
	}
	select {
	case q.more <- struct{}{}:
	default:
	}
}

// Next waits for the next push. After the last one of a link that has ended it gives the
// cause of the end, and ErrOverflow where pushes were lost. One goroutine may call it.
func (q *Queue) Next(ctx context.Context) (frame.Push, error) {
	for {
		// Before the look at the queue: what the link had read is there then.
		gone := false
		select {
		case <-q.link.Gone():
			gone = true
		default:
		}
		push, full, ok := q.first()
		switch {
		case ok:
			return push, nil
		case full:
			return frame.Push{}, ErrOverflow
		case gone:
			return frame.Push{}, q.link.Err()
		}
		select {
		case <-q.more:
		case <-q.link.Gone():
		case <-ctx.Done():
			return frame.Push{}, ctx.Err()
		}
	}
}

func (q *Queue) first() (push frame.Push, full, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		return frame.Push{}, q.full, false
	}
	push = q.waiting[0]
	q.waiting[0] = frame.Push{}
	q.waiting = q.waiting[1:]
	q.bytes -= len(push.Data)
	return push, false, true
}

// Drop throws away what is there and what still comes.
func (q *Queue) Drop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiting, q.bytes, q.dropped = nil, 0, true
}
