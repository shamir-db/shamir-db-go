package keeper

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	const s = time.Second
	for i, whole := range []time.Duration{s, 2 * s, 4 * s, 8 * s, 16 * s, 30 * s, 30 * s, 30 * s} {
		try := i + 1
		if got := backoff(try, 0); got != whole {
			t.Errorf("try %d without chance: %v, want %v", try, got, whole)
		}
		if got := backoff(try, 0.5); got != whole/4*3 {
			t.Errorf("try %d with half of the chance: %v, want %v", try, got, whole/4*3)
		}
		if got := backoff(try, 1); got < whole/2 || got < gap {
			t.Errorf("try %d with all of the chance: %v", try, got)
		}
	}
	if got := backoff(1000, 0); got != longestPause {
		t.Errorf("a late try: %v", got)
	}
}

// TestPace books connections as fast as it can: no second has more than two.
func TestPace(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	p := NewPace()
	for i := range 6 {
		if got, want := p.book(start), time.Duration(i)*gap; got != want {
			t.Errorf("connection %d waits %v, want %v", i, got, want)
		}
	}
	later := start.Add(time.Minute)
	if got := p.book(later); got != 0 {
		t.Errorf("a connection after a minute waits %v", got)
	}
	// The minute has not saved anything up.
	if got := p.book(later); got != gap {
		t.Errorf("the next one waits %v", got)
	}
}
