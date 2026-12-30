// Package identity decides whether the server is the expected one: channel
// binding, the signatures over the challenge and over auth_ok, pins and
// rotations of the server's key.
package identity

import (
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

// Transport is the kind of a connection as the signatures name it.
type Transport uint8

const (
	// TCP is TCP, with TLS or without.
	TCP Transport = 1
	// WebSocket is the native WebSocket endpoint.
	WebSocket Transport = 2
	// Local is a Unix socket or a named pipe.
	Local Transport = 3
)

// Mode says how the login is bound to the channel under it.
type Mode uint8

const (
	// NoTLS is a channel without TLS: loopback or local.
	NoTLS Mode = 0
	// TLSExporter binds to the TLS session.
	TLSExporter Mode = 1
)

// The TLS exporter that binds a login: this label, no context, this length.
const (
	ExporterLabel = "EXPORTER-ShamirDB-AUTH-v1"
	ExporterBytes = 32
)

// Binding is what the transport guarantees about the channel.
type Binding struct {
	Listener  string
	Transport Transport
	Mode      Mode
	// Exporter is the TLS exporter, or zeros where Mode is NoTLS.
	Exporter crypto.Secret
}

// TLS returns the binding of a TCP connection with TLS.
func TLS(exporter []byte) (Binding, error) { return withExporter("tcp", TCP, exporter) }

// WebSocketTLS returns the binding of a WebSocket connection with TLS.
func WebSocketTLS(exporter []byte) (Binding, error) { return withExporter("ws", WebSocket, exporter) }

// PlainTCP returns the binding of a loopback TCP connection without TLS.
func PlainTCP() Binding { return withoutTLS("tcp", TCP) }

// LocalSocket returns the binding of a Unix socket or a named pipe.
func LocalSocket() Binding { return withoutTLS("unix", Local) }

func withExporter(listener string, transport Transport, exporter []byte) (Binding, error) {
	b := Binding{Listener: listener, Transport: transport, Mode: TLSExporter, Exporter: crypto.NewSecret(exporter)}
	return b, b.Check()
}

func withoutTLS(listener string, transport Transport) Binding {
	zeros := make([]byte, ExporterBytes)
	return Binding{Listener: listener, Transport: transport, Mode: NoTLS, Exporter: crypto.NewSecret(zeros)}
}

// Check refuses a binding no transport of this client has. An exporter of
// zeros would be a TLS channel that is not bound.
func (b Binding) Check() error {
	exporter := b.Exporter.Bytes()
	good := b.Listener != "" && len(exporter) == ExporterBytes
	switch b.Transport {
	case TCP:
		good = good && (b.Mode == NoTLS || b.Mode == TLSExporter)
	case WebSocket:
		good = good && b.Mode == TLSExporter
	case Local:
		good = good && b.Mode == NoTLS
	default:
		good = false
	}
	if !good || crypto.Zero(exporter) != (b.Mode == NoTLS) {
		return fault.New(fault.Local, fault.CodeInput, "", "the channel binding is not one of a transport")
	}
	return nil
}

// Append adds the binding to a transcript.
func (b Binding) Append(t *crypto.Transcript) {
	t.Text(b.Listener).U8(uint8(b.Transport)).U8(uint8(b.Mode)).Bytes(b.Exporter.Bytes())
}

// Equal compares two bindings.
func (b Binding) Equal(o Binding) bool {
	return b.Listener == o.Listener && b.Transport == o.Transport && b.Mode == o.Mode &&
		crypto.Equal(b.Exporter.Bytes(), o.Exporter.Bytes())
}

// ChallengeTranscript is what the server signs in a challenge.
func ChallengeTranscript(c frame.Challenge, clientNonce [32]byte, b Binding) []byte {
	key := crypto.SHA256(c.ServerKey[:])
	out := []byte("SHAMIR-CHALLENGE-ID-v1")
	out = append(out, key[:]...)
	out = append(out, clientNonce[:]...)
	out = append(out, c.ServerNonce[:]...)
	out = append(out, c.Salt[:]...)
	out = c.KDF.Append(out)
	out = append(out, byte(b.Transport), byte(b.Mode))
	return append(out, b.Exporter.Bytes()...)
}

// AuthMessage is what the password proofs of both sides cover. version is
// frame.LoginVersion in every login; only old test data has another one.
func AuthMessage(account string, c frame.Challenge, clientNonce [32]byte, b Binding, version uint8) []byte {
	out := []byte("SHAMIR-AUTH-v1")
	out = append(out, byte(len(account)>>8), byte(len(account)))
	out = append(out, account...)
	out = append(out, clientNonce[:]...)
	out = append(out, c.ServerNonce[:]...)
	out = append(out, c.Salt[:]...)
	out = c.KDF.Append(out)
	out = append(out, byte(b.Transport), byte(b.Mode))
	out = append(out, b.Exporter.Bytes()...)
	return append(out, version)
}

// FinalTranscript is what the server signs in auth_ok.
func FinalTranscript(ok frame.AuthOK, authMessage []byte, b Binding) []byte {
	key := crypto.SHA256(ok.ServerKey[:])
	out := []byte("SHAMIR-IDENTITY-v1")
	out = append(out, key[:]...)
	out = append(out, byte(b.Transport), byte(b.Mode))
	out = append(out, b.Exporter.Bytes()...)
	out = append(out, authMessage...)
	out = append(out, ok.SessionID[:]...)
	return appendU64(out, ok.ExpiresAtNS)
}

func appendU64(b []byte, v uint64) []byte {
	return append(b, byte(v>>56), byte(v>>48), byte(v>>40), byte(v>>32), byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}
