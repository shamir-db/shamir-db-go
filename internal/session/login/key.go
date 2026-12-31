package login

import (
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// KeyConfig is a login with a key.
type KeyConfig struct {
	Account string
	// KeyID is the name the server gave the key at its enrollment.
	KeyID  string
	Signer credential.Signer
	// Authority is what the client dialled: Authority(host, port), or the
	// endpoint of a local connection. The server must answer to it.
	Authority string
	Binding   identity.Binding
	// Trust needs a pin: a login with a key never trusts a new server.
	Trust identity.Trust
	Now   func() time.Time
	// Random is crypto/rand when nil.
	Random io.Reader
}

type keyLogin struct {
	*Handshake
	hello   frame.KeyHello
	signer  credential.Signer
	binding identity.Binding
	trust   identity.Trust
	now     clock
	since   stopwatch
	random  io.Reader

	holder    credential.Holder
	challenge frame.KeyChallenge
	hash      [32]byte
	// change is a change of the server's key that is under way.
	change *fault.Rotation
}

// Authority returns host:port as both sides sign it: lower case, an IPv6
// address in brackets.
func Authority(host string, port uint16) string {
	host = strings.ToLower(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

// NewKey prepares a login with an Ed25519 key. The key of the session is made
// for it alone and is never the login key.
func NewKey(c KeyConfig) (*Handshake, error) {
	name, err := account.Normalize(c.Account)
	if err != nil {
		return nil, err
	}
	if err := credential.CheckKeyID(c.KeyID); err != nil {
		return nil, err
	}
	if err := c.Binding.Check(); err != nil {
		return nil, err
	}
	k := &keyLogin{signer: c.Signer, binding: c.Binding, trust: ownTrust(c.Trust), now: c.Now, random: c.Random}
	if err := k.now.check(); err != nil {
		return nil, err
	}
	if c.Signer == nil || c.Authority == "" {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "a login with a key needs a signer and an authority")
	}
	if c.Trust.Pin == nil {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "a login with a key needs the pin of the server")
	}
	k.hello = frame.KeyHello{Account: name, KeyID: c.KeyID, Audience: Audience, Authority: c.Authority}
	k.Handshake = &Handshake{begin: k.start, wipe: k.forget}
	return k.Handshake, nil
}

func (k *keyLogin) forget() { k.holder.Wipe() }

func (k *keyLogin) start() ([]byte, error) {
	const step = "key login hello"
	if err := crypto.Random(k.random, k.hello.ClientNonce[:]); err != nil {
		return nil, at(step, err)
	}
	var err error
	if k.holder, k.hello.SessionKey, err = credential.NewSessionKey(k.random); err != nil {
		return nil, at(step, err)
	}
	k.await(k.onChallenge, frame.MaxBeforeLogin, loginRefused("key login challenge",
		"the server closed before the challenge: it throttles logins, or does not answer to this authority"))
	return k.hello.Encode()
}

// onChallenge signs nothing before the server has passed every check.
func (k *keyLogin) onChallenge(ctx context.Context, in []byte) ([]byte, error) {
	const step = "key login challenge"
	began := time.Now()
	c, err := frame.ReadKeyChallenge(in)
	if err != nil {
		return nil, err
	}
	now, err := k.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	transcript := KeyChallengeTranscript(KeyHelloTranscript(k.hello, c, frame.Origin{}, k.binding), c)
	if !crypto.VerifyStrict(c.ServerKey, transcript, c.Signature) {
		return nil, identity.Refuse(fault.CodeSignature, step, "the server did not prove the key it shows", c.ServerKey)
	}
	if now > c.ExpiresAtNS {
		return nil, ahead(step)
	}
	rotation, err := identity.CheckPin(step, c.ServerKey, c.Rotation, k.trust, now)
	if err != nil {
		return nil, err
	}
	if rotation != nil && !k.trust.AcceptRotation {
		return nil, identity.Pending(step, c.ServerKey, rotation)
	}
	k.challenge, k.hash = c, crypto.SHA256(transcript)
	k.change = identity.UnderWay(c.ServerKey, c.Rotation, now)

	proofs := frame.KeyProofs{ChallengeID: c.ChallengeID, ServerKey: c.ServerKey, TranscriptHash: k.hash}
	if err := k.stopped(ctx); err != nil {
		return nil, at(step, err)
	}
	if proofs.Credential, err = credential.Sign(ctx, k.signer, CredentialTranscript(k.hash)); err != nil {
		return nil, at(step, err)
	}
	inTime := func() error {
		now, err := k.now.nowNS()
		if err != nil {
			return at(step, err)
		}
		if k.since.of(began) >= keyWindow {
			return expired(step)
		}
		if now > c.ExpiresAtNS {
			return ahead(step)
		}
		return nil
	}
	if err := inTime(); err != nil {
		return nil, err
	}
	k.Handshake.setProofCheck(inTime)
	if proofs.Holder, err = k.holder.Prove(SessionKeyTranscript(k.hash)); err != nil {
		return nil, at(step, err)
	}
	k.await(k.onGrant, frame.MaxAfterLogin, loginRefused("key login grant",
		"unknown account or key, a revoked key, or too many sessions"))
	return proofs.Encode()
}

func (k *keyLogin) onGrant(_ context.Context, in []byte) ([]byte, error) {
	const step = "key login grant"
	g, err := frame.ReadKeyGrant(in)
	if err != nil {
		return nil, err
	}
	if g.Account != k.hello.Account || g.KeyID != k.hello.KeyID || g.Audience != k.hello.Audience ||
		g.SessionKey != k.hello.SessionKey || g.ServerKey != k.challenge.ServerKey ||
		g.ServerVersion != k.challenge.ServerVersion || g.TranscriptHash != k.hash {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the grant is not of this login")
	}
	if !crypto.VerifyStrict(g.ServerKey, ReceiptTranscript(k.hash, g.Session), g.Receipt) {
		return nil, identity.Proved(fault.CodeSignature, step, "the server did not sign the session", g.ServerKey)
	}
	k.accept()
	version, err := agreeOnVersion(step, g.Session.QueryVersions)
	if err != nil {
		return nil, err
	}
	k.open(newSession(sessionFacts{
		account: k.hello.Account, pin: identity.PinOf(g.ServerKey), change: k.change, serverVersion: g.ServerVersion,
		binding: k.binding, queryVersion: version,
	}, g.Session, k.holder.Clone(), &life{}))
	return nil, nil
}
