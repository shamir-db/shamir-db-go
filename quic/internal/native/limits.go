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

// Bounds of this side alone.
const (
	// stagger is the time between the tries of two addresses of one name (RFC 8305, 5).
	stagger = 250 * time.Millisecond
	// closeWait is how long the close of a server may come after the end of its stream. It
	// takes one round trip, and longer when a packet gets lost.
	closeWait = 3 * time.Second
	// grace is how long the tries that began before that of a wrong server may go on.
	grace = time.Second
	// maxLinger bounds what Abort waits for the last packets.
	maxLinger = 100 * time.Millisecond
)

// Codes with which a side closes in an orderly way.
const (
	codeNormal   quicgo.ApplicationErrorCode = 0
	codeShutdown quicgo.ApplicationErrorCode = 1
)

// Limits are what tests change. The zero value of each is the one of the protocol.
type Limits struct {
	// Idle is how long the server may be silent, and KeepAlive when it is asked for a sign.
	Idle, KeepAlive time.Duration
	// Shutdown is how long Close waits for the server, CloseWait how long Read waits for the
	// close behind the end of the stream, and Grace how long a try goes on after a wrong server
	// has answered to a later one.
	Shutdown, CloseWait, Grace time.Duration
	// Held hears that the server has closed the connection, before anything of it is given up.
	Held func()
	// Deaf and Hasty are what another version of the library may do: it says nothing of a close,
	// or it does not wait for what is not read.
	Deaf, Hasty bool
}

func (l Limits) config(trace qlogwriter.Trace) *quicgo.Config {
	config := &quicgo.Config{
		Versions: []quicgo.Version{quicgo.Version1},
		// The opening is bounded by its context.
		HandshakeIdleTimeout: idle,
		MaxIdleTimeout:       cmp.Or(l.Idle, idle),
		KeepAlivePeriod:      cmp.Or(l.KeepAlive, keepAlive),

		InitialStreamReceiveWindow: receiveWindow, MaxStreamReceiveWindow: receiveWindow,
		InitialConnectionReceiveWindow: receiveWindow, MaxConnectionReceiveWindow: receiveWindow,
		// The server opens no streams.
		MaxIncomingStreams: -1, MaxIncomingUniStreams: -1,
	}
	if !l.Deaf {
		config.Tracer = func(context.Context, bool, quicgo.ConnectionID) qlogwriter.Trace { return trace }
	}
	return config
}
