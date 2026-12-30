package login

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// ResumeState is what continues a session on a new connection without the
// password: the handle of its generation and the key of the session. There are
// no tickets: the server knows the session, and only in its memory.
//
// It works once. The server makes a new generation at every reconnect and
// refuses the old handle, so the state is forgotten when the proof is sent,
// when the server refuses it and when the session has expired; then only a
// login helps. A failure before the proof leaves it usable. Keep it in memory
// only. It is safe for several goroutines.
type ResumeState struct {
	facts       sessionFacts
	life        *life
	digest      [32]byte
	generation  uint64
	expiresAtNS uint64

	mu      sync.Mutex
	secrets resumeSecrets
}

type resumeSecrets struct {
	handle   crypto.Secret
	nonce    crypto.Secret
	identity crypto.Secret
	holder   credential.Holder
}

func (s resumeSecrets) clone() resumeSecrets {
	return resumeSecrets{handle: s.handle.Clone(), nonce: s.nonce.Clone(), identity: s.identity.Clone(), holder: s.holder.Clone()}
}

func (s resumeSecrets) wipe() {
	s.handle.Wipe()
	s.nonce.Wipe()
	s.identity.Wipe()
	s.holder.Wipe()
}

// ResumeState returns what a reconnect of this session needs.
func (s *Session) ResumeState() (*ResumeState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.over.Load() || s.grant.Handle.Len() == 0 {
		return nil, sessionOver("reconnect")
	}
	own := resumeSecrets{handle: s.grant.Handle, nonce: s.grant.GenerationNonce, identity: s.grant.Identity, holder: s.holder}
	return &ResumeState{
		facts: s.facts, life: s.life, digest: s.digest, generation: s.grant.Generation,
		expiresAtNS: s.grant.ExpiresAtNS, secrets: own.clone(),
	}, nil
}

// String names the state by its account only.
func (s *ResumeState) String() string { return "resume state of " + s.facts.account }

// Pin is the pin of the session's server.
func (s *ResumeState) Pin() identity.Pin { return s.facts.pin }

// ExpiresAtNS is when the session ends at the latest.
func (s *ResumeState) ExpiresAtNS() uint64 { return s.expiresAtNS }

// Forget wipes the state.
func (s *ResumeState) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets.wipe()
}

// copySecrets returns the secrets of a state that is still usable.
func (s *ResumeState) copySecrets(nowNS uint64) (resumeSecrets, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.over.Load() || nowNS >= s.expiresAtNS {
		s.secrets.wipe()
	}
	if s.secrets.handle.Len() == 0 {
		return resumeSecrets{}, sessionOver("reconnect request")
	}
	return s.secrets.clone(), nil
}

// spend forgets the state for the one exchange that may send a proof.
func (s *ResumeState) spend() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.over.Load() || s.secrets.handle.Len() == 0 {
		return sessionOver("reconnect challenge")
	}
	s.secrets.wipe()
	return nil
}

// ResumeConfig is a reconnect.
type ResumeConfig struct {
	State *ResumeState
	// Binding is the new channel. It may be another transport, but with TLS
	// exactly if the session began with TLS.
	Binding identity.Binding
	Now     func() time.Time
	// Random is crypto/rand when nil.
	Random io.Reader
}

type resume struct {
	*Handshake
	state   *ResumeState
	binding identity.Binding
	now     clock
	random  io.Reader

	nonce         [32]byte
	secrets       resumeSecrets
	connection    crypto.Secret
	serverVersion uint64
}

// NewResume prepares a reconnect. The new session keeps the end of the old one.
func NewResume(c ResumeConfig) (*Handshake, error) {
	r := &resume{state: c.State, binding: c.Binding, now: c.Now, random: c.Random}
	if c.State == nil {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "a reconnect needs the state of a session")
	}
	if err := c.Binding.Check(); err != nil {
		return nil, err
	}
	// The server would refuse; the handle must not cross a weaker channel first.
	if c.Binding.Mode != c.State.facts.binding.Mode {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "a session with TLS continues only with TLS, one without only without")
	}
	if err := r.now.check(); err != nil {
		return nil, err
	}
	r.Handshake = &Handshake{begin: r.start, wipe: r.forget, refused: c.State.Forget}
	return r.Handshake, nil
}

