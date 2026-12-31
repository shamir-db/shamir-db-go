package native

import (
	"sync"

	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"

	"github.com/shamir-db/shamir-db-go/quic/internal/parts"
)

// tail saves the last bytes of the server. The server closes the connection as soon as the
// library has acknowledged everything, and the library throws away at a close what nobody has
// read yet: the reader would lose the last replies of a server that stops. So the loop of the
// connection waits at the close until all that has arrived was read, the end of the stream too.
//
// The only place at which the library lets somebody in between is its log: RecordEvent is called
// for a packet after its frames were handled, and before the connection ends because of them.
// That holds for quic-go v0.67.0, the only version this was tested with. When another one, which
// a program can get by another dependency, does it in another order, conn.Read gets a close
// without the end of the stream, which is an error. TestNothingIsLostAtAClose fails then.
type tail struct {
	// ended is closed when the server has ended its stream, over when this side ends the
	// connection, and taken when the close has to wait no longer.
	ended, over, taken chan struct{}
	// held, if it is not nil, hears of a close before it waits. isHasty does not let it wait.
	held    func()
	isHasty bool

	mu sync.Mutex
	// arrived is what the library has of the stream, and read counts what the reader has got.
	// size is the length of the stream once isEnded says that it is known.
	arrived    parts.Parts
	read, size int64
	// failed: the reader has got an error, so there is nothing more for it.
	isEnded, isHeld, isTaken, failed bool
}

func newTail(l Limits) *tail {
	return &tail{
		ended: make(chan struct{}), over: make(chan struct{}), taken: make(chan struct{}), held: l.Held, isHasty: l.Hasty,
	}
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
	if !t.isHeld || t.isTaken {
		return
	}
	// With the whole stream there the reader comes to its end, which is an error for it. Else it
	// waits for ever behind the last byte before the gap.
	isWhole := t.isEnded && t.arrived.Front() >= t.size
	if t.failed || !isWhole && t.read >= t.arrived.Front() {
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
			t.add(frame.Offset, frame.Offset+frame.Length, frame.Fin)
		case *qlog.ConnectionCloseFrame:
			t.hold()
		}
	}
}

func (t *tail) add(begin, end int64, isLast bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.arrived.Add(begin, end)
	if isLast && !t.isEnded {
		t.isEnded, t.size = true, end
		close(t.ended)
	}
}

// hold waits at the close for the reader.
func (t *tail) hold() {
	t.mu.Lock()
	t.isHeld = true
	t.settle()
	t.mu.Unlock()
	if t.held != nil {
		t.held()
	}
	if t.isHasty {
		return
	}
	select {
	case <-t.taken:
	case <-t.over:
	}
}
