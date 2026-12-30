package crypto

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"io"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// SHA256 hashes the concatenation of parts.
func SHA256(parts ...[]byte) [32]byte {
	h := sha256.New()
	for _, part := range parts {
		h.Write(part)
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// HMAC is HMAC-SHA256.
func HMAC(key, message []byte) [32]byte {
	h := hmac.New(sha256.New, key)
	h.Write(message)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// HKDF derives 32 bytes with HKDF-SHA256.
func HKDF(secret, salt []byte, info string) (Secret, error) {
	out, err := hkdf.Key(sha256.New, secret, salt, info, 32)
	if err != nil {
		return Secret{}, fault.Wrap(fault.Local, fault.CodeEnvironment, "", "key derivation failed", err)
	}
	return ownSecret(out), nil
}

// Equal compares in constant time.
func Equal(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }

// Random fills out from r, or from crypto/rand when r is nil. The protocol
// forbids an all-zero nonce: such a draw is repeated once and then refused.
func Random(r io.Reader, out []byte) error {
	if r == nil {
		r = rand.Reader
	}
	for range 2 {
		if _, err := io.ReadFull(r, out); err != nil {
			return fault.Wrap(fault.Local, fault.CodeEnvironment, "", "the random source failed", err)
		}
		if !Zero(out) {
			return nil
		}
	}
	return fault.New(fault.Local, fault.CodeEnvironment, "", "the random source gives only zeros")
}

// Zero reports whether b has only zero bytes.
func Zero(b []byte) bool {
	var all byte
	for _, x := range b {
		all |= x
	}
	return all == 0
}
