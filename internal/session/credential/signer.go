// Package credential holds the keys of a login: the login key of the user, the
// key of one session, the enrollment of a login key and the change of a password.
package credential

import (
	"context"
	"crypto/ed25519"
	"io"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// Signer is an Ed25519 login key: in memory, in an agent or in a hardware
// module. Every signature is verified before it is sent.
type Signer interface {
	// PublicKey returns the raw public key.
	PublicKey() [32]byte
	// Sign signs message exactly as given. It may wait, until ctx ends.
	Sign(ctx context.Context, message []byte) ([]byte, error)
}

// Ed25519 is a login key in memory.
type Ed25519 struct {
	private crypto.Secret
	public  [32]byte
}

// NewEd25519 makes the key of a 32-byte seed. The caller clears its seed.
func NewEd25519(seed []byte) (*Ed25519, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "the seed of a login key has 32 bytes")
	}
	private := ed25519.NewKeyFromSeed(seed)
	k := &Ed25519{private: crypto.NewSecret(private), public: [32]byte(private[ed25519.SeedSize:])}
	clear(private)
	return k, nil
}

// GenerateEd25519 makes a new key from random, or from crypto/rand when random is nil.
func GenerateEd25519(random io.Reader) (*Ed25519, error) {
	var seed [ed25519.SeedSize]byte
	defer clear(seed[:])
	if err := crypto.Random(random, seed[:]); err != nil {
		return nil, err
	}
	return NewEd25519(seed[:])
}

// PublicKey implements Signer.
func (k *Ed25519) PublicKey() [32]byte { return k.public }

// Sign implements Signer.
func (k *Ed25519) Sign(_ context.Context, message []byte) ([]byte, error) {
	private := k.private.Bytes()
	if len(private) != ed25519.PrivateKeySize {
		return nil, fault.New(fault.Local, fault.CodeSigner, "", "the login key was wiped")
	}
	return ed25519.Sign(private, message), nil
}

// Wipe clears the private key.
func (k *Ed25519) Wipe() { k.private.Wipe() }

// String names the kind of the key and nothing of the key.
func (k *Ed25519) String() string { return "ed25519 login key" }

// Fingerprint names a public key to people and in the enrollment.
func Fingerprint(public [32]byte) [32]byte {
	return crypto.SHA256([]byte("SHAMIR-AUTH-KEY-FINGERPRINT-v1"), public[:])
}

// Sign asks signer for a signature and verifies it.
func Sign(ctx context.Context, signer Signer, message []byte) ([64]byte, error) {
	raw, err := signer.Sign(ctx, message)
	if err != nil {
		return [64]byte{}, fault.Wrap(fault.Local, fault.CodeSigner, "", "the login key did not sign", err)
	}
	if len(raw) != ed25519.SignatureSize || !crypto.VerifyStrict(signer.PublicKey(), message, [64]byte(raw)) {
		return [64]byte{}, fault.New(fault.Local, fault.CodeSigner, "", "the signature does not match the login key")
	}
	return [64]byte(raw), nil
}

// CheckKeyID checks the name the server gave a login key. The server closes
// the connection without a word on a bad one.
func CheckKeyID(id string) error {
	good := len(id) >= 1 && len(id) <= 64
	for i := 0; i < len(id); i++ {
		c := id[i]
		good = good && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_')
	}
	if !good {
		return fault.New(fault.Local, fault.CodeInput, "", "a key id has 1 to 64 letters, digits, '-' or '_'")
	}
	return nil
}
