package shamir

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// The server ends a transaction that has had no request for longestIdle, and each one at the
// age of longestLife. It tells the client neither; they are constants of its source:
// DEFAULT_INTERACTIVE_TX_IDLE_TTL in shamir-sync (durability/tx/tx_registry.rs) and
// INTERACTIVE_TX_MAX_LIFETIME in shamir-server (engine/db_handler/handler/core.rs).
const (
	longestIdle = 30 * time.Second
	longestLife = 5 * time.Minute
)

// place is that of the one transaction which a session may have open. Each link has one.
type place struct {
	mu     sync.Mutex
	holder *Tx
	// left is closed when the holder is another one.
	left chan struct{}
}

// errOver ends the wait for a place whose link has ended.
var errOver = errors.New("the link has ended")

// take gives tx the place when nobody has it, or when the transaction of the holder has lived
// as long as the server lets it. That one is given back: nobody has told the server to end it.
func (p *place) take(ctx context.Context, over <-chan struct{}, tx *Tx) (forgotten *Tx, err error) {
	for {
		p.mu.Lock()
		holder, left := p.holder, p.left
		if holder == tx {
			p.mu.Unlock()
			return nil, nil
		}
		wait := time.Duration(0)
		if holder != nil {
			wait = holder.expires()
		}
		if wait <= 0 {
			p.set(tx)
			p.mu.Unlock()
			return holder, nil
		}
		p.mu.Unlock()
		// When its request ends, or its opening is answered, it has longestIdle from then on, and
		// nobody says so here. So this looks again before that is over.
		timer := time.NewTimer(min(wait, longestIdle))
		select {
		case <-left:
		case <-timer.C:
		case <-over:
			err = errOver
		case <-ctx.Done():
			err = ctx.Err()
		}
		timer.Stop()
		if err != nil {
			return nil, err
		}
	}
}

// set changes the holder. It needs the mutex.
func (p *place) set(tx *Tx) {
	if p.left != nil {
		close(p.left)
	}
	p.holder, p.left = tx, make(chan struct{})
}

// give leaves the place, if tx still has it.
func (p *place) give(tx *Tx) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.holder == tx {
		p.set(nil)
	}
}

// transactions are those of a client.
type transactions struct {
	mu     sync.Mutex
	places map[*link.Link]*place
	// last is the newest transaction, until the server has said that it is over. abandoned:
	// nobody will ask the server for its end.
	last      *Tx
	abandoned bool
	// unheard is the session that may have a transaction whose opening had no answer, or 0.
	// Nobody knows its number.
	unheard uint64
}

func (t *transactions) place(l *link.Link) *place {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.places[l]; p != nil {
		return p
	}
	for old := range t.places {
		select {
		case <-old.Gone():
			delete(t.places, old)
		default:
		}
	}
	if t.places == nil {
		t.places = map[*link.Link]*place{}
	}
	p := &place{}
	t.places[l] = p
	return p
}

func (t *transactions) begun(tx *Tx) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// The session has one at most, so this is the only one.
	t.last, t.abandoned, t.unheard = tx, false, 0
}

func (t *transactions) abandon(tx *Tx) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last != nil && t.last != tx && t.last.session == tx.session {
		// It has begun since, so the server has ended this one: a session has one at most.
		return
	}
	t.last, t.abandoned = tx, true
}

func (t *transactions) ended(tx *Tx) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == tx {
		t.last = nil
	}
}

// lost is a transaction that the session of s may still have and nobody else, or nil: it was
// abandoned, or the session has gone on after the loss of its link. It is rolled back also when
// its commit has no answer: either the commit was carried out, or it never will be.
func (t *transactions) lost(s sent) *Tx {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last != nil && s.session != 0 && t.last.session == s.session && (t.abandoned || t.last.link != s.link) {
		return t.last
	}
	return nil
}

func (t *transactions) unheardIn(session uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.unheard = session
}

// heard: the answer has come after all.
func (t *transactions) heard(session uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unheard == session {
		t.unheard = 0
	}
}

// isLeft reports whether the session may have a transaction that nobody works with. The server
// ends it, or the next opening does where its number is known.
func (t *transactions) isLeft(session uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return session != 0 && (t.unheard == session || t.abandoned && t.last != nil && t.last.session == session)
}

// pauseForLeft waits less than a second before the server is asked once more. It ends such a
// transaction after 30 to 35 seconds, and Begin has 35 by default: a long pause could miss it.
func pauseForLeft(ctx context.Context, try int) error { return pause(ctx, min(try, 3)) }
