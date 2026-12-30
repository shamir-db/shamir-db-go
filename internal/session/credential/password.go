package credential

import (
	"context"
	"io"

	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// ActiveKeys says what a password change does to the login keys of the
// account. There is no default: the zero value is refused.
type ActiveKeys uint8

const (
	// KeepKeys leaves the login keys usable.
	KeepKeys ActiveKeys = iota + 1
	// RevokeKeys revokes every login key.
	RevokeKeys
)

// PasswordChangeConfig is what a password change needs to know.
type PasswordChangeConfig struct {
	// Account is the account of the session.
	Account string
	// Session is the identity of the live session.
	Session crypto.Secret
	// Binding is the channel of the live session.
	Binding identity.Binding
	Old     crypto.Secret
	New     crypto.Secret
	Keys    ActiveKeys
	// Random is crypto/rand when nil.
	Random io.Reader
}

// PasswordChange is one change of a password: Begin, then Answer. After the
// server accepted it every session of the account is over, this one included.
type PasswordChange struct {
	account string
	session crypto.Secret
	binding identity.Binding
	old     crypto.Secret
	new     crypto.Secret
	revoke  bool
	random  io.Reader
	nonce   [32]byte
	begun   bool
	ended   bool
}

// NewPasswordChange checks the input and the policy for the new password. It
// takes copies of the passwords; the caller wipes its own.
func NewPasswordChange(c PasswordChangeConfig) (*PasswordChange, error) {
	name, err := account.Normalize(c.Account)
	if err != nil {
		return nil, err
	}
	if err := c.Binding.Check(); err != nil {
		return nil, err
	}
	if c.Session.Len() != 32 || c.Old.Len() == 0 || c.Keys != KeepKeys && c.Keys != RevokeKeys {
		return nil, fault.New(fault.Local, fault.CodeInput, changeStep,
			"a live session, the old password and a choice about the login keys are needed")
	}
	if err := account.CheckNewPassword(c.New.Bytes()); err != nil {
		return nil, err
	}
	p := &PasswordChange{
		account: name, session: c.Session.Clone(), binding: c.Binding, old: c.Old.Clone(), new: c.New.Clone(),
		revoke: c.Keys == RevokeKeys, random: c.Random,
	}
	if err := crypto.Random(c.Random, p.nonce[:]); err != nil {
		p.Wipe()
		return nil, err
	}
	return p, nil
}

const changeStep = "change password"

// Begin returns the request body that asks for the challenge.
func (p *PasswordChange) Begin() ([]byte, error) {
	if p.begun || p.ended {
		return nil, p.wrongState()
	}
	p.begun = true
	return frame.PasswordChallengeRequest(p.nonce)
}

// PasswordChallenge is the server's reply to Begin.
type PasswordChallenge struct {
	ServerNonce []byte
	Salt        []byte
	KDF         crypto.KDFParams
}

// Answer returns the request body that changes the password. It runs Argon2id
// twice, which takes up to seconds, and wipes the passwords however it ends.
// The body holds the new keys: clear it after sending. If its reply is lost,
// only a login tells which password is valid.
func (p *PasswordChange) Answer(ctx context.Context, c PasswordChallenge) ([]byte, error) {
	if !p.begun || p.ended {
		return nil, p.wrongState()
	}
	defer p.Wipe()
	if len(c.ServerNonce) != 32 || crypto.Zero(c.ServerNonce) || len(c.Salt) != crypto.SaltBytes {
		return nil, fault.New(fault.Protocol, fault.CodeLayout, changeStep, "the challenge has a wrong nonce or salt")
	}
	if err := c.KDF.Check(); err != nil {
		return nil, err
	}
	salt := [crypto.SaltBytes]byte(c.Salt)
	old, err := crypto.DeriveKeys(ctx, p.old, salt, c.KDF)
	if err != nil {
		return nil, err
	}
	defer old.Wipe()

	proof := old.Proof(p.message(salt, c))
	verify := frame.PasswordVerify{OldProof: crypto.NewSecret(proof[:]), RevokeKeys: p.revoke}
	defer verify.OldProof.Wipe()
	if err := crypto.Random(p.random, verify.NewSalt[:]); err != nil {
		return nil, err
	}
	// The server keeps the account's parameters with the new keys.
	fresh, err := crypto.DeriveKeys(ctx, p.new, verify.NewSalt, c.KDF)
	if err != nil {
		return nil, err
	}
	defer fresh.Wipe()
	if err := ctx.Err(); err != nil {
		return nil, fault.Wrap(fault.Local, fault.CodeCanceled, changeStep, "nobody waits for the answer", err)
	}
	verify.NewStored, verify.NewServer = fresh.Stored, fresh.Server
	return verify.Encode()
}

// message is what the proof of the old password covers.
func (p *PasswordChange) message(salt [crypto.SaltBytes]byte, c PasswordChallenge) []byte {
	out := []byte("SHAMIR-CHGPW-v1")
	out = append(out, byte(len(p.account)>>8), byte(len(p.account)))
	out = append(out, p.account...)
	out = append(out, p.session.Bytes()...)
	out = append(out, p.nonce[:]...)
	out = append(out, c.ServerNonce...)
	out = append(out, salt[:]...)
	out = c.KDF.Append(out)
	out = append(out, byte(p.binding.Transport), byte(p.binding.Mode))
	return append(out, p.binding.Exporter.Bytes()...)
}

// Wipe clears the passwords and ends the change.
func (p *PasswordChange) Wipe() {
	p.ended = true
	p.old.Wipe()
	p.new.Wipe()
	p.session.Wipe()
}

func (p *PasswordChange) wrongState() error {
	return fault.New(fault.Local, fault.CodeWrongState, changeStep, "a password change is one Begin and one Answer")
}
