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

// generation is what a reconnect needs of the newest grant.
type generation struct {
	facts       sessionFacts
	number      uint64
	digest      [32]byte
	expiresAtNS uint64
	handle      crypto.Secret
	nonce       crypto.Secret
	identity    crypto.Secret
	holder      credential.Holder
}

func newGeneration(facts sessionFacts, g frame.Grant, holder credential.Holder) *generation {
	return &generation{
		facts: facts, number: g.Generation, digest: HandleDigest(g.Handle), expiresAtNS: g.ExpiresAtNS,
		handle: g.Handle.Clone(), nonce: g.GenerationNonce.Clone(), identity: g.Identity.Clone(), holder: holder.Clone(),
	}
}

func (g *generation) clone() *generation {
	c := *g
	c.handle, c.nonce, c.identity, c.holder = g.handle.Clone(), g.nonce.Clone(), g.identity.Clone(), g.holder.Clone()
	return &c
}

func (g *generation) wipe() {
	g.handle.Wipe()
	g.nonce.Wipe()
	g.identity.Wipe()
	g.holder.Wipe()
}

// life is what the connections and resume states of one session share. The
// server makes a new generation at every reconnect and refuses the old
// handle, so only the newest generation is kept, and it is given up at the
// moment its proof is sent.
type life struct {
	mu   sync.Mutex
	over bool
	// held is set once somebody asked for a resume state.
	held bool
	// newest is nil after its proof was sent, and once it is forgotten.
	newest *generation
	// sent is set from that proof until its grant came or did not come.
	sent bool
	// forgotten is final: no generation is kept any more.
	forgotten bool
}

// advance keeps the generation of a new grant.
func (l *life) advance(g *generation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drop()
	l.sent = false
	if l.over || l.forgotten {
		g.wipe()
		return
	}
	l.newest = g
}

// drop needs the mutex.
func (l *life) drop() {
	if l.newest != nil {
		l.newest.wipe()
		l.newest = nil
	}
}

// current returns a copy of the newest generation while a reconnect with it
// can work.
func (l *life) current(nowNS uint64) (*generation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.newest != nil && nowNS >= l.newest.expiresAtNS {
		l.drop()
	}
	if err := l.missing("reconnect request"); err != nil {
		return nil, err
	}
	return l.newest.clone(), nil
}

// missing needs the mutex and says why there is no generation to use.
func (l *life) missing(step string) error {
	switch {
	case l.newest != nil:
		return nil
	case l.sent:
		return reconnectBusy(step)
	}
	return sessionOver(step)
}

// spend gives generation number up for the one proof that may be sent for it.
func (l *life) spend(number uint64) error {
	const step = "reconnect challenge"
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.missing(step); err != nil {
		return err
	}
	if l.newest.number != number {
		return reconnectBusy(step)
	}
	l.drop()
	l.sent = true
	return nil
}

// settle ends the wait for a grant that did not come.
func (l *life) settle() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = false
}

// forget gives generation number up without a proof.
func (l *life) forget(number uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.newest != nil && l.newest.number == number {
		l.drop()
	}
}

// release wipes the generation unless a resume state may still want it.
func (l *life) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held {
		l.drop()
	}
}

func (l *life) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.over = true
	l.drop()
}

// endOf ends the session if number is its newest generation. While a proof is
// out nobody knows: the answer may be about the generation before.
func (l *life) endOf(number uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.newest != nil && l.newest.number == number {
		l.over = true
		l.drop()
	}
}

func (l *life) ended() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.over
}

// ResumeState continues a session on a new connection without the password.
// There are no tickets: it is the handle of the session's newest generation
// and the key of the session, and the server knows the session only in its
// memory.
//
// All states of a session are one: a reconnect with any of them moves all of
// them to the new generation. For every generation at most one proof is sent.
// The state is forgotten when that proof stays without a grant, when the
// server proves that it has another generation, and when the session has
// expired; then fault.ErrPrimaryLoginRequired says that only a login helps.
// Any other failure keeps it: call Forget when you give up. It is for memory
// only and for several goroutines.
type ResumeState struct {
	life        *life
	account     string
	pin         identity.Pin
	mode        identity.Mode
	expiresAtNS uint64
}

// ResumeState returns what continues this session later. After Forget, of this
// state or another one of the session, there is none: the answer is
// fault.ErrPrimaryLoginRequired although the connection goes on.
func (s *Session) ResumeState() (*ResumeState, error) {
	l := s.life
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over || l.forgotten || l.newest == nil && !l.sent {
		return nil, sessionOver("reconnect")
	}
	l.held = true
	return &ResumeState{
		life: l, account: s.facts.account, pin: s.facts.pin, mode: s.facts.binding.Mode, expiresAtNS: s.grant.ExpiresAtNS,
	}, nil
}

// String names the state by its account only.
func (s *ResumeState) String() string { return "resume state of " + s.account }

// Pin is the pin of the session's server.
func (s *ResumeState) Pin() identity.Pin { return s.pin }

// ExpiresAtNS is when the session ends at the latest.
func (s *ResumeState) ExpiresAtNS() uint64 { return s.expiresAtNS }

// Forget gives every state of the session up for good. A live connection goes
// on, and so does a reconnect whose proof was sent, but nothing continues the
// session after them.
func (s *ResumeState) Forget() {
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	s.life.held, s.life.forgotten = false, true
	s.life.drop()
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
	life    *life
	pin     identity.Pin
	binding identity.Binding
	now     clock
	random  io.Reader

	nonce [32]byte
	// from is the generation this exchange continues.
	from          *generation
	connection    crypto.Secret
	serverVersion uint64
	waiting       bool
}

