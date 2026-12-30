package session_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

func loginKey(t *testing.T, seed byte) *credential.Ed25519 {
	t.Helper()
	raw := fill(seed)
	key, err := credential.NewEd25519(raw[:])
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func (s *server) keyConfig() login.KeyConfig {
	return login.KeyConfig{
		Account: "Alice", KeyID: "kid-1", Signer: loginKey(s.t, 0x42), Authority: login.Authority("DB.example", 7331),
		Binding: s.binding, Trust: identity.Trust{Pin: s.pin()}, Now: fixedClock,
	}
}

func (s *server) keyLogin(c login.KeyConfig) (*login.Handshake, error) {
	s.t.Helper()
	h, err := login.NewKey(c)
	if err != nil {
		return nil, err
	}
	out, err := h.Start()
	if err != nil {
		return h, err
	}
	if h.Limit() != frame.MaxBeforeLogin {
		s.t.Fatalf("the limit before the challenge is %d", h.Limit())
	}
	if out, err = h.Next(context.Background(), s.onHello(out)); err != nil {
		return h, err
	}
	if h.Limit() != frame.MaxAfterLogin {
		s.t.Fatalf("the limit before the grant is %d", h.Limit())
	}
	if out, err = h.Next(context.Background(), s.onKeyProofs(out)); err != nil {
		return h, err
	}
	if out != nil || !h.Done() {
		s.t.Fatal("the exchange has not ended")
	}
	return h, nil
}

func TestKeyLogin(t *testing.T) {
	s := newServer(t)
	h, err := s.keyLogin(s.keyConfig())
	if err != nil {
		t.Fatal(err)
	}
	session := h.Session()
	if session.Account() != testAccount || session.Pin() != *s.pin() || session.KDFUpgrade() {
		t.Fatalf("session: %v", session)
	}
	for want := range uint64(3) {
		request, err := sent(session, 1, []byte{byte(want)})
		if err != nil {
			t.Fatal(err)
		}
		if sequence, _, body := s.onRequest(request); sequence != want || !bytes.Equal(body, []byte{byte(want)}) {
			t.Fatalf("request %d has the number %d", want, sequence)
		}
	}
}

func TestKeyLoginRefusesAlteredFrames(t *testing.T) {
	other := publicKey(privateKey(0x44))
	replaceKey := func(index int) func([]any) []any {
		return func(items []any) []any {
			items = slices.Clone(items)
			items[index] = other[:]
			return items
		}
	}
	cases := []struct {
		name  string
		step  string
		alter func([]any) []any
		want  error
	}{
		{"tag", "key challenge", flip(0), fault.ErrLayout},
		{"connection nonce", "key challenge", flip(1), fault.ErrIdentitySignature},
		{"server nonce", "key challenge", flip(2), fault.ErrIdentitySignature},
		{"challenge id", "key challenge", flip(3), fault.ErrIdentitySignature},
		{"expiry", "key challenge", flip(4), fault.ErrIdentitySignature},
		{"server key", "key challenge", replaceKey(5), fault.ErrIdentitySignature},
		{"key version", "key challenge", flip(6), fault.ErrIdentitySignature},
		{"signature", "key challenge", flip(8), fault.ErrIdentitySignature},
		{"eight elements", "key challenge", func(items []any) []any { return items[:8] }, fault.ErrLayout},

		{"grant tag", "key grant", flip(0), fault.ErrLayout},
		{"account", "key grant", flip(1), fault.ErrProtocol},
		{"key id", "key grant", flip(2), fault.ErrProtocol},
		{"session key", "key grant", flip(3), fault.ErrProtocol},
		{"audience", "key grant", flip(4), fault.ErrProtocol},
		{"grant server key", "key grant", replaceKey(5), fault.ErrProtocol},
		{"grant key version", "key grant", flip(6), fault.ErrProtocol},
		{"transcript hash", "key grant", flip(7), fault.ErrProtocol},
		{"receipt", "key grant", flip(8), fault.ErrIdentitySignature},
		{"identity", "key grant", flip(9), fault.ErrIdentitySignature},
		{"handle", "key grant", flip(10), fault.ErrIdentitySignature},
		{"generation", "key grant", flip(11), fault.ErrIdentitySignature},
		{"generation nonce", "key grant", flip(12), fault.ErrIdentitySignature},
		{"no query version", "key grant", func(items []any) []any { items[15] = nil; return items }, fault.ErrQueryVersion},
		{"sixteen elements", "key grant", func(items []any) []any { return items[:16] }, fault.ErrLayout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newServer(t)
			s.alter[c.step] = c.alter
			h, err := s.keyLogin(s.keyConfig())
			wantFault(t, err, c.want)
			mustBeOver(t, h)
		})
	}
}

