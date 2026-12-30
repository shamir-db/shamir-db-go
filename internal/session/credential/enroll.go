package credential

import (
	"context"

	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// Enrollment adds a login key to an account over a live session. Make it with
// OwnEnrollment or EnrollmentFor: which account gets the key is never left to
// an empty name.
type Enrollment struct {
	// forUser is what the server is told: nil for the account of the session.
	forUser *string
	account string
	server  identity.Pin
}

// OwnEnrollment adds a key to the account of the session itself. server is the
// pin of the session's server; it never comes from a reply.
func OwnEnrollment(own string, server identity.Pin) (Enrollment, error) {
	name, err := account.Normalize(own)
	if err != nil {
		return Enrollment{}, err
	}
	return Enrollment{account: name, server: server}, nil
}

// EnrollmentFor adds a key to the account of another user, which only an
// administrator may do. An empty name is refused.
func EnrollmentFor(user string, server identity.Pin) (Enrollment, error) {
	name, err := account.Normalize(user)
	if err != nil {
		return Enrollment{}, err
	}
	return Enrollment{forUser: &name, account: name, server: server}, nil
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
	if err := e.check(); err != nil {
		return nil, err
	}
	return frame.BeginEnrollment(e.forUser, public, label)
}

// Add signs the challenge with the new key and returns the request body that
// completes the enrollment.
func (e Enrollment) Add(ctx context.Context, signer Signer, c EnrollmentChallenge) ([]byte, error) {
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
	return frame.AddKey(e.forUser, c.ID, public, signature)
}

// Transcript is what the new key signs. A nonce of another length is refused:
// no server may choose the message.
func (e Enrollment) Transcript(public [32]byte, c EnrollmentChallenge) ([]byte, error) {
	if err := e.check(); err != nil {
		return nil, err
	}
	if len(c.Nonce) != 32 {
		return nil, fault.New(fault.Protocol, fault.CodeLayout, "enroll key", "the nonce of the challenge has not 32 bytes")
	}
	fingerprint := Fingerprint(public)
	return crypto.NewTranscript("SHAMIR-AUTH-KEY-ENROLL-v1").
		Bytes(e.server[:]).
		Text(e.account).
		Bytes(fingerprint[:]).
		Text(c.ID).
		Bytes(c.Nonce).
		U64(c.ExpiresAtNS).
		Finish(), nil
}

// check refuses an enrollment nobody made for an account.
func (e Enrollment) check() error {
	if e.account == "" {
		return fault.New(fault.Local, fault.CodeInput, "enroll key", "the enrollment is for no account")
	}
	return nil
}
