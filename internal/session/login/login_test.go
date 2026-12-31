package login

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

func TestExpiredChallenge(t *testing.T) {
	p := fuzzPassword()
	p.await(p.onActivation, frame.MaxBeforeLogin, nil)
	challenge := frame.ActivationChallenge{
		Challenge: [32]byte{1}, ExpiresAtNS: uint64(testClock().UnixNano() - 1), SessionID: p.sessionID,
	}
	in, err := msgpack.Encode([]any{uint64(0x20), challenge.Challenge[:], challenge.ExpiresAtNS, challenge.SessionID[:]})
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Next(context.Background(), in)
	var got *fault.Error
	if out != nil || !errors.As(err, &got) || got.Code != fault.CodeExpired || got.Kind != fault.Protocol {
		t.Fatalf("an expired challenge: %x, %v", out, err)
	}
}

func testClock() time.Time { return time.Unix(1_700_000_000, 0) }

func testSecret(b byte) crypto.Secret { return crypto.NewSecret(bytes.Repeat([]byte{b}, 32)) }

func testSession() *Session {
	return newSession(sessionFacts{account: "alice", binding: identity.LocalSocket()}, frame.Grant{
		Identity: testSecret(1), Handle: testSecret(2), Generation: 1, GenerationNonce: testSecret(3), ConnectionNonce: testSecret(4),
		ExpiresAtNS: math.MaxInt64,
	}, credential.NewMACHolder(testSecret(5)), &life{})
}

func sequenceOf(t testing.TB, request []byte) uint64 {
	t.Helper()
	outer, err := msgpack.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := msgpack.Decode(outer.([]any)[1].([]byte))
	if err != nil {
		t.Fatal(err)
	}
	return envelope.([]any)[4].(uint64)
}

// sent signs a request and returns a copy of its payload.
func sent(s *Session, id uint32, body []byte) ([]byte, error) {
	var payload []byte
	err := s.Send(id, body, func(p []byte) error {
		payload = bytes.Clone(p)
		return nil
	})
	return payload, err
}

