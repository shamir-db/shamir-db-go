package exchange

import (
	"context"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

const (
	// maxWaiting bounds the bytes of the pushes that wait on one link, of all subscriptions
	// together. Each push counts pushCost more than its data. Beyond that nobody reads them.
	maxWaiting = 64 << 20
	pushCost   = 128
	// maxQueues bounds the subscriptions of one link.
	maxQueues = 1 << 12
)

// Pushes keeps what the server sends for subscriptions. The first push may come right behind
// the reply that names the subscription, before anybody has read that reply. So while a
// request that subscribes is under way (see Exchange.Subscribe) every push is kept, and
// whoever has the reply takes the queue. A push that nobody can expect is thrown away. The
// numbers of subscriptions begin anew on every link.
type Pushes struct {
	mu    sync.Mutex
	links map[*link.Link]*arrivals
}

// arrivals are the pushes of one link. The mutex of Pushes is for them and for each Queue.
type arrivals struct {
	queues map[uint64]*Queue
	// expected counts the requests under way that subscribe.
	expected int
	bytes    int
	// lost: there were too many queues for a subscription that nobody has taken yet.
	lost bool
}

func newPushes() *Pushes { return &Pushes{links: map[*link.Link]*arrivals{}} }

// of finds the pushes of a link. It needs the mutex.
func (p *Pushes) of(l *link.Link) *arrivals {
	a := p.links[l]
	if a == nil {
		for old := range p.links {
			// Whoever has taken a queue of it holds it.
			select {
			case <-old.Gone():
				delete(p.links, old)
			default:
			}
		}
		a = &arrivals{queues: map[uint64]*Queue{}}
		p.links[l] = a
	}
	return a
}

func (p *Pushes) newQueue(l *link.Link, a *arrivals) *Queue {
	return &Queue{pushes: p, arrivals: a, link: l, more: make(chan struct{}, 1)}
}

// deliver is called by the goroutine that reads the link, so it never waits.
func (p *Pushes) deliver(l *link.Link, push frame.Push) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.links[l]
	if a == nil {
		return
	}
	q := a.queues[push.Subscription]
	if q == nil {
		if a.expected == 0 {
			return
		}
		if len(a.queues) >= maxQueues {
			a.lost = true
			return
		}
		q = p.newQueue(l, a)
		a.queues[push.Subscription] = q
	}
	q.add(push)
}

// expect keeps the pushes of a link for every number until settle is called. Then those are
// thrown away that nobody has taken.
func (p *Pushes) expect(l *link.Link) (settle func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.of(l)
	a.expected++
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if a.expected--; a.expected > 0 {
			return
		}
		a.lost = false
		for number, q := range a.queues {
			if !q.taken {
				q.empty()
				delete(a.queues, number)
			}
		}
	})
}

// Take gives the pushes of a subscription that the server has granted on l, from the first
// on. It has to stand before settle.
func (p *Pushes) Take(l *link.Link, subscription uint64) *Queue {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.of(l)
	q := a.queues[subscription]
	if q == nil {
		q = p.newQueue(l, a)
		q.full = a.lost
		a.queues[subscription] = q
	}
	q.taken = true
	return q
}

// Drop is for a subscription that has ended: what has come and what still comes is thrown
// away, and the number is free for another one.
func (p *Pushes) Drop(l *link.Link, subscription uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.links[l]
	if a == nil || a.queues[subscription] == nil {
		return
	}
	a.queues[subscription].empty()
	delete(a.queues, subscription)
}

// Queue has the pushes of one subscription in their order.
type Queue struct {
	pushes   *Pushes
	arrivals *arrivals
	link     *link.Link
	// more has room for the word that there is another push.
	more chan struct{}

	// The mutex of pushes is for the rest.
	waiting []frame.Push
	taken   bool
	// full: a push was lost, and none is kept after it.
	full bool
}

// ErrOverflow says that pushes were lost because nobody has read the queue.
var ErrOverflow error = fault.New(fault.Local, "push_overflow", "", "pushes of a subscription were lost: nobody has read them")

func costOf(push frame.Push) int { return pushCost + len(push.Data) }

func (q *Queue) add(push frame.Push) {
	if q.full {
		return
	}
	if cost := costOf(push); q.arrivals.bytes+cost > maxWaiting {
		q.full = true
	} else {
		q.waiting = append(q.waiting, push)
		q.arrivals.bytes += cost
	}
	select {
	case q.more <- struct{}{}:
	default:
	}
}

func (q *Queue) empty() {
	for _, push := range q.waiting {
		q.arrivals.bytes -= costOf(push)
	}
	q.waiting = nil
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
	q.pushes.mu.Lock()
	defer q.pushes.mu.Unlock()
	if len(q.waiting) == 0 {
		return frame.Push{}, q.full, false
	}
	push = q.waiting[0]
	q.waiting[0] = frame.Push{}
	q.waiting = q.waiting[1:]
	q.arrivals.bytes -= costOf(push)
	return push, false, true
}
