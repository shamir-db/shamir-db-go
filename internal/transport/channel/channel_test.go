package channel

import (
	"context"
	"errors"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// TestLoopbackOnly: a name may stand for any address, so the address decides,
// before the first packet.
func TestLoopbackOnly(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:7334", "127.8.9.1:1", "[::1]:7334", "[::ffff:127.0.0.1]:1"} {
		if err := loopbackOnly(context.Background(), "tcp", addr, nil); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{"192.0.2.1:7334", "0.0.0.0:1", "[::]:1", "[2001:db8::1]:1", "[::ffff:192.0.2.1]:1"} {
		if err := loopbackOnly(context.Background(), "tcp", addr, nil); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v", addr, err)
		}
	}
	if err := loopbackOnly(context.Background(), "tcp", "localhost:1", nil); err == nil {
		t.Error("a name passes for an address")
	}
}