func TestRequestNumbers(t *testing.T) {
	s := testSession()
	// A request that could not be made takes no number.
	if _, err := sent(s, 1, make([]byte, frame.MaxAfterLogin)); !errors.Is(err, fault.ErrTooLarge) {
		t.Errorf("a request larger than a frame: %v", err)
	}
	largest, err := sent(s, 1, make([]byte, frame.MaxAfterLogin-requestOverhead))
	if err != nil || len(largest) > frame.MaxAfterLogin || sequenceOf(t, largest) != 0 {
		t.Fatalf("the largest request: %d bytes, %v", len(largest), err)
	}

	// Requests of many goroutines reach the connection in the order of their numbers.
	const workers, each = 8, 50
	var written []uint64
	var wait sync.WaitGroup
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range each {
				err := s.Send(2, []byte{1}, func(p []byte) error {
					written = append(written, sequenceOf(t, p))
					return nil
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wait.Wait()
	if len(written) != workers*each {
		t.Fatalf("%d requests were written", len(written))
	}
	for i, n := range written {
		if n != uint64(i)+1 {
			t.Fatalf("the request %d has the number %d", i+1, n)
		}
	}

	s.sequence = math.MaxUint64 - 1
	last, err := sent(s, 1, nil)
	if err != nil || sequenceOf(t, last) != math.MaxUint64-1 {
		t.Errorf("the last number: %v", err)
	}
	var f *fault.Error
	if _, err := sent(s, 1, nil); !errors.As(err, &f) || f.Code != fault.CodeSequence {
		t.Errorf("after the last number: %v", err)
	}
}

func TestIdentityDoesNotWaitForWrite(t *testing.T) {
	s := testSession()
	writing, release, sent := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		sent <- s.Send(1, nil, func([]byte) error {
			close(writing)
			<-release
			return nil
		})
	}()
	<-writing
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	identity := make(chan crypto.Secret, 1)
	go func() { identity <- s.Identity() }()
	select {
	case got := <-identity:
		defer got.Wipe()
		if got.Len() != 32 {
			t.Errorf("identity has %d bytes", got.Len())
		}
	case <-time.After(time.Second):
		t.Fatal("identity waited for a write that had not returned")
	}
	close(release)
	released = true
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}

func TestNoRequestAfterAFailedWrite(t *testing.T) {
	s := testSession()
	broken := errors.New("reset")
	var kept []byte
	err := s.Send(1, []byte{1}, func(p []byte) error { kept = p; return broken })
	if !errors.Is(err, broken) || !errors.Is(err, fault.ErrTransport) {
		t.Errorf("a failed write: %v", err)
	}
	if len(kept) == 0 || !crypto.Zero(kept) {
		t.Error("the payload outlives the write")
	}
	if _, err := sent(s, 2, []byte{1}); !errors.Is(err, fault.ErrTransport) {
		t.Errorf("a request after a failed write: %v", err)
	}
	// The session itself is not lost with the connection.
	if _, err := s.ResumeState(); err != nil {
		t.Errorf("the session after a failed write: %v", err)
	}
}

func TestAgreeOnVersion(t *testing.T) {
	for server, want := range map[frame.QueryVersions]bool{
		{Min: 5, Max: 5, Announced: true}: true,
		{Min: 2, Max: 5, Announced: true}: true,
		{Min: 5, Max: 9, Announced: true}: true,
		{Min: 2, Max: 4, Announced: true}: false,
		{Min: 6, Max: 9, Announced: true}: false,
		{Min: 9, Max: 1, Announced: true}: false,
		{Max: 5}:                          false,
		{}:                                false,
	} {
		version, err := agreeOnVersion("test", server)
		if want && (err != nil || version != QueryVersion) || !want && !errors.Is(err, fault.ErrQueryVersion) {
			t.Errorf("%+v: %d, %v", server, version, err)
		}
	}
}

func TestOneProofForEveryGeneration(t *testing.T) {
	session := testSession()
	l := session.life
	var wait sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results[i] = l.spend(1)
		}()
	}
	wait.Wait()
	won := 0
	for _, err := range results {
		if err == nil {
			won++
		} else if !errors.Is(err, fault.ErrReconnectBusy) {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Errorf("%d exchanges may send a proof", won)
	}
	if _, err := l.current(1); !errors.Is(err, fault.ErrReconnectBusy) {
		t.Errorf("a start while a proof is out: %v", err)
	}

	// The grant did not come: the generation is gone, not a second proof away.
	l.settle()
	if err := l.spend(1); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a second proof: %v", err)
	}

	// It came: the exchange that still has the old generation is too late.
	next := session.grant
	next.Generation, next.Handle = 2, testSecret(7)
	l.advance(newGeneration(session.facts, next, session.holder))
	if err := l.spend(1); !errors.Is(err, fault.ErrReconnectBusy) {
		t.Errorf("a proof for an old generation: %v", err)
	}
	l.forget(1)
	if g, err := l.current(1); err != nil || g.number != 2 || !bytes.Equal(g.handle.Bytes(), testSecret(7).Bytes()) {
		t.Errorf("the newest generation: %+v, %v", g, err)
	}
	l.end()
	l.advance(newGeneration(session.facts, next, session.holder))
	if _, err := l.current(1); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a grant after the end: %v", err)
	}
}

func TestWipeKeepsOnlyWhatSomebodyMayWant(t *testing.T) {
	alone := testSession()
	alone.Wipe()
	if alone.life.newest != nil {
		t.Error("the secrets outlive a session nobody will resume")
	}
	if _, err := alone.ResumeState(); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a state of a wiped session: %v", err)
	}
	held := testSession()
	if _, err := held.ResumeState(); err != nil {
		t.Fatal(err)
	}
	held.Wipe()
	if held.life.newest == nil || held.life.newest.handle.Len() == 0 {
		t.Error("Wipe took the secrets of a resume state")
	}
}

