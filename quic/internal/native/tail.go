package native

import (
	"cmp"
	"slices"
	"sync"

	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

// tail saves the last bytes of the server. The server closes the connection as soon as the
// library has acknowledged everything, and the library throws away at a close what nobody has
// read yet: the reader would lose the last replies of a server that stops. So the loop of the
// connection waits at the close until all that has arrived was read.
//
// The only place at which the library lets somebody in between is its log: RecordEvent is called
// for a packet after its frames were handled, and before the connection ends because of them.
// TestNothingIsLostAtAClose fails when another version does that in another order.
type tail struct {
	// ended is closed when the server has ended its stream, over when this side ends the
	// connection, and taken when the close has to wait no longer.
	ended, over, taken chan struct{}

	mu sync.Mutex
	// read counts what the reader has got, and front is how far the stream has arrived without a
	// gap. ahead is what has arrived behind one, in order.
	read, front int64
	ahead       []span
	// failed: the reader has got an error, so there is nothing more for it.
	isEnded, isHeld, isTaken, failed bool
}

type span struct{ begin, end int64 }

func newTail() *tail {
	return &tail{ended: make(chan struct{}), over: make(chan struct{}), taken: make(chan struct{})}
}

// took hears what a Read has given.
func (t *tail) took(n int, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.read += int64(n)
	t.failed = t.failed || err != nil
	t.settle()
}

// settle needs the mutex.
func (t *tail) settle() {
	if t.isHeld && !t.isTaken && (t.failed || t.read >= t.front) {
		t.isTaken = true
		close(t.taken)
	}
}

// AddProducer implements qlogwriter.Trace.
func (t *tail) AddProducer() qlogwriter.Recorder { return t }

// Close implements qlogwriter.Recorder.
func (t *tail) Close() error { return nil }

// RecordEvent implements qlogwriter.Recorder.
func (t *tail) RecordEvent(event qlogwriter.Event) {
	packet, isReceived := event.(qlog.PacketReceived)
	if !isReceived {
		return
	}
	for _, frame := range packet.Frames {
		switch frame := frame.Frame.(type) {
		case *qlog.StreamFrame:
			// There is one stream: the server may open none.
			t.arrived(span{frame.Offset, frame.Offset + frame.Length}, frame.Fin)
		case *qlog.ConnectionCloseFrame:
			t.hold()
		}
	}
}

// arrived hears of a part of the stream. They come in any order, and also twice.
func (t *tail) arrived(part span, isLast bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if isLast && !t.isEnded {
		t.isEnded = true
		close(t.ended)
	}
	if part.begin > t.front {
		// Behind all that begin no later. Mostly it is the next part of the last one.
		at, isThere := slices.BinarySearchFunc(t.ahead, part.begin, func(s span, begin int64) int { return cmp.Compare(s.begin, begin) })
		if isThere {
			at++
		}
		if at > 0 && t.ahead[at-1].end >= part.begin {
			t.ahead[at-1].end = max(t.ahead[at-1].end, part.end)
			return
		}
		t.ahead = slices.Insert(t.ahead, at, part)
		return
	}
	t.front = max(t.front, part.end)
	closed := 0
	for closed < len(t.ahead) && t.ahead[closed].begin <= t.front {
		t.front = max(t.front, t.ahead[closed].end)
		closed++
	}
	t.ahead = slices.Delete(t.ahead, 0, closed)
}

// hold waits at the close for the reader.
func (t *tail) hold() {
	t.mu.Lock()
	t.isHeld = true
	t.settle()
	t.mu.Unlock()
	select {
	case <-t.taken:
	case <-t.over:
	}
}
