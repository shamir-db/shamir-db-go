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

func TestRequestNumbers(t *testing.T) {
	s := testSession()
	// A request that could not be made takes no number.
	if _, err := s.Request(1, make([]byte, frame.MaxAfterLogin)); !errors.Is(err, fault.ErrTooLarge) {
		t.Errorf("a request larger than a frame: %v", err)
	}
	largest, err := s.Request(1, make([]byte, frame.MaxAfterLogin-requestOverhead))
	if err != nil || len(largest) > frame.MaxAfterLogin || sequenceOf(t, largest) != 0 {
		t.Fatalf("the largest request: %d bytes, %v", len(largest), err)
	}

	const workers, each = 8, 50
	numbers := make(chan uint64, workers*each)
	var wait sync.WaitGroup
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range each {
				request, err := s.Request(2, []byte{1})
				if err != nil {
					t.Error(err)
					return
				}
				numbers <- sequenceOf(t, request)
			}
		}()
	}
	wait.Wait()
	close(numbers)
	seen := map[uint64]bool{}
	for n := range numbers {
		seen[n] = true
	}
	for n := uint64(1); n <= workers*each; n++ {
		if !seen[n] {
			t.Fatalf("the number %d is missing", n)
		}
	}

	s.sequence = math.MaxUint64 - 1
	last, err := s.Request(1, nil)
	if err != nil || sequenceOf(t, last) != math.MaxUint64-1 {
		t.Errorf("the last number: %v", err)
	}
	var f *fault.Error
	if _, err := s.Request(1, nil); !errors.As(err, &f) || f.Code != fault.CodeSequence {
		t.Errorf("after the last number: %v", err)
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

func TestResumeStateIsSpentOnce(t *testing.T) {
	state, err := testSession().ResumeState()
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results[i] = state.spend()
		}()
	}
	wait.Wait()
	won := 0
	for _, err := range results {
		if err == nil {
			won++
		} else if !errors.Is(err, fault.ErrPrimaryLoginRequired) {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Errorf("%d exchanges may send a proof", won)
	}
}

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
		resumeState, err := testSession().ResumeState()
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