func TestKeyLoginChecksTheServer(t *testing.T) {
	s := newServer(t)
	s.expiresNS = testNow - 1
	_, err := s.keyLogin(s.keyConfig())
	wantFault(t, err, fault.ErrExpired)

	s = newServer(t)
	c := s.keyConfig()
	s.key = privateKey(0x44)
	_, err = s.keyLogin(c)
	if f := wantFault(t, err, fault.ErrPinMismatch); f.Server.PresentedPin != *s.pin() || f.Server.Rotation != nil {
		t.Errorf("another server: %+v", f.Server)
	}

	rotated := func() (*server, login.KeyConfig) {
		s := newServer(t)
		c := s.keyConfig()
		s.previous, s.key, s.untilNS = s.key, privateKey(0x44), testNow+3600*testSecond
		return s, c
	}
	s, c = rotated()
	signer := &recordingSigner{Ed25519: loginKey(t, 0x42)}
	c.Signer = signer
	_, err = s.keyLogin(c)
	if f := wantFault(t, err, fault.ErrPinMismatch); f.Server.Rotation == nil || f.Server.Rotation.NewPin != *s.pin() {
		t.Errorf("a rotation nobody agreed to: %+v", f.Server.Rotation)
	}
	if signer.messages != 0 {
		t.Error("the key signed for a server that was not accepted")
	}

	s, c = rotated()
	c.Trust.AcceptRotation = true
	h, err := s.keyLogin(c)
	if err != nil {
		t.Fatalf("an accepted rotation: %v", err)
	}
	if h.Session().Pin() != *s.pin() {
		t.Error("the session has the old pin")
	}
}

// recordingSigner counts what it signs and may answer something else.
type recordingSigner struct {
	*credential.Ed25519
	messages int
	answer   func(signature []byte) ([]byte, error)
}

func (r *recordingSigner) Sign(ctx context.Context, message []byte) ([]byte, error) {
	r.messages++
	signature, err := r.Ed25519.Sign(ctx, message)
	if err != nil || r.answer == nil {
		return signature, err
	}
	return r.answer(signature)
}

func TestKeyLoginSigner(t *testing.T) {
	broken := errors.New("the token was removed")
	cases := map[string]func([]byte) ([]byte, error){
		"failure":         func([]byte) ([]byte, error) { return nil, broken },
		"short signature": func(b []byte) ([]byte, error) { return b[:63], nil },
		"wrong signature": func(b []byte) ([]byte, error) { b[0] ^= 1; return b, nil },
		"no signature":    func([]byte) ([]byte, error) { return nil, nil },
	}
	for name, answer := range cases {
		s := newServer(t)
		c := s.keyConfig()
		c.Signer = &recordingSigner{Ed25519: loginKey(t, 0x42), answer: answer}
		h, err := s.keyLogin(c)
		f := wantFault(t, err, fault.ErrLocal)
		if f.Code != fault.CodeSigner || errors.Is(err, broken) != (name == "failure") {
			t.Errorf("%s: %v", name, err)
		}
		mustBeOver(t, h)
	}
}

// waitingSigner holds a signature back until it is told to go on.
type waitingSigner struct {
	*credential.Ed25519
	asked, release chan struct{}
}

func (w *waitingSigner) Sign(ctx context.Context, message []byte) ([]byte, error) {
	close(w.asked)
	peer.Held(w.release)
	return w.Ed25519.Sign(ctx, message)
}

