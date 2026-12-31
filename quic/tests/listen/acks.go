package listen

import (
	"sync"

	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"

	"github.com/shamir-db/shamir-db-go/quic/internal/parts"
)

// acks knows how much of the stream the client has acknowledged. The real server asks its
// library for that; this one tells it only in its log.
type acks struct {
	mu sync.Mutex
	// away are the parts of the stream in the packets that are on their way.
	away map[int64][]*qlog.StreamFrame
	// arrived counts the end of the stream as one more byte.
	arrived parts.Parts
	// more is closed and replaced when something has arrived.
	more chan struct{}
}

func newAcks() *acks { return &acks{away: map[int64][]*qlog.StreamFrame{}, more: make(chan struct{})} }

// AddProducer implements qlogwriter.Trace.
func (a *acks) AddProducer() qlogwriter.Recorder { return a }

// Close implements qlogwriter.Recorder.
func (a *acks) Close() error { return nil }

// RecordEvent implements qlogwriter.Recorder.
func (a *acks) RecordEvent(event qlogwriter.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch packet := event.(type) {
	case qlog.PacketSent:
		if packet.Header.PacketType != qlog.PacketType1RTT {
			return
		}
		for _, frame := range packet.Frames {
			if part, isStream := frame.Frame.(*qlog.StreamFrame); isStream {
				number := int64(packet.Header.PacketNumber)
				a.away[number] = append(a.away[number], part)
			}
		}
	case qlog.PacketReceived:
		if packet.Header.PacketType != qlog.PacketType1RTT {
			return
		}
		for _, frame := range packet.Frames {
			if ack, isAck := frame.Frame.(*qlog.AckFrame); isAck {
				a.take(ack)
			}
		}
	}
}

// take needs the mutex.
func (a *acks) take(ack *qlog.AckFrame) {
	for number, sent := range a.away {
		for _, acked := range ack.AckRanges {
			if number < int64(acked.Smallest) || number > int64(acked.Largest) {
				continue
			}
			for _, part := range sent {
				end := part.Offset + part.Length
				if part.Fin {
					end++
				}
				a.arrived.Add(part.Offset, end)
			}
			delete(a.away, number)
			close(a.more)
			a.more = make(chan struct{})
			break
		}
	}
}

// wait returns when the client has the first bytes of the stream, or when over is closed.
func (a *acks) wait(bytes int64, over <-chan struct{}) {
	for {
		a.mu.Lock()
		has, more := a.arrived.Front(), a.more
		a.mu.Unlock()
		if has >= bytes {
			return
		}
		select {
		case <-more:
		case <-over:
			return
		}
	}
}
