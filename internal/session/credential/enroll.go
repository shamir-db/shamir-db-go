package credential

import (
	"context"

	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// Enrollment adds a login key to an account over a live session.
type Enrollment struct {
	// Account is the account of the session: the one of its login.
	Account string
	// ForUser is another account to enroll the key for; only an administrator may.
	ForUser string
	// Server is the pin of the session's server. It never comes from a reply.
	Server identity.Pin
}

// EnrollmentChallenge is the server's reply to Begin.
type EnrollmentChallenge struct {
	ID          string
	Nonce       []byte
	ExpiresAtNS uint64
}

// Begin returns the request body that asks for a challenge. label is what
// people will see in the list of keys.
func (e Enrollment) Begin(public [32]byte, label string) ([]byte, error) {
	target, _, err := e.names()
	if err != nil {
		return nil, err
	}
	return frame.BeginEnrollment(target, public, label)
}

// Add signs the challenge with the new key and returns the request body that
// completes the enrollment.
func (e Enrollment) Add(ctx context.Context, signer Signer, c EnrollmentChallenge) ([]byte, error) {
	target, _, err := e.names()
	if err != nil {
		return nil, err
	}
	if signer == nil {
		return nil, fault.New(fault.Local, fault.CodeInput, "enroll key", "the new login key is missing")
	}
	public := signer.PublicKey()
	transcript, err := e.Transcript(public, c)
	if err != nil {
		return nil, err
	}
	signature, err := Sign(ctx, signer, transcript)
	if err != nil {
		return nil, err
	}
	return frame.AddKey(target, c.ID, public, signature)
}

// Transcript is what the new key signs. A nonce of another length is refused:
// no server may choose the message.
func (e Enrollment) Transcript(public [32]byte, c EnrollmentChallenge) ([]byte, error) {
	_, signed, err := e.names()
	if err != nil {
		return nil, err
	}
	if len(c.Nonce) != 32 {
		return nil, fault.New(fault.Protocol, fault.CodeLayout, "enroll key", "the nonce of the challenge has not 32 bytes")
	}
	fingerprint := Fingerprint(public)
	return crypto.NewTranscript("SHAMIR-AUTH-KEY-ENROLL-v1").
		Bytes(e.Server[:]).
		Text(signed).
		Bytes(fingerprint[:]).
		Text(c.ID).
		Bytes(c.Nonce).
		U64(c.ExpiresAtNS).
		Finish(), nil
}

// names returns the target for the wire, empty for the session's own account,
// and the account that is signed.
func (e Enrollment) names() (target, signed string, err error) {
	if e.ForUser != "" {
		target, err = account.Normalize(e.ForUser)
		return target, target, err
	}
	signed, err = account.Normalize(e.Account)
	return "", signed, err
}