// TestKeyLoginAbortedWhileSigning aborts from another goroutine, as a timeout does.
func TestKeyLoginAbortedWhileSigning(t *testing.T) {
	s := newServer(t)
	c := s.keyConfig()
	signer := &waitingSigner{Ed25519: loginKey(t, 0x42), asked: make(chan struct{}), release: make(chan struct{})}
	c.Signer = signer
	h, err := login.NewKey(c)
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Start()
	if err != nil {
		t.Fatal(err)
	}
	challenge := s.onHello(out)
	go func() {
		peer.Held(signer.asked)
		h.Abort()
		close(signer.release)
	}()
	out, err = h.Next(context.Background(), challenge)
	if f := wantFault(t, err, fault.ErrLocal); f.Code != fault.CodeCanceled || out != nil {
		t.Errorf("an aborted login: % x, %v", out, err)
	}
	mustBeOver(t, h)
}

func TestLoginKeepsItsOwnPin(t *testing.T) {
	s := newServer(t)
	password, key := s.passwordConfig(), s.keyConfig()
	first, err := login.NewPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	second, err := login.NewKey(key)
	if err != nil {
		t.Fatal(err)
	}
	// The caller reuses its variables while the logins run.
	*password.Trust.Pin, *key.Trust.Pin = identity.Pin{}, identity.Pin{}
	out, err := first.Start()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Next(context.Background(), s.onAuthInit(out)); err != nil {
		t.Errorf("a login with a password: %v", err)
	}
	if out, err = second.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Next(context.Background(), s.onHello(out)); err != nil {
		t.Errorf("a login with a key: %v", err)
	}
}

func TestKeyLoginInput(t *testing.T) {
	cases := map[string]func(*login.KeyConfig){
		"no account":     func(c *login.KeyConfig) { c.Account = "" },
		"no key id":      func(c *login.KeyConfig) { c.KeyID = "" },
		"bad key id":     func(c *login.KeyConfig) { c.KeyID = "kid 1" },
		"no signer":      func(c *login.KeyConfig) { c.Signer = nil },
		"no authority":   func(c *login.KeyConfig) { c.Authority = "" },
		"no pin":         func(c *login.KeyConfig) { c.Trust = identity.Trust{AcceptNew: true} },
		"no clock":       func(c *login.KeyConfig) { c.Now = nil },
		"no binding":     func(c *login.KeyConfig) { c.Binding = identity.Binding{} },
		"too long an id": func(c *login.KeyConfig) { c.KeyID = string(bytes.Repeat([]byte{'k'}, 65)) },
	}
	for name, change := range cases {
		c := newServer(t).keyConfig()
		change(&c)
		if _, err := login.NewKey(c); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAuthority(t *testing.T) {
	cases := []struct {
		host string
		port uint16
		want string
	}{
		{"DB.Example.COM", 7331, "db.example.com:7331"},
		{"127.0.0.1", 1, "127.0.0.1:1"},
		{"::1", 443, "[::1]:443"},
		{"[2001:DB8::1]", 443, "[2001:db8::1]:443"},
	}
	for _, c := range cases {
		if got := login.Authority(c.host, c.port); got != c.want {
			t.Errorf("%s: %s, want %s", c.host, got, c.want)
		}
	}
}

func TestKeyLoginTruncated(t *testing.T) {
	s := newServer(t)
	h, err := login.NewKey(s.keyConfig())
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Start()
	if err != nil {
		t.Fatal(err)
	}
	challenge := s.onHello(out)
	if out, err = h.Next(context.Background(), challenge); err != nil {
		t.Fatal(err)
	}
	grant := s.onKeyProofs(out)
	for cut := range len(challenge) {
		if _, err := frame.ReadKeyChallenge(challenge[:cut]); !errors.Is(err, fault.ErrLayout) {
			t.Fatalf("the challenge cut at %d: %v", cut, err)
		}
	}
	for cut := range len(grant) {
		if _, err := frame.ReadKeyGrant(grant[:cut]); !errors.Is(err, fault.ErrLayout) {
			t.Fatalf("the grant cut at %d: %v", cut, err)
		}
	}
}
