package peer

import (
	"testing"
	"time"
)

// Patience is how long a test waits for what must happen. It passes only when something is
// broken, and is longer than the deadlines of the requests in the tests, so that their
// errors come first.
const Patience = 40 * time.Second

// Soon waits for a word, or for the end of a channel. When it does not come the test ends
// and says what it has waited for.
func Soon[T any](t testing.TB, what string, from <-chan T) T {
	t.Helper()
	select {
	case got := <-from:
		return got
	case <-time.After(Patience):
		t.Fatalf("waited %v in vain for %s", Patience, what)
		panic("not reached")
	}
}

// Held keeps a server waiting for the word of the test. It gives up in the end too, so that
// a test that has failed before the word does not hang.
func Held(until <-chan struct{}) {
	select {
	case <-until:
	case <-time.After(Patience):
	}
}
