package shamir

import (
	"context"
	"crypto/tls"

	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
)

// WithQUIC lets the client reach the addresses shamir+quic://. A program does not call it: it
// gives the option quic.Transport() of the module github.com/shamir-db/shamir-db-go/quic, which
// does. QUIC is a module of its own, so that a program without it needs no QUIC library.
//
// The dialer changes nothing for the other addresses, and it can not make the login weaker by
// mistake. The client makes the TLS configuration, takes the value that the login is bound to
// out of the TLS state itself, and refuses a connection
//
//   - without a complete handshake of TLS 1.3, or without the exporter of TLS;
//   - with another application protocol than shamir/1;
//   - that continues an earlier TLS session, because early data can be replayed;
//   - whose certificate is not one of WithRoots for the host, when that option is given.
//
// The bytes of another connection than that of the TLS state fail in the login, because the
// server signs the exporter of the connection that it has itself. What the client can not see is
// in the description of QUICConn. After the login a dialer sees all that goes over its
// connection and can change it: take only one that you trust like your own code.
func WithQUIC(dial QUICDialer) Option {
	return func(o *options) {
		if dial == nil {
			o.fail(invalid("the dialer of QUIC is nil", nil))
			return
		}
		o.quic = func(ctx context.Context, address string, config *tls.Config) (channel.QUICConn, error) {
			conn, err := dial(ctx, address, config)
			if err != nil {
				return nil, err
			}
			return conn, nil
		}
	}
}

// QUICDialer opens a QUIC connection to address, a host and a port, and the one stream that the
// protocol has. It uses config as it is, tries no other transport, and returns soon after ctx has
// ended, without anything left behind.
//
// A certificate that is refused stays a *tls.CertificateVerificationError in the chain of the
// error, and an alert of TLS a tls.AlertError.
type QUICDialer func(ctx context.Context, address string, config *tls.Config) (QUICConn, error)

// QUICConn is a QUIC connection with its one stream. One goroutine reads. Two may write at the
// same time, and the bytes of one Write stay together. Close and Abort come from any goroutine,
// also while others read and write.
//
// Whoever makes one has to keep what the client can not check: all bytes go over the connection
// of ConnectionState, in their order and none lost, none is sent before the handshake is
// complete, and an end that is not a word of the server is never io.EOF.
type QUICConn interface {
	// Read gives the bytes of the server. It returns io.EOF only when all of them were read, the
	// server has ended the stream behind them, and has closed the connection with the code 0.
	// Every other end is another error: silence, a reset, another code, an end of the stream
	// without a close behind it, and a close without an end of the stream before it. A server
	// that stops ends the stream too, and closes with the code 1 then, so Read waits a moment for
	// the code. The reason for all this is the login, where the client takes io.EOF for a
	// refusal and does not send the password again.
	Read(p []byte) (int, error)
	// Write keeps nothing of p when it returns. It returns io.EOF when the server reads no
	// further, or the connection has ended and this side has not done it. Then Read knows the
	// rest: what the server has sent before that, and what the end was.
	Write(p []byte) (int, error)
	// ConnectionState is the TLS state of this very connection, as crypto/tls gives it.
	ConnectionState() tls.ConnectionState
	// Close ends the stream behind what was written, gives the server time to take it, a few
	// seconds at most, and closes the connection with the code 0.
	Close() error
	// Abort closes the connection at once. Every other call returns then, Close too, and nothing
	// of the connection is left.
	Abort()
}
