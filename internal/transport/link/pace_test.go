package link

import (
	"errors"
	"testing"
	"time"
)

func TestPace(t *testing.T) {
	const ms = time.Millisecond
	first := errors.New("the first refusal")
	var p pace
	if got := p.refused(0, first); got != firstPause {
		t.Errorf("the first pause is %v", got)
	}
	// Those that were on their way with it, during the pause and behind it.
	if got := p.refused(0, errors.New("another one")); got != 0 || p.refusal != first {
		t.Errorf("a second refusal makes a pause of %v for %v", got, p.refusal)
	}
	p.taken(0)
	p.goOn()
	if got := p.refused(0, first); got != 0 || p.calm != nil || p.refusal != nil {
		t.Errorf("an old refusal makes a pause of %v", got)
	}

	// The server takes none of those that come after the pauses.
	for i, want := range []time.Duration{200 * ms, 400 * ms, 800 * ms, time.Second, time.Second, time.Second} {
		if got := p.refused(p.pauses, first); got != want {
			t.Errorf("the pause %d is %v, want %v", i+2, got, want)
		}
		// This one was sent before the pause and says nothing about the time after it.
		p.taken(p.pauses - 1)
		p.goOn()
	}
	p.taken(p.pauses)
	if got := p.refused(p.pauses, first); got != firstPause {
		t.Errorf("after an answer the pause is %v", got)
	}
}

// The writer and the caller hold a body, and the last of them clears it.
func TestTheLastWhoHoldsABodyClearsIt(t *testing.T) {
	c := &content{bytes: []byte("secret")}
	c.hold()
	c.hold()
	c.drop()
	if string(c.bytes) != "secret" {
		t.Errorf("a body that somebody needs is %q", c.bytes)
	}
	c.drop()
	if string(c.bytes) != "\x00\x00\x00\x00\x00\x00" {
		t.Errorf("a body that nobody needs is %q", c.bytes)
	}
}
