package login

import (
	"context"
	"io"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// PasswordConfig is a login with a password.
type PasswordConfig struct {
	Account string
	// Password is copied; the caller wipes its own.
	Password crypto.Secret
	Binding  identity.Binding
	Trust    identity.Trust
	Now      func() time.Time
	// Random is crypto/rand when nil.
	Random io.Reader
}

const passwordChallengeWindowNS uint64 = 15 * 1_000_000_000

type passwordLogin struct {
	*Handshake
	account  string
	password crypto.Secret
	binding  identity.Binding
	trust    identity.Trust
	now      clock
	random   io.Reader

	nonce     [32]byte
	keys      *crypto.PasswordKeys
	message   []byte
	serverKey [32]byte
	// rotation leads from the pin to the key of the server, change says that one is under way.
	rotation, change *fault.Rotation

	sessionID     [32]byte
	upgrade       bool
	holder        credential.Holder
	challengeAtNS uint64
}

// NewPassword prepares a login with a password: SCRAM version 2 over the
// signed challenge of the server, then the activation of the session.
func NewPassword(c PasswordConfig) (*Handshake, error) {
	name, err := account.Normalize(c.Account)
	if err != nil {
		return nil, err
	}
	if err := c.Binding.Check(); err != nil {
		return nil, err
	}
	p := &passwordLogin{account: name, binding: c.Binding, trust: ownTrust(c.Trust), now: c.Now, random: c.Random}
	if err := p.now.check(); err != nil {
		return nil, err
	}
	if c.Password.Len() == 0 {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "the password is empty")
	}
	p.password = c.Password.Clone()
	p.Handshake = &Handshake{begin: p.start, wipe: p.forget}
	return p.Handshake, nil
}

func (p *passwordLogin) forget() {
	p.password.Wipe()
	p.holder.Wipe()
	if p.keys != nil {
		p.keys.Wipe()
	}
}

func (p *passwordLogin) start() ([]byte, error) {
	if err := crypto.Random(p.random, p.nonce[:]); err != nil {
		return nil, at("auth_init", err)
	}
	p.await(p.onChallenge, frame.MaxBeforeLogin, loginRefused("challenge",
		"the server closed before the challenge: it throttles logins or has locked the account"))
	return frame.AuthInit(p.account, p.nonce, uint8(p.binding.Mode))
}

// onChallenge proves the password only to a server that has passed the check.
func (p *passwordLogin) onChallenge(ctx context.Context, in []byte) ([]byte, error) {
	const step = "challenge"
	c, err := frame.ReadChallenge(in)
	if err != nil {
		return nil, err
	}
	now, err := p.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	p.challengeAtNS = now
	if p.rotation, err = identity.CheckChallenge(c, p.nonce, p.binding, p.trust, now); err != nil {
		return nil, err
	}
	p.change = identity.UnderWay(c.ServerKey, c.Rotation, now)
	if crypto.Zero(c.ServerNonce[:]) {
		return nil, fault.New(fault.Protocol, fault.CodeLayout, step, "the nonce of the server is zero")
	}
	p.keys, err = crypto.DeriveKeys(ctx, p.password, c.Salt, c.KDF)
	if err != nil {
		return nil, at(step, err)
	}
	p.password.Wipe()
	// Argon2id does not look at ctx: no proof leaves after the deadline.
	now, err = p.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	if now >= p.challengeAtNS && now-p.challengeAtNS >= passwordChallengeWindowNS {
		return nil, expired(step)
	}
	if err := p.stopped(ctx); err != nil {
		return nil, at(step, err)
	}
	p.Handshake.setProofCheck(func() error {
		proofNow, err := p.now.nowNS()
		if err != nil {
			return at(step, err)
		}
		if proofNow >= p.challengeAtNS && proofNow-p.challengeAtNS >= passwordChallengeWindowNS {
			return expired(step)
		}
		return nil
	})
	p.serverKey = c.ServerKey
	p.message = identity.AuthMessage(p.account, c, p.nonce, p.binding, frame.LoginVersion)
	p.await(p.onAuthOK, frame.MaxBeforeLogin, loginRefused("auth_ok",
		"wrong account or password"))
	return frame.ClientProof(p.keys.Proof(p.message))
}

func (p *passwordLogin) onAuthOK(_ context.Context, in []byte) ([]byte, error) {
	const step = "auth_ok"
	ok, err := frame.ReadAuthOK(in)
	if err != nil {
		return nil, err
	}
	transcript := identity.FinalTranscript(ok, p.message, p.binding)
	if err := identity.CheckFinal(ok, transcript, p.serverKey); err != nil {
		return nil, err
	}
	if !p.keys.VerifyServer(p.message, ok.ServerProof) {
		return nil, identity.Proved(fault.CodeServerProof, step, "the server does not know the account's keys", ok.ServerKey)
	}
	p.accept()
	if p.rotation != nil {
		now, err := p.now.nowNS()
		if err != nil {
			return nil, at(step, err)
		}
		if err := identity.CheckRecovery(ok, transcript, p.trust, now); err != nil {
			return nil, err
		}
		if !p.trust.AcceptRotation {
			return nil, identity.Pending(step, ok.ServerKey, p.rotation)
		}
	}
	p.sessionID, p.upgrade = ok.SessionID, ok.KDFUpgrade
	p.await(p.onActivation, frame.MaxBeforeLogin, loginRefused("activation challenge",
		"the server closed after it accepted the password"))
	return nil, nil
}

func (p *passwordLogin) onActivation(_ context.Context, in []byte) ([]byte, error) {
	const step = "activation challenge"
	c, err := frame.ReadActivationChallenge(in)
	if err != nil {
		return nil, err
	}
	if !crypto.Equal(c.SessionID[:], p.sessionID[:]) {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the activation is of another session than auth_ok")
	}
	now, err := p.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	if now > c.ExpiresAtNS {
		return nil, expired(step)
	}
	key, err := ActivationKey(p.keys.Client, p.message)
	if err != nil {
		return nil, at(step, err)
	}
	defer key.Wipe()
	mac := crypto.HMAC(key.Bytes(), ActivationTranscript(c, frame.Origin{}, p.binding))
	p.holder = credential.NewMACHolder(key)
	p.await(p.onGrant, frame.MaxAfterLogin, loginRefused("activation grant",
		"the server closed instead of a session: an account has at most 16"))
	return frame.ActivationConfirm(c.Challenge, mac)
}

func (p *passwordLogin) onGrant(_ context.Context, in []byte) ([]byte, error) {
	grant, err := frame.ReadActivationGrant(in)
	if err != nil {
		return nil, err
	}
	version, err := agreeOnVersion("activation grant", grant.QueryVersions)
	if err != nil {
		return nil, err
	}
	p.open(newSession(sessionFacts{
		account: p.account, pin: identity.PinOf(p.serverKey), change: p.change, binding: p.binding, queryVersion: version, upgrade: p.upgrade,
	}, grant, p.holder.Clone(), &life{}))
	return nil, nil
}