// NewResume prepares a reconnect. The new session keeps the end of the old one.
func NewResume(c ResumeConfig) (*Handshake, error) {
	if c.State == nil {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "a reconnect needs the state of a session")
	}
	r := &resume{life: c.State.life, pin: c.State.pin, binding: c.Binding, now: c.Now, random: c.Random}
	if err := c.Binding.Check(); err != nil {
		return nil, err
	}
	// The server would refuse; the handle must not cross a weaker channel first.
	if c.Binding.Mode != c.State.mode {
		return nil, fault.New(fault.Local, fault.CodeInput, "", "a session with TLS continues only with TLS, one without only without")
	}
	if err := r.now.check(); err != nil {
		return nil, err
	}
	r.Handshake = &Handshake{begin: r.start, wipe: r.forget}
	return r.Handshake, nil
}

func (r *resume) forget() {
	if r.from != nil {
		r.from.wipe()
	}
	r.connection.Wipe()
	if r.waiting {
		r.waiting = false
		r.life.settle()
	}
}

func reconnectBusy(step string) error {
	return fault.New(fault.Local, fault.CodeReconnectBusy, step, "another reconnect of the session is under way or was faster")
}

func (r *resume) start() ([]byte, error) {
	const step = "reconnect request"
	now, err := r.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	if r.from, err = r.life.current(now); err != nil {
		return nil, err
	}
	if err := crypto.Random(r.random, r.nonce[:]); err != nil {
		return nil, at(step, err)
	}
	r.await(r.onChallenge, frame.MaxBeforeLogin, fault.New(fault.Refused, fault.CodeReconnect, "reconnect challenge",
		"the server closed before the challenge: it throttles connections, or no longer knows the session"))
	return frame.ReconnectRequest{
		Handle: r.from.handle, ClientNonce: r.nonce, Audience: Audience, Listener: r.binding.Listener,
		Transport: uint8(r.binding.Transport), Mode: uint8(r.binding.Mode), Exporter: r.binding.Exporter,
		ServerVersion: r.from.facts.serverVersion,
	}.Encode()
}

// onChallenge proves the session only to the server that knows it.
func (r *resume) onChallenge(ctx context.Context, in []byte) ([]byte, error) {
	const step = "reconnect challenge"
	c, err := frame.ReadReconnectChallenge(in)
	if err != nil {
		return nil, err
	}
	now, err := r.now.nowNS()
	if err != nil {
		return nil, at(step, err)
	}
	transcript := ReconnectTranscript(c)
	if !crypto.VerifyStrict(c.ServerKey, transcript, c.Signature) {
		return nil, identity.Refuse(fault.CodeSignature, step, "the server did not prove the key it shows", c.ServerKey)
	}
	version := r.from.facts.serverVersion
	if !r.pin.Equal(identity.PinOf(c.ServerKey)) || version != 0 && version != c.ServerVersion {
		return nil, identity.Refuse(fault.CodePinMismatch, step, "the server's key is not the one that opened the session", c.ServerKey)
	}
	// Up to here anyone can replay an old challenge of the server.
	if c.ClientNonce != r.nonce {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the challenge answers another request")
	}
	if now > c.ExpiresAtNS {
		return nil, fault.New(fault.Protocol, fault.CodeExpired, step, "the challenge has expired")
	}
	offered := identity.Binding{
		Listener: c.Listener, Transport: identity.Transport(c.Transport), Mode: identity.Mode(c.Mode), Exporter: c.Exporter,
	}
	if c.Audience != Audience || c.Origin.Set || !offered.Equal(r.binding) || crypto.Zero(c.NewConnectionNonce.Bytes()) {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the challenge is for another channel")
	}
	if c.HandleDigest != r.from.digest || c.Generation != r.from.number ||
		!crypto.Equal(c.GenerationNonce.Bytes(), r.from.nonce.Bytes()) {
		r.life.forget(r.from.number)
		return nil, sessionOver(step)
	}
	proof, err := r.from.holder.Prove(ReconnectProofTranscript(transcript))
	if err != nil {
		return nil, at(step, err)
	}
	// From here on the generation is lost if the proof does not arrive.
	if err := r.stopped(ctx); err != nil {
		return nil, at(step, err)
	}
	if err := r.life.spend(r.from.number); err != nil {
		return nil, err
	}
	r.waiting = true
	r.connection, r.serverVersion = c.NewConnectionNonce, c.ServerVersion
	r.await(r.onGrant, frame.MaxAfterLogin, fault.New(fault.Refused, fault.CodePrimaryLogin, "reconnect grant",
		"the server closed after the proof: log in again"))
	return frame.ReconnectProof(proof)
}

func (r *resume) onGrant(_ context.Context, in []byte) ([]byte, error) {
	const step = "reconnect grant"
	g, err := frame.ReadReconnectGrant(in)
	if err != nil {
		return nil, err
	}
	if !crypto.Equal(g.Identity.Bytes(), r.from.identity.Bytes()) ||
		r.from.number+1 == 0 || g.Generation != r.from.number+1 {
		return nil, sessionOver(step)
	}
	if !crypto.Equal(g.ConnectionNonce.Bytes(), r.connection.Bytes()) ||
		crypto.Equal(g.Handle.Bytes(), r.from.handle.Bytes()) {
		return nil, fault.New(fault.Protocol, fault.CodeMismatch, step, "the grant is not of this reconnect")
	}
	facts := r.from.facts
	facts.binding, facts.serverVersion = r.binding, r.serverVersion
	if facts.queryVersion, err = agreeOnVersion(step, g.QueryVersions); err != nil {
		return nil, err
	}
	r.waiting = false
	r.open(newSession(facts, g, r.from.holder.Clone(), r.life))
	return nil, nil
}
