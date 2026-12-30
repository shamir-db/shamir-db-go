package shamir

import (
	"context"
	"testing"
	"time"
)

// A request that ends something has time also when its caller has none left.
func TestTheTimeOfAnEnd(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	late, cancelLate := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	defer cancelLate()
	far, cancelFar := context.WithTimeout(context.Background(), time.Hour)
	defer cancelFar()
	for _, test := range []struct {
		name string
		ctx  context.Context
		want time.Duration
	}{
		{"no deadline", context.Background(), ending},
		{"a context that was cancelled", ended, ending},
		{"a deadline that has passed", late, leastEnding},
		{"a deadline that is far away", far, time.Hour},
	} {
		began := time.Now()
		own, cancel := forEnding(test.ctx)
		deadline, _ := own.Deadline()
		// The clock runs between the two moments, but not for long.
		if got := deadline.Sub(began); own.Err() != nil || got < test.want-time.Second || got > test.want+time.Minute {
			t.Errorf("%s: it has %v, want %v; %v", test.name, got, test.want, own.Err())
		}
		cancel()
		if own.Err() == nil {
			t.Errorf("%s: the context does not end", test.name)
		}
	}
	// Cancelled meanwhile, it ends 2 seconds after its begin, long before the deadline.
	own, end := forEnding(far)
	defer end()
	cancelFar()
	select {
	case <-own.Done():
	case <-time.After(time.Minute):
		t.Error("the end of the caller is not heard")
	}
}
