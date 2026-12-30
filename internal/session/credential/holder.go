package credential

import (
	"crypto/ed25519"
	"io"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

const (
	kindEd25519 = 1
	kindMAC     = 2
)

// Holder is the key of one session. The server knows its public side, or the
// same MAC key after a login with a password; every request proves it.
type Holder struct {
	kind byte
	key  crypto.Secret
}

// NewSessionKey makes the Ed25519 key of a session and returns its public key.
func NewSessionKey(random io.Reader) (Holder, [32]byte, error) {
	k, err := GenerateEd25519(random)
	if err != nil {
		return Holder{}, [32]byte{}, err
	}
	return Holder{kind: kindEd25519, key: k.private}, k.public, nil
}

// NewMACHolder makes the holder of a login with a password. It takes a copy of key.
func NewMACHolder(key crypto.Secret) Holder { return Holder{kind: kindMAC, key: key.Clone()} }

// Prove returns the kind byte and the proof over transcript.
func (h Holder) Prove(transcript []byte) ([]byte, error) {
	key := h.key.Bytes()
	switch {
	case h.kind == kindEd25519 && len(key) == ed25519.PrivateKeySize:
		return append([]byte{kindEd25519}, ed25519.Sign(key, transcript)...), nil
	case h.kind == kindMAC && len(key) == 32:
		mac := crypto.HMAC(key, transcript)
		return append([]byte{kindMAC}, mac[:]...), nil
	}
	return nil, fault.New(fault.Refused, fault.CodePrimaryLogin, "", "the key of the session was forgotten")
}

// Clone returns a holder with a key of its own.
func (h Holder) Clone() Holder { return Holder{kind: h.kind, key: h.key.Clone()} }

// Wipe clears the key.
func (h Holder) Wipe() { h.key.Wipe() }