// TestAbortDuringAStep aborts while a step is at work, which then leaves keys behind.
func TestAbortDuringAStep(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	p := fuzzPassword()
	keys := p.keys
	p.keys = nil
	p.await(func(context.Context, []byte) ([]byte, error) {
		close(entered)
		<-release
		p.keys = keys
		p.await(p.onAuthOK, frame.MaxBeforeLogin, nil)
		return []byte{1}, nil
	}, frame.MaxBeforeLogin, nil)

	type result struct {
		out []byte
		err error
	}
	done := make(chan result)
	go func() {
		out, err := p.Next(context.Background(), nil)
		done <- result{out, err}
	}()
	<-entered
	p.Abort()
	if _, err := p.Next(context.Background(), nil); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a second step beside the first: %v", err)
	}
	close(release)
	r := <-done
	var f *fault.Error
	if r.out != nil || !errors.As(r.err, &f) || f.Code != fault.CodeCanceled {
		t.Errorf("a step that was aborted: % x, %v", r.out, r.err)
	}
	if keys.Client.Len() != 0 || keys.Server.Len() != 0 || p.password.Len() != 0 {
		t.Error("the keys outlive the abort")
	}
	if _, err := p.Next(context.Background(), nil); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a step after the abort: %v", err)
	}
}

// TestAbortDuringTheLastStep drops the session that opened meanwhile.
func TestAbortDuringTheLastStep(t *testing.T) {
	p := fuzzPassword()
	session := testSession()
	p.await(func(context.Context, []byte) ([]byte, error) {
		p.Abort()
		p.open(session)
		return nil, nil
	}, frame.MaxAfterLogin, nil)
	if _, err := p.Next(context.Background(), nil); err == nil || p.Done() {
		t.Errorf("an aborted exchange is done: %v", err)
	}
	if session.grant.Handle.Len() != 0 {
		t.Error("the session outlives the abort")
	}
}

// lateContext is canceled after its first look.
type lateContext struct {
	context.Context
	looks int
}

func (c *lateContext) Err() error {
	c.looks++
	if c.looks > 1 {
		return context.DeadlineExceeded
	}
	return nil
}

func TestNoProofAfterTheDeadline(t *testing.T) {
	p := fuzzPassword()
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	c := frame.Challenge{
		Salt: [crypto.SaltBytes]byte{1}, ServerNonce: [32]byte{2}, ServerKey: [32]byte(private[32:]),
		KDF: crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version},
	}
	in, err := msgpack.Encode([]any{
		c.Salt[:], uint64(c.KDF.MemoryKB), uint64(c.KDF.Time), uint64(c.KDF.Parallelism), uint64(c.KDF.Version),
		c.ServerNonce[:], c.ServerKey[:], ed25519.Sign(private, identity.ChallengeTranscript(c, p.nonce, p.binding)), []byte{},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.keys = nil
	p.await(p.onChallenge, frame.MaxBeforeLogin, nil)
	ctx := &lateContext{Context: context.Background()}
	out, err := p.Next(ctx, in)
	if out != nil || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a proof after the deadline: %d bytes, %v", len(out), err)
	}
	if ctx.looks != 2 || p.keys == nil || p.keys.Client.Len() != 0 {
		t.Errorf("the deadline did not pass during the derivation, or its keys are left: %d looks", ctx.looks)
	}
}

