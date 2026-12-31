package link

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

type delayedProofChannel struct {
	binding identity.Binding
	answer  []byte
	writes  int
}

func (c *delayedProofChannel) Binding() identity.Binding { return c.binding }
func (c *delayedProofChannel) Read(context.Context, int) ([]byte, error) {
	return bytes.Clone(c.answer), nil
}
func (c *delayedProofChannel) Write(context.Context, []byte) error {
	c.writes++
	return nil
}
func (*delayedProofChannel) Cut() bool           { return false }
func (*delayedProofChannel) Close(time.Duration) {}

func TestLatePasswordProofDoesNotReachProofStage(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clockCalls := 0
	now := func() time.Time {
		clockCalls++
		if clockCalls <= 2 {
			return base
		}
		return base.Add(15 * time.Second)
	}
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	public := [32]byte(private[ed25519.SeedSize:])
	binding := identity.LocalSocket()
	pin := identity.PinOf(public)
	nonce := bytes.Repeat([]byte{0x42}, 32)
	h, err := login.NewPassword(login.PasswordConfig{
		Account: "alice", Password: crypto.NewSecret([]byte("correct horse")), Binding: binding,
		Trust: identity.Trust{Pin: &pin}, Now: now, Random: bytes.NewReader(nonce),
	})
	if err != nil {
		t.Fatal(err)
	}
	challenge := frame.Challenge{
		Salt: [crypto.SaltBytes]byte{1}, ServerNonce: [32]byte{2}, ServerKey: public,
		KDF: crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version},
	}
	signature := ed25519.Sign(private, identity.ChallengeTranscript(challenge, [32]byte(nonce), binding))
	copy(challenge.Signature[:], signature)
	answer, err := msgpack.Encode([]any{
		challenge.Salt[:], uint64(challenge.KDF.MemoryKB), uint64(challenge.KDF.Time), uint64(challenge.KDF.Parallelism), uint64(challenge.KDF.Version),
		challenge.ServerNonce[:], challenge.ServerKey[:], challenge.Signature[:], []byte{},
	})
	if err != nil {
		t.Fatal(err)
	}
	ch := &delayedProofChannel{binding: binding, answer: answer}
	_, stage, err := (exchange{derived: func() {}}).run(context.Background(), context.Background(), ch, h)
	var got *fault.Error
	if !errors.As(err, &got) || got.Code != fault.CodeExpired || stage != StageAnswered || ch.writes != 1 || clockCalls != 3 {
		t.Fatalf("late password proof: stage %v, writes %d, clock calls %d, err %v", stage, ch.writes, clockCalls, err)
	}
}
