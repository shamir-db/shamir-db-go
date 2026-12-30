package crypto

import (
	"context"
	"encoding/binary"

	"golang.org/x/crypto/argon2"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// SaltBytes is the length of an Argon2id salt.
const SaltBytes = 16

// Bounds of the Argon2id parameters a server may ask for. A server outside
// them could exhaust the client or weaken the password.
const (
	MinMemoryKB    = 19_456
	MaxMemoryKB    = 262_144
	MinTime        = 2
	MaxTime        = 8
	MinParallelism = 1
	MaxParallelism = 8
	Argon2Version  = argon2.Version
)

// KDFParams are Argon2id parameters.
type KDFParams struct {
	MemoryKB    uint32
	Time        uint32
	Parallelism uint32
	Version     uint8
}

// Check refuses parameters outside the bounds.
func (p KDFParams) Check() error {
	if p.MemoryKB < MinMemoryKB || p.MemoryKB > MaxMemoryKB ||
		p.Time < MinTime || p.Time > MaxTime ||
		p.Parallelism < MinParallelism || p.Parallelism > MaxParallelism ||
		p.Version != Argon2Version {
		return fault.New(fault.Protocol, fault.CodeKDF, "", "the Argon2id parameters are outside the client's bounds")
	}
	return nil
}

// Append adds the canonical 13-byte form to b.
func (p KDFParams) Append(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, p.MemoryKB)
	b = binary.BigEndian.AppendUint32(b, p.Time)
	b = binary.BigEndian.AppendUint32(b, p.Parallelism)
	return append(b, p.Version)
}

// PasswordKeys are the SCRAM keys of a password.
type PasswordKeys struct {
	Client Secret
	Server Secret
	Stored Secret
}

// DeriveKeys runs Argon2id and derives the SCRAM keys. It checks the bounds
// itself. It takes up to seconds and does not stop once begun: ctx is looked
// at before.
func DeriveKeys(ctx context.Context, password Secret, salt [SaltBytes]byte, params KDFParams) (*PasswordKeys, error) {
	if err := params.Check(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fault.Wrap(fault.Local, fault.CodeCanceled, "", "canceled before the key derivation", err)
	}
	salted := argon2.IDKey(password.Bytes(), salt[:], params.Time, params.MemoryKB, uint8(params.Parallelism), 32)
	client := HMAC(salted, []byte("Client Key"))
	server := HMAC(salted, []byte("Server Key"))
	stored := SHA256(client[:])
	keys := &PasswordKeys{Client: NewSecret(client[:]), Server: NewSecret(server[:]), Stored: NewSecret(stored[:])}
	clear(salted)
	clear(client[:])
	clear(server[:])
	clear(stored[:])
	return keys, nil
}

// Proof is client_key XOR HMAC(stored_key, message).
func (k *PasswordKeys) Proof(message []byte) [32]byte {
	proof := HMAC(k.Stored.Bytes(), message)
	for i, b := range k.Client.Bytes() {
		proof[i] ^= b
	}
	return proof
}

// VerifyServer reports whether signature is HMAC(server_key, message): the
// server knows the account's keys.
func (k *PasswordKeys) VerifyServer(message []byte, signature [32]byte) bool {
	want := HMAC(k.Server.Bytes(), message)
	return Equal(want[:], signature[:])
}

// Wipe clears the keys.
func (k *PasswordKeys) Wipe() {
	k.Client.Wipe()
	k.Server.Wipe()
	k.Stored.Wipe()
}