func TestPasswordProofExpiresDuringDerivation(t *testing.T) {
	p := fuzzPassword()
	base := testClock()
	calls := 0
	p.now = func() time.Time {
		calls++
		if calls == 1 {
			return base
		}
		return base.Add(15 * time.Second)
	}
	p.keys = nil
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	challenge := frame.Challenge{
		Salt: [crypto.SaltBytes]byte{1}, ServerNonce: [32]byte{2}, ServerKey: [32]byte(private[32:]),
		KDF: crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version},
	}
	signature := ed25519.Sign(private, identity.ChallengeTranscript(challenge, p.nonce, p.binding))
	copy(challenge.Signature[:], signature)
	in, err := msgpack.Encode([]any{
		challenge.Salt[:], uint64(challenge.KDF.MemoryKB), uint64(challenge.KDF.Time), uint64(challenge.KDF.Parallelism), uint64(challenge.KDF.Version),
		challenge.ServerNonce[:], challenge.ServerKey[:], challenge.Signature[:], []byte{},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.await(p.onChallenge, frame.MaxBeforeLogin, nil)
	out, err := p.Next(context.Background(), in)
	var got *fault.Error
	if out != nil || !errors.As(err, &got) || got.Code != fault.CodeExpired || calls != 2 {
		t.Fatalf("proof after 15 seconds: %x, %v, clock calls %d", out, err, calls)
	}
}

type advancingSigner struct {
	private ed25519.PrivateKey
	advance func()
}

func (s advancingSigner) PublicKey() (public [32]byte) {
	copy(public[:], s.private[ed25519.SeedSize:])
	return public
}

func (s advancingSigner) Sign(_ context.Context, message []byte) ([]byte, error) {
	s.advance()
	return ed25519.Sign(s.private, message), nil
}

func TestKeyProofExpiresDuringSigner(t *testing.T) {
	serverKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, 32))
	loginKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	base := testClock()
	now := base
	holder, sessionKey, err := credential.NewSessionKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	k := &keyLogin{
		hello:   frame.KeyHello{Account: "alice", KeyID: "kid-1", Audience: Audience, SessionKey: sessionKey, Authority: "db:1"},
		signer:  advancingSigner{private: loginKey, advance: func() { now = base.Add(2 * time.Second) }},
		binding: identity.LocalSocket(), trust: identity.Trust{Pin: ptrPin(identity.PinOf([32]byte(serverKey[32:])))},
		now: func() time.Time { return now }, holder: holder,
	}
	k.Handshake = &Handshake{wipe: k.forget}
	k.await(k.onChallenge, frame.MaxBeforeLogin, nil)
	challenge := frame.KeyChallenge{
		ConnectionNonce: [32]byte{1}, ServerNonce: [32]byte{2}, ChallengeID: [16]byte{3},
		ExpiresAtNS: uint64(base.Add(time.Second).UnixNano()), ServerKey: [32]byte(serverKey[32:]), ServerVersion: 1,
	}
	transcript := KeyChallengeTranscript(KeyHelloTranscript(k.hello, challenge, frame.Origin{}, k.binding), challenge)
	challengeSignature := ed25519.Sign(serverKey, transcript)
	copy(challenge.Signature[:], challengeSignature)
	in, err := msgpack.Encode([]any{
		uint64(0x11), challenge.ConnectionNonce[:], challenge.ServerNonce[:], challenge.ChallengeID[:], challenge.ExpiresAtNS,
		challenge.ServerKey[:], challenge.ServerVersion, nil, challenge.Signature[:],
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := k.Next(context.Background(), in)
	var got *fault.Error
	if out != nil || !errors.As(err, &got) || got.Code != fault.CodeExpired || now != base.Add(2*time.Second) {
		t.Fatalf("proof after signer: %x, %v, clock %v", out, err, now)
	}
}

func ptrPin(pin identity.Pin) *identity.Pin { return &pin }

func TestHandshakeWipesItsSecrets(t *testing.T) {
	password := crypto.NewSecret([]byte("a password"))
	h, err := NewPassword(PasswordConfig{Account: "alice", Password: password, Binding: identity.LocalSocket(), Now: testClock})
	if err != nil {
		t.Fatal(err)
	}
	h.Abort()
	if password.Len() == 0 {
		t.Error("the caller's password was wiped")
	}
	p := fuzzPassword()
	p.await(p.onAuthOK, frame.MaxBeforeLogin, nil)
	if _, err := p.Next(context.Background(), []byte{0x90}); !errors.Is(err, fault.ErrLayout) {
		t.Fatal(err)
	}
	if p.password.Len() != 0 || p.keys.Client.Len() != 0 || p.keys.Server.Len() != 0 || p.keys.Stored.Len() != 0 {
		t.Error("the keys of the password outlive the exchange")
	}
}

// fuzzPassword returns a login in the middle of its exchange, with keys that
// were not derived: Argon2id would eat the time of the fuzzer.
func fuzzPassword() *passwordLogin {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	pin := identity.PinOf([32]byte(private[32:]))
	p := &passwordLogin{
		account: "alice", password: testSecret(1), binding: identity.LocalSocket(), trust: identity.Trust{Pin: &pin}, now: testClock,
		keys:    &crypto.PasswordKeys{Client: testSecret(2), Server: testSecret(3), Stored: testSecret(4)},
		message: []byte("auth message"), serverKey: [32]byte(private[32:]), sessionID: [32]byte{1},
		holder: credential.NewMACHolder(testSecret(5)),
	}
	p.Handshake = &Handshake{wipe: p.forget}
	return p
}

// FuzzHandshake gives any bytes to every state of every exchange: no panic,
// a typed error, and no session from bytes nobody signed.
func FuzzHandshake(f *testing.F) {
	f.Add(uint8(0), []byte{0x99})
	f.Add(uint8(2), append([]byte{0x94, 0x20, 0xc4, 0x20}, make([]byte, 40)...))
	grant, err := msgpack.Encode([]any{
		uint64(0x22), make([]byte, 32), make([]byte, 32), uint64(1), make([]byte, 32), make([]byte, 32), uint64(5), []any{uint64(5), uint64(5)}, []any{},
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(uint8(3), grant)

	f.Fuzz(func(t *testing.T, state uint8, in []byte) {
		h, unsigned := fuzzState(t, state%7)
		out, err := h.Next(context.Background(), in)
		var typed *fault.Error
		if err != nil && (!errors.As(err, &typed) || typed.Kind == 0 || typed.Code == "" || out != nil || h.Done()) {
			t.Fatalf("state %d: %v", state%7, err)
		}
		if h.Done() && !unsigned {
			t.Fatalf("state %d opened a session", state%7)
		}
		if err != nil {
			if _, err := h.Next(context.Background(), in); !errors.Is(err, fault.ErrWrongState) {
				t.Fatalf("state %d goes on after an error: %v", state%7, err)
			}
		}
	})
}

// fuzzState returns an exchange that waits for a frame. unsigned is true for
// the one frame that opens a session without a signature: the grant after the
// activation, which only the channel and the password protect.
func fuzzState(t testing.TB, state uint8) (h *Handshake, unsigned bool) {
	t.Helper()
	if state < 4 {
		p := fuzzPassword()
		p.await([]func(context.Context, []byte) ([]byte, error){
			p.onChallenge, p.onAuthOK, p.onActivation, p.onGrant,
		}[state], frame.MaxAfterLogin, nil)
		return p.Handshake, state == 3
	}
	if state == 6 {
		session := testSession()
		resumeState, err := session.ResumeState()
		if err != nil {
			t.Fatal(err)
		}
		h, err := NewResume(ResumeConfig{State: resumeState, Binding: identity.LocalSocket(), Now: testClock})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Start(); err != nil {
			t.Fatal(err)
		}
		return h, false
	}
	holder, public, err := credential.NewSessionKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	k := &keyLogin{
		hello:  frame.KeyHello{Account: "alice", KeyID: "kid-1", Audience: Audience, SessionKey: public, Authority: "db:1"},
		signer: nil, binding: identity.LocalSocket(), trust: identity.Trust{Pin: &identity.Pin{1}}, now: testClock, holder: holder,
	}
	k.Handshake = &Handshake{wipe: k.forget}
	k.await([]func(context.Context, []byte) ([]byte, error){k.onChallenge, k.onGrant}[state-4], frame.MaxAfterLogin, nil)
	return k.Handshake, false
}

// The window of a password proof is that of the server for the Argon2id time, and the time is
// measured beside the wall clock.
func TestPasswordWindow(t *testing.T) {
	for name, test := range map[string]struct {
		wall, measured time.Duration
		sent, late     bool
	}{
		"inside the window of a slow account": {wall: 17 * time.Second, measured: 17 * time.Second, sent: true},
		"late, and the clock was set back":    {wall: -time.Hour, measured: 19 * time.Second, late: true},
		"the clock has jumped forward":        {wall: time.Hour},
	} {
		p := fuzzPassword()
		base, calls := testClock(), 0
		p.now = func() time.Time {
			if calls++; calls == 1 {
				return base
			}
			return base.Add(test.wall)
		}
		p.since = func(time.Time) time.Duration { return test.measured }
		p.keys = nil
		private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
		c := frame.Challenge{
			Salt: [crypto.SaltBytes]byte{1}, ServerNonce: [32]byte{2}, ServerKey: [32]byte(private[32:]),
			KDF: crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: 4, Parallelism: 1, Version: crypto.Argon2Version},
		}
		in, err := msgpack.Encode([]any{
			c.Salt[:], uint64(c.KDF.MemoryKB), uint64(c.KDF.Time), uint64(c.KDF.Parallelism), uint64(c.KDF.Version),
			c.ServerNonce[:], c.ServerKey[:], ed25519.Sign(private, identity.ChallengeTranscript(c, p.nonce, p.binding)), []byte{},
		})
		if err != nil {
			t.Fatal(err)
		}
		p.await(p.onChallenge, frame.MaxBeforeLogin, nil)
		out, err := p.Next(context.Background(), in)
		var got *fault.Error
		switch {
		case test.sent:
			if err != nil || out == nil {
				t.Errorf("%s: %v", name, err)
			}
		case out != nil || !errors.As(err, &got) || got.Code != fault.CodeExpired || got.Late != test.late:
			t.Errorf("%s: %d bytes, %+v", name, len(out), got)
		}
	}
}

// A key proof is late by the measured time although the clock stands still, and a challenge that is
// over on arrival is a matter of the clock.
func TestKeyWindow(t *testing.T) {
	serverKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, 32))
	loginKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	for name, test := range map[string]struct {
		expires, measured time.Duration
		late              bool
	}{
		"a slow signer, and a clock that is behind": {expires: time.Hour, measured: 20 * time.Second, late: true},
		"expired on arrival":                        {expires: -time.Second},
	} {
		holder, sessionKey, err := credential.NewSessionKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		k := &keyLogin{
			hello:   frame.KeyHello{Account: "alice", KeyID: "kid-1", Audience: Audience, SessionKey: sessionKey, Authority: "db:1"},
			signer:  advancingSigner{private: loginKey, advance: func() {}},
			binding: identity.LocalSocket(), trust: identity.Trust{Pin: ptrPin(identity.PinOf([32]byte(serverKey[32:])))},
			now: testClock, since: func(time.Time) time.Duration { return test.measured }, holder: holder,
		}
		k.Handshake = &Handshake{wipe: k.forget}
		k.await(k.onChallenge, frame.MaxBeforeLogin, nil)
		c := frame.KeyChallenge{
			ConnectionNonce: [32]byte{1}, ServerNonce: [32]byte{2}, ChallengeID: [16]byte{3},
			ExpiresAtNS: uint64(testClock().Add(test.expires).UnixNano()), ServerKey: [32]byte(serverKey[32:]), ServerVersion: 1,
		}
		signature := ed25519.Sign(serverKey, KeyChallengeTranscript(KeyHelloTranscript(k.hello, c, frame.Origin{}, k.binding), c))
		in, err := msgpack.Encode([]any{
			uint64(0x11), c.ConnectionNonce[:], c.ServerNonce[:], c.ChallengeID[:], c.ExpiresAtNS,
			c.ServerKey[:], c.ServerVersion, nil, signature,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := k.Next(context.Background(), in)
		var got *fault.Error
		if out != nil || !errors.As(err, &got) || got.Code != fault.CodeExpired || got.Late != test.late {
			t.Errorf("%s: %d bytes, %+v", name, len(out), got)
		}
	}
}
