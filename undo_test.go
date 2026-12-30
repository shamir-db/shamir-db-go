package shamir

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// A request that ends something has time also when its caller has none left.
func TestTheTimeOfAnEnd(t *testing.T) {
	for name, test := range map[string]struct {
		// deadline is that of the caller, cancel when it gives up; 0 is never.
		deadline, cancel time.Duration
		want             time.Duration
	}{
		"no deadline":                    {want: ending},
		"cancelled before":               {cancel: -1, want: leastEnding},
		"cancelled soon":                 {cancel: time.Second, want: leastEnding},
		"cancelled late":                 {cancel: 4 * time.Second, want: 4 * time.Second},
		"a deadline that is near":        {deadline: time.Second, want: leastEnding},
		"a deadline that is far":         {deadline: time.Hour, want: time.Hour},
		"cancelled long before that one": {deadline: time.Hour, cancel: time.Minute, want: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				if test.deadline > 0 {
					ctx, cancel = context.WithTimeout(context.Background(), test.deadline)
				}
				defer cancel()
				switch {
				case test.cancel < 0:
					cancel()
				case test.cancel > 0:
					defer time.AfterFunc(test.cancel, cancel).Stop()
				}
				began := time.Now()
				own, end := forEnding(ctx)
				defer end()
				<-own.Done()
				if lasted := time.Since(began); lasted != test.want {
					t.Errorf("it has %v, want %v", lasted, test.want)
				}
			})
		})
	}
}
