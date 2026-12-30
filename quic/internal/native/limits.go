// Package native has the client's side of the native profile of QUIC, as TRANSPORT_QUIC.md of
// the server describes it: version 1, one stream of the client, no early data, no datagrams.
package native

import (
	"cmp"
	"context"
	"time"

	quicgo "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlogwriter"
)

// The bounds of a connection. They are those of the server's crate shamir-transport-quic.
const (
	// receiveWindow is what the server may send ahead of the reader.
	receiveWindow = 2 << 20
	idle          = 30 * time.Second
	keepAlive     = 10 * time.Second
	shutdownWait  = 2 * time.Second
)

// Codes with which a side closes in an orderly way.
const (
	codeNormal   quicgo.ApplicationErrorCode = 0
	codeShutdown quicgo.ApplicationErrorCode = 1
)

// stagger is the time between the tries of two addresses of one name (RFC 8305, 5).
const stagger = 250 * time.Millisecond

// Limits are what tests change. The zero value of each is the one of the protocol.
type Limits struct {
	// Idle is how long the server may be silent, and KeepAlive when it is asked for a sign.
	Idle, KeepAlive time.Duration
	// Shutdown is how long Close waits for the server.
	Shutdown time.Duration
}

func (l Limits) config(trace qlogwriter.Trace) *quicgo.Config {
	return &quicgo.Config{
		Versions: []quicgo.Version{quicgo.Version1},
		// The opening is bounded by its context.
		HandshakeIdleTimeout: idle,
		MaxIdleTimeout:       cmp.Or(l.Idle, idle),
		KeepAlivePeriod:      cmp.Or(l.KeepAlive, keepAlive),

		InitialStreamReceiveWindow: receiveWindow, MaxStreamReceiveWindow: receiveWindow,
		InitialConnectionReceiveWindow: receiveWindow, MaxConnectionReceiveWindow: receiveWindow,
		// The server opens no streams.
		MaxIncomingStreams: -1, MaxIncomingUniStreams: -1,

		Tracer: func(context.Context, bool, quicgo.ConnectionID) qlogwriter.Trace { return trace },
	}
}