func (r *resume) forget() {
	r.secrets.wipe()
	r.connection.Wipe()
}

// reconnectRefused is what a server that closes means. It closes also when it
// throttles; the two can not be told apart.
func reconnectRefused(step string) *fault.Error {
	return fault.New(fault.Refused, fault.CodePrimaryLogin, step, "the server does not continue the session: log in again")
}

func (r *resume) start() ([]byte, error) {
	const step = "reconnect request"
	now, err := r.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	if r.secrets, err = r.state.copySecrets(now); err != nil {
		return nil, err
	}
	if err := crypto.Random(r.random, r.nonce[:]); err != nil {
		return nil, at(step, err)
	}
	r.await(r.onChallenge, frame.MaxBeforeLogin, reconnectRefused("reconnect challenge"))
	return frame.ReconnectRequest{
		Handle: r.secrets.handle, ClientNonce: r.nonce, Audience: Audience, Listener: r.binding.Listener,
		Transport: uint8(r.binding.Transport), Mode: uint8(r.binding.Mode), Exporter: r.binding.Exporter,
		ServerVersion: r.state.facts.serverVersion,
	}.Encode()
}

// onChallenge proves the session only to the server that knows it.
func (r *resume) onChallenge(_ context.Context, in []byte) ([]byte, error) {
	const step = "reconnect challenge"
	c, err := frame.ReadReconnectChallenge(in)
	if err != nil {
		return nil, err
	}
	now, err := r.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	facts := r.state.facts
	transcript := ReconnectTranscript(c)
	if !crypto.VerifyStrict(c.ServerKey, transcript, c.Signature) {
		return nil, identity.Refuse(fault.CodeSignature, step, "the server did not prove the key it shows", c.ServerKey)
	}
	if !facts.pin.Equal(identity.PinOf(c.ServerKey)) ||
		facts.serverVersion != 0 && facts.serverVersion != c.ServerVersion {
		return nil, identity.Refuse(fault.CodePinMismatch, step, "the server's key is not the one that opened the session", c.ServerKey)
	}
	if now > c.ExpiresAtNS || c.ClientNonce != r.nonce ||
		c.HandleDigest != r.state.digest || c.Generation != r.state.generation ||
		!crypto.Equal(c.GenerationNonce.Bytes(), r.secrets.nonce.Bytes()) || crypto.Zero(c.NewConnectionNonce.Bytes()) {
		r.state.Forget()
		return nil, reconnectRefused(step)
	}
	offered := identity.Binding{
		Listener: c.Listener, Transport: identity.Transport(c.Transport), Mode: identity.Mode(c.Mode), Exporter: c.Exporter,
	}
	if c.Audience != Audience || c.Origin.Set || !offered.Equal(r.binding) {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the challenge is for another channel")
	}
	proof, err := r.secrets.holder.Prove(ReconnectProofTranscript(transcript))
	if err != nil {
		return nil, at(step, err)
	}
	if err := r.state.spend(); err != nil {
		return nil, err
	}
	r.connection, r.serverVersion = c.NewConnectionNonce, c.ServerVersion
	r.await(r.onGrant, frame.MaxAfterLogin, reconnectRefused("reconnect grant"))
	return frame.ReconnectProof(proof)
}

func (r *resume) onGrant(_ context.Context, in []byte) ([]byte, error) {
	const step = "reconnect grant"
	g, err := frame.ReadReconnectGrant(in)
	if err != nil {
		return nil, err
	}
	if !crypto.Equal(g.Identity.Bytes(), r.secrets.identity.Bytes()) ||
		r.state.generation+1 == 0 || g.Generation != r.state.generation+1 {
		return nil, reconnectRefused(step)
	}
	if !crypto.Equal(g.ConnectionNonce.Bytes(), r.connection.Bytes()) ||
		crypto.Equal(g.Handle.Bytes(), r.secrets.handle.Bytes()) {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the grant is not of this reconnect")
	}
	facts := r.state.facts
	facts.binding, facts.serverVersion = r.binding, r.serverVersion
	if facts.queryVersion, err = agreeOnVersion(step, g.QueryVersions); err != nil {
		return nil, err
	}
	r.open(newSession(facts, g, r.secrets.holder.Clone(), r.state.life))
	return nil, nil
}
