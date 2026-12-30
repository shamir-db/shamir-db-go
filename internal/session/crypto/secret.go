// Package crypto holds the primitives of the login: hashes, Argon2id, strict Ed25519
// verification, transcripts, and byte strings that do not print.
package crypto

import (
	"fmt"
	"io"
)

const redacted = "[redacted]"

// Secret is a byte string that no formatting shows. Copies share the bytes.
//
// Only a closure holds the bytes. fmt does not call the methods of a value in
// an unexported field but walks it by reflection, and with a verb that does
// not fit it follows even a pointer; reflection has no way into a closure.
type Secret struct {
	box func() *[]byte
}

// NewSecret takes a copy of b. The caller still owns b and clears it.
func NewSecret(b []byte) Secret {
	own := make([]byte, len(b))
	copy(own, b)
	return ownSecret(own)
}

// ownSecret takes b itself.
func ownSecret(b []byte) Secret {
	return Secret{box: func() *[]byte { return &b }}
}

// Bytes returns the bytes themselves, nil after Wipe. Do not keep or change them.
func (s Secret) Bytes() []byte {
	if s.box == nil {
		return nil
	}
	return *s.box()
}

// Len returns the number of bytes.
func (s Secret) Len() int { return len(s.Bytes()) }

// Clone returns a secret of its own with the same bytes.
func (s Secret) Clone() Secret { return NewSecret(s.Bytes()) }

// Wipe clears the bytes for every copy of s. It is best effort: copies the
// runtime or a library made are out of reach.
func (s Secret) Wipe() {
	if s.box == nil {
		return
	}
	bytes := s.box()
	clear(*bytes)
	*bytes = nil
}

// Format prints a placeholder for every verb.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// String returns a placeholder.
func (s Secret) String() string { return redacted }

// MarshalText returns a placeholder, which also covers JSON and structured logs.
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
