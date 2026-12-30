package shamir

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// begunTx is a transaction that the server has just opened.
func begunTx() *Tx { return &Tx{begun: time.Now(), used: time.Now()} }

func mustTake(t *testing.T, p *place, tx *Tx) (forgotten *Tx) {
	t.Helper()
	forgotten, err := p.take(context.Background(), nil, tx)
	if err != nil {
		t.Fatal(err)
	}
	return forgotten
}

// A transaction that nobody ends gives its place away when the server has ended it.
func TestATransactionThatIsForgotten(t *testing.T) {
	use := func(tx *Tx) {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		tx.used = time.Now()
	}
	for name, test := range map[string]struct {
		// meanwhile is what happens to it while another one waits.
		meanwhile func(tx *Tx)
		want      time.Duration
		// left: it goes on for the one who works with it.
		left bool
	}{
		"never used": {want: longestIdle},
		"used after a while": {meanwhile: func(tx *Tx) {
			time.Sleep(20 * time.Second)
			use(tx)
		}, want: 50 * time.Second},
		"used all the time": {meanwhile: func(tx *Tx) {
			for range 100 {
				time.Sleep(10 * time.Second)
				use(tx)
			}
		}, want: longestLife},
		"a commit that lasts": {meanwhile: func(tx *Tx) {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			tx.working, tx.state = 1, txCommitting
		}, want: longestLife, left: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, first, second := &place{}, begunTx(), begunTx()
				if forgotten := mustTake(t, p, first); forgotten != nil {
					t.Error("an empty place was taken from somebody")
				}
				if test.meanwhile != nil {
					// A bubble may not end before all in it have ended.
					var work sync.WaitGroup
					defer work.Wait()
					work.Go(func() { test.meanwhile(first) })
					synctest.Wait()
				}
				began := time.Now()
				if forgotten := mustTake(t, p, second); forgotten != first {
					t.Errorf("the place was that of %p, not of %p", forgotten, first)
				}
				if waited := time.Since(began); waited != test.want {
					t.Errorf("it was given away after %v, want %v", waited, test.want)
				}
				if isOver := first.state == txOver; isOver == test.left || isOver && !strings.Contains(first.reason(), "nothing of it is in effect") {
					t.Errorf("the first one is in the state %d: %q", first.state, first.why)
				}
				// The end of the first one is no concern of the second.
				p.give(first)
				if p.holder != second {
					t.Error("the second one has lost its place")
				}
			})
		})
	}
}

func TestWaitingForAPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The server has not said yet that it has opened the first one, so nobody knows when it
		// ends.
		p, first := &place{}, &Tx{}
		mustTake(t, p, first)
		mustTake(t, p, first)
		over := make(chan struct{})
		waiting := make(chan error, 3)
		wait := func(ctx context.Context, over <-chan struct{}) {
			_, err := p.take(ctx, over, begunTx())
			waiting <- err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		go wait(ctx, nil)
		if err := <-waiting; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the end of the context: %v", err)
		}
		go wait(context.Background(), over)
		synctest.Wait()
		close(over)
		if err := <-waiting; !errors.Is(err, errOver) {
			t.Errorf("the end of the link: %v", err)
		}
		// One of two gets it, and the other one waits for that.
		for range 2 {
			go wait(context.Background(), nil)
		}
		synctest.Wait()
		began := time.Now()
		p.give(first)
		if err := <-waiting; err != nil || time.Since(began) != 0 {
			t.Errorf("the next one has waited %v: %v", time.Since(began), err)
		}
		if err := <-waiting; err != nil || time.Since(began) < longestIdle {
			t.Errorf("the last one has waited only %v: %v", time.Since(began), err)
		}
	})
}
