package identity

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync/atomic"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// exporterLabel is the project's own label; the exporter has no context.
const exporterLabel = "EXPORTER-ShamirDB-AUTH-v1"

// TLS returns the binding of a TCP connection with TLS. state is
// ConnectionState() of the very connection that will carry the login: with
// the state of another one the server looks like an impostor.
func TLS(state tls.ConnectionState) (Binding, error) { return exported("tcp", TCP, state) }

// WebSocketTLS returns the binding of a WebSocket connection; state is the one
// of the TLS connection under it.
func WebSocketTLS(state tls.ConnectionState) (Binding, error) {
	return exported("ws", WebSocket, state)
}

// QUICTLS returns the binding of a QUIC connection; state is the one of the TLS
// handshake within it.
func QUICTLS(state tls.ConnectionState) (Binding, error) { return exported("quic", QUIC, state) }

func exported(listener string, transport Transport, state tls.ConnectionState) (Binding, error) {
	if !state.HandshakeComplete || state.Version != tls.VersionTLS13 {
		return Binding{}, fault.New(fault.Local, fault.CodeInput, "", "the login needs a complete TLS 1.3 handshake")
	}
	exporter, err := export(state)
	if err != nil {
		return Binding{}, fault.Wrap(fault.Local, fault.CodeInput, "", "the TLS connection has no exporter", err)
	}
	b := Binding{Listener: listener, Transport: transport, Mode: TLSExporter, Exporter: crypto.NewSecret(exporter)}
	clear(exporter)
	return b, b.Check()
}

// export asks a state for the exporter. One that somebody has put together without a
// handshake of crypto/tls has none, and panics.
func export(state tls.ConnectionState) (exporter []byte, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("the state is not that of a handshake")
		}
	}()
	return state.ExportKeyingMaterial(exporterLabel, nil, exporterBytes)
}

// EndWatch goes between the connection and crypto/tls and tells how the
// stream ended. crypto/tls reports a connection that was cut between two
// records exactly like one the server closed with close_notify, and anyone on
// the path can cut one.
type EndWatch struct {
	net.Conn
	cut atomic.Bool
}

// Watch wraps the connection to be given to tls.Client.
func Watch(conn net.Conn) *EndWatch { return &EndWatch{Conn: conn} }

// Read implements net.Conn.
func (w *EndWatch) Read(p []byte) (int, error) {
	n, err := w.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		w.cut.Store(true)
	}
	return n, err
}

// Cut reports, after TLS gave io.EOF, that the connection ended without
// close_notify: nobody can say who ended it.
func (w *EndWatch) Cut() bool { return w.cut.Load() }
