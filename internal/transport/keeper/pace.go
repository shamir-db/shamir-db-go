package keeper

import (
	"context"
	"sync"
	"time"
)

const (
	// firstPause and longestPause bound what backoff doubles.
	firstPause   = time.Second
	longestPause = 30 * time.Second
	// gap is the shortest time between two connections to one server. The server
	// takes 10 a second from a network, and in the first minute after its start,
	// when every client comes back, a quarter of that in whole numbers: 2.
	gap = 500 * time.Millisecond
	// longestScatter bounds the pause before the first try after a loss: programs
	// that lost the server together do not come back together.
	longestScatter = 500 * time.Millisecond
)

// backoff is the pause before the connection number try, from 1 on: it doubles
// up to longestPause, and chance takes up to half of it away, so that clients
// that lost the server together do not come back together.
func backoff(try int, chance float64) time.Duration {
	whole := longestPause
	if shift := try - 1; shift < 5 {
		whole = min(whole, firstPause<<shift)
	}
	return whole - time.Duration(chance*float64(whole/2))
}

// Pace keeps the connections of this process to one server apart. It knows
// nothing of other clients in the same network.
type Pace struct {
	mu   sync.Mutex
	next time.Time
}

// NewPace returns a pace for one server.
func NewPace() *Pace { return &Pace{} }

// book takes the next free moment and returns how long it is until then.
func (p *Pace) book(now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	at := now
	if p.next.After(now) {
		at = p.next
	}
	p.next = at.Add(gap)
	return at.Sub(now)
}

func (p *Pace) wait(ctx context.Context, now time.Time, sleep func(context.Context, time.Duration) error) error {
	if d := p.book(now); d > 0 {
		return sleep(ctx, d)
	}
	return ctx.Err()
}
