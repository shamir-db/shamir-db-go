package link

import (
	"errors"
	"testing"
	"time"
)

func TestLastReadAndAcceptedRetainMonotonicTimes(t *testing.T) {
	read, accepted := time.Now(), time.Now()
	l := &Link{}
	l.setLastRead(read)
	l.setLastAccepted(accepted)

	for name, pair := range map[string][2]time.Time{
		"last read":     {l.LastRead(), read},
		"last accepted": {l.LastAccepted(), accepted},
	} {
		got, want := pair[0], pair[1]
		if got != want {
			t.Errorf("%s = %v, want the original timestamp %v", name, got, want)
		}
		wallOnly := time.Unix(0, want.UnixNano()).In(want.Location())
		if got == wallOnly {
			t.Errorf("%s lost its monotonic clock", name)
		}
	}
}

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
	p.goOn()
	if got := p.refused(0, first); got != 0 || p.calm != nil {
		t.Errorf("an old refusal makes a pause of %v", got)
	}

	// The server takes none of those that come after the pauses.
	for i, want := range []time.Duration{200 * ms, 400 * ms, 800 * ms, time.Second, time.Second, time.Second} {
		if got := p.refused(p.pauses, first); got != want {
			t.Errorf("the pause %d is %v, want %v", i+2, got, want)
		}
		// This one was at work for long, and says nothing about the server of now.
		p.taken(p.pauses - 2)
		p.goOn()
	}
	p.taken(p.pauses)
	if got := p.refused(p.pauses, first); got != firstPause {
		t.Errorf("after an answer the pause is %v", got)
	}
	p.goOn()

	// The server takes some of each round, but the refusal of another one is always there first.
	for range 5 {
		if got := p.refused(p.pauses, first); got > firstPause*2 {
			t.Errorf("although the server takes requests the pause is %v", got)
		}
		p.taken(p.pauses - 1)
		p.goOn()
		if p.length != 0 {
			t.Errorf("the next pause would be longer than %v", p.length)
		}
	}
}

// Those who were refused go before all others, until the last of them is on its way.
func TestTurn(t *testing.T) {
	var p pace
	p.comesBack()
	p.comesBack()
	turn := p.turn
	p.goesOn()
	select {
	case <-turn:
		t.Error("the others go before the second one")
	default:
	}
	p.comesBack()
	p.goesOn()
	p.goesOn()
	if _, waits := <-turn; waits || p.turn != nil || p.back != 0 {
		t.Errorf("the turn is not over: %+v", p)
	}
	p.comesBack()
	if p.turn == nil || p.turn == turn {
		t.Error("the next one has no turn")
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
