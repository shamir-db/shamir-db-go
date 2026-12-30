package session_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

// loggedIn returns a server and a session it opened with a key.
func loggedIn(t *testing.T) (*server, *login.Session) {
	t.Helper()
	s := newServer(t)
	h, err := s.keyLogin(s.keyConfig())
	if err != nil {
		t.Fatal(err)
	}
	return s, h.Session()
}

func stateOf(t *testing.T, session *login.Session) *login.ResumeState {
	t.Helper()
	state, err := session.ResumeState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (s *server) resumeConfig(state *login.ResumeState) login.ResumeConfig {
	return login.ResumeConfig{State: state, Binding: s.binding, Now: fixedClock}
}

// resume runs a reconnect. challenge, if it is set, replaces the server's challenge.
func (s *server) resume(c login.ResumeConfig, challenge func() []byte) (*login.Handshake, error) {
	s.t.Helper()
	h, err := login.NewResume(c)
	if err != nil {
		return nil, err
	}
	out, err := h.Start()
	if err != nil {
		return h, err
	}
	in := s.onReconnect(out)
	if challenge != nil {
		in = challenge()
	}
	if out, err = h.Next(context.Background(), in); err != nil {
		return h, err
	}
	if h.Limit() != frame.MaxAfterLogin {
		s.t.Fatalf("the limit before the grant is %d", h.Limit())
	}
	_, err = h.Next(context.Background(), s.onReconnectProof(out))
	return h, err
}

func TestResume(t *testing.T) {
	s := newServer(t)
	h, err := s.passwordLogin(s.passwordConfig())
	if err != nil {
		t.Fatal(err)
	}
	session := h.Session()
	// Three generations in a row, each from the session before.
	for range 3 {
		h, err := s.resume(s.resumeConfig(stateOf(t, session)), nil)
		if err != nil {
			t.Fatal(err)
		}
		next := h.Session()
		if next.Account() != testAccount || next.Pin() != session.Pin() || next.ExpiresAtNS() != session.ExpiresAtNS() || !next.KDFUpgrade() {
			t.Fatalf("the session changed: %v", next)
		}
		request, err := sent(next, 4, []byte{0x05})
		if err != nil {
			t.Fatal(err)
		}
		if sequence, _, _ := s.onRequest(request); sequence != 0 {
			t.Fatalf("a new connection starts with the number %d", sequence)
		}
		session = next
	}
}

func TestResumeOnAnotherTransport(t *testing.T) {
	s, session := loggedIn(t)
	state := stateOf(t, session)
	s.binding = tlsBinding("ws", identity.WebSocket, 0x5b)
	if _, err := s.resume(s.resumeConfig(state), nil); err != nil {
		t.Errorf("TCP to WebSocket: %v", err)
	}
	c := s.resumeConfig(state)
	c.Binding = plainTCP(t)
	if _, err := login.NewResume(c); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("the handle would cross a channel without TLS: %v", err)
	}
}

// TestResumeStatesOfOneSession checks that every state follows the session:
// one that is behind would send the caller to a login while the session lives.
func TestResumeStatesOfOneSession(t *testing.T) {
	s, session := loggedIn(t)
	first, second := stateOf(t, session), stateOf(t, session)
	for i, state := range []*login.ResumeState{first, second, first, first} {
		h, err := s.resume(s.resumeConfig(state), nil)
		if err != nil {
			t.Fatalf("reconnect %d: %v", i, err)
		}
		if s.grant.Generation != uint64(i)+2 {
			t.Fatalf("reconnect %d: generation %d", i, s.grant.Generation)
		}
		// Wiping the connection that was left does not touch the session.
		session.Wipe()
		session = h.Session()
	}

	// Two exchanges at once: only one proof leaves.
	slow, slowChallenge := s.startResume(second)
	fast, fastChallenge := s.startResume(first)
	proof, err := fast.Next(context.Background(), fastChallenge)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := slow.Next(context.Background(), slowChallenge); !errors.Is(err, fault.ErrReconnectBusy) || out != nil {
		t.Errorf("a second proof for one generation: %v", err)
	}
	if h, err := s.resume(s.resumeConfig(second), nil); !errors.Is(err, fault.ErrReconnectBusy) || h.Done() {
		t.Errorf("a start while a proof is out: %v", err)
	}
	if _, err := fast.Next(context.Background(), s.onReconnectProof(proof)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.resume(s.resumeConfig(second), nil); err != nil {
		t.Errorf("the slower state afterwards: %v", err)
	}
}

// mustNeedALogin checks that a state is given up: nothing is sent any more.
func mustNeedALogin(t *testing.T, s *server, state *login.ResumeState) {
	t.Helper()
	h, err := login.NewResume(s.resumeConfig(state))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := h.Start(); !errors.Is(err, fault.ErrPrimaryLoginRequired) || out != nil {
		t.Errorf("the state was kept: %v", err)
	}
}

// TestResumeForgets has the cases where the server has proved that it does not
// continue this generation, and the ones after a proof was sent.
func TestResumeForgets(t *testing.T) {
	proven := map[string]func(*frame.ReconnectChallenge){
		"another handle":     func(c *frame.ReconnectChallenge) { c.HandleDigest[0] ^= 1 },
		"another generation": func(c *frame.ReconnectChallenge) { c.Generation++ },
		"another secret":     func(c *frame.ReconnectChallenge) { c.GenerationNonce = secret(0x01) },
	}
	for name, change := range proven {
		s, session := loggedIn(t)
		state := stateOf(t, session)
		h, err := s.resume(s.resumeConfig(state), func() []byte { return s.signReconnect(change) })
		if !errors.Is(err, fault.ErrPrimaryLoginRequired) {
			t.Errorf("%s: %v", name, err)
		}
		mustBeOver(t, h)
		mustNeedALogin(t, s, state)
	}

	closed := fault.New(fault.Transport, fault.CodeClosed, "", "")
	ended := fault.New(fault.Transport, fault.CodeEnded, "", "")
	afterProof := map[string]struct {
		end  func(*login.Handshake) error
		want error
	}{
		"close": {func(h *login.Handshake) error { return h.Lost(closed, false) }, fault.ErrPrimaryLoginRequired},
		"cut":   {func(h *login.Handshake) error { return h.Lost(ended, true) }, fault.ErrEnded},
		"abort": {func(h *login.Handshake) error { h.Abort(); return nil }, nil},
	}
	for name, c := range afterProof {
		s, session := loggedIn(t)
		state := stateOf(t, session)
		h, challenge := s.startResume(state)
		if _, err := h.Next(context.Background(), challenge); err != nil {
			t.Fatal(err)
		}
		if err := c.end(h); !errors.Is(err, c.want) {
			t.Errorf("%s after the proof: %v", name, err)
		}
		mustBeOver(t, h)
		mustNeedALogin(t, s, state)
	}

	s, session := loggedIn(t)
	state := stateOf(t, session)
	state.Forget()
	mustNeedALogin(t, s, state)
	if _, err := sent(session, 1, nil); err != nil {
		t.Errorf("the connection after Forget: %v", err)
	}
}

// TestForgetDuringAReconnect gives the state up between the proof and the
// grant: the connection comes, but nothing continues the session after it.
func TestForgetDuringAReconnect(t *testing.T) {
	s, session := loggedIn(t)
	state := stateOf(t, session)
	h, challenge := s.startResume(state)
	proof, err := h.Next(context.Background(), challenge)
	if err != nil {
		t.Fatal(err)
	}
	state.Forget()
	if _, err := h.Next(context.Background(), s.onReconnectProof(proof)); err != nil {
		t.Fatal(err)
	}
	next := h.Session()
	mustNeedALogin(t, s, state)
	if _, err := next.ResumeState(); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a new state after Forget: %v", err)
	}
	request, err := sent(next, 1, nil)
	if err != nil {
		t.Fatalf("the connection after Forget: %v", err)
	}
	s.onRequest(request)
}

// TestInvalidated has the answers session_invalidated and session_expired on
// the newest connection, on one a reconnect has replaced, and in between.
func TestInvalidated(t *testing.T) {
	s, session := loggedIn(t)
	state := stateOf(t, session)
	session.Invalidated()
	mustNeedALogin(t, s, state)

	s, session = loggedIn(t)
	state = stateOf(t, session)
	h, err := s.resume(s.resumeConfig(state), nil)
	if err != nil {
		t.Fatal(err)
	}
	next := h.Session()
	session.Invalidated()
	if _, err := sent(session, 1, nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a request on the old connection: %v", err)
	}
	if _, err := sent(next, 1, nil); err != nil {
		t.Errorf("the old connection ended the live session: %v", err)
	}
	if h, err = s.resume(s.resumeConfig(state), nil); err != nil {
		t.Fatalf("the state of the live session: %v", err)
	}

	next = h.Session()
	h, challenge := s.startResume(state)
	proof, err := h.Next(context.Background(), challenge)
	if err != nil {
		t.Fatal(err)
	}
	next.Invalidated()
	if _, err := h.Next(context.Background(), s.onReconnectProof(proof)); err != nil {
		t.Fatal(err)
	}
	if _, err := sent(h.Session(), 1, nil); err != nil {
		t.Errorf("the answer to an old request ended the reconnect: %v", err)
	}
	// End is for a session that is gone, whichever connection says so.
	next.End()
	mustNeedALogin(t, s, state)
}

// startResume starts a reconnect and returns the server's challenge.
func (s *server) startResume(state *login.ResumeState) (*login.Handshake, []byte) {
	s.t.Helper()
	h, err := login.NewResume(s.resumeConfig(state))
	if err != nil {
		s.t.Fatal(err)
	}
	out, err := h.Start()
	if err != nil {
		s.t.Fatal(err)
	}
	return h, s.onReconnect(out)
}

// TestResumeKeepsTheStateOtherwise has everything that can happen although the
// server still holds the session.
func TestResumeKeepsTheStateOtherwise(t *testing.T) {
	signed := func(change func(*frame.ReconnectChallenge)) func(*server, *login.Handshake, []byte) error {
		return func(s *server, h *login.Handshake, _ []byte) error {
			_, err := h.Next(context.Background(), s.signReconnect(change))
			return err
		}
	}
	lost := func(code string, cut bool) func(*server, *login.Handshake, []byte) error {
		return func(_ *server, h *login.Handshake, _ []byte) error {
			return h.Lost(fault.New(fault.Transport, code, "", ""), cut)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := map[string]struct {
		fail func(*server, *login.Handshake, []byte) error
		want error
	}{
		"close": {lost(fault.CodeClosed, false), fault.ErrReconnectRefused},
		"end":   {lost(fault.CodeEnded, false), fault.ErrReconnectRefused},
		"cut":   {lost(fault.CodeEnded, true), fault.ErrEnded},
		"reset": {lost(fault.CodeIO, false), fault.ErrTransport},
		"abort": {func(_ *server, h *login.Handshake, _ []byte) error { h.Abort(); return nil }, nil},
		"deadline before the proof": {func(_ *server, h *login.Handshake, challenge []byte) error {
			_, err := h.Next(canceled, challenge)
			return err
		}, context.Canceled},
		"broken frame": {func(_ *server, h *login.Handshake, _ []byte) error {
			_, err := h.Next(context.Background(), []byte{0x91})
			return err
		}, fault.ErrLayout},
		"unsigned challenge": {func(s *server, h *login.Handshake, _ []byte) error {
			s.alter["reconnect challenge"] = flip(16)
			_, err := h.Next(context.Background(), s.signReconnect(nil))
			return err
		}, fault.ErrIdentitySignature},
		"another server": {func(s *server, h *login.Handshake, _ []byte) error {
			s.key = privateKey(0x44)
			_, err := h.Next(context.Background(), s.signReconnect(func(c *frame.ReconnectChallenge) { c.ServerKey = publicKey(s.key) }))
			return err
		}, fault.ErrPinMismatch},
		"another key version": {signed(func(c *frame.ReconnectChallenge) { c.ServerVersion++ }), fault.ErrPinMismatch},
		// An old challenge of the server, replayed: also with the generation of its time.
		"another nonce":    {signed(func(c *frame.ReconnectChallenge) { c.ClientNonce[0] ^= 1; c.Generation++ }), fault.ErrProtocol},
		"expired":          {signed(func(c *frame.ReconnectChallenge) { c.ExpiresAtNS = testNow - 1 }), fault.ErrExpired},
		"another audience": {signed(func(c *frame.ReconnectChallenge) { c.Audience = "other" }), fault.ErrProtocol},
		"an origin": {signed(func(c *frame.ReconnectChallenge) {
			c.Origin = frame.Origin{Text: "https://a", Set: true}
		}), fault.ErrProtocol},
		"another channel": {signed(func(c *frame.ReconnectChallenge) { c.Exporter = secret(0x01) }), fault.ErrProtocol},
		"zero connection": {signed(func(c *frame.ReconnectChallenge) { c.NewConnectionNonce = secret(0) }), fault.ErrProtocol},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, session := loggedIn(t)
			state := stateOf(t, session)
			key := s.key
			h, challenge := s.startResume(state)
			if err := c.fail(s, h, challenge); !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
			mustBeOver(t, h)

			s.key, s.alter = key, map[string]func([]any) []any{}
			if _, err := s.resume(s.resumeConfig(state), nil); err != nil {
				t.Errorf("the state was lost: %v", err)
			}
		})
	}
}

func TestResumeChecksTheGrant(t *testing.T) {
	cases := map[string]struct {
		alter func([]any) []any
		want  error
	}{
		"another identity":   {flip(1), fault.ErrPrimaryLoginRequired},
		"another generation": {flip(3), fault.ErrPrimaryLoginRequired},
		"another connection": {flip(5), fault.ErrProtocol},
		"the old handle": {func(items []any) []any {
			old := fill(0x81)
			items[2] = old[:]
			return items
		}, fault.ErrProtocol},
		"a newer server": {func(items []any) []any {
			items[7] = []any{uint64(6), uint64(9)}
			return items
		}, fault.ErrQueryVersion},
		"tag": {flip(0), fault.ErrLayout},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, session := loggedIn(t)
			s.alter["reconnect grant"] = c.alter
			state := stateOf(t, session)
			h, err := s.resume(s.resumeConfig(state), nil)
			wantFault(t, err, c.want)
			mustBeOver(t, h)
			// The proof was sent: the old generation is gone.
			if _, err := s.resume(s.resumeConfig(state), nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
				t.Errorf("the state after a proof: %v", err)
			}
		})
	}
}

func TestResumeLifetime(t *testing.T) {
	s, session := loggedIn(t)
	state := stateOf(t, session)
	c := s.resumeConfig(state)
	c.Now = func() time.Time { return time.Unix(0, int64(session.ExpiresAtNS())) }
	h, err := s.resume(c, nil)
	wantFault(t, err, fault.ErrPrimaryLoginRequired)
	mustBeOver(t, h)

	// A logout ends every state of the session.
	s, session = loggedIn(t)
	state = stateOf(t, session)
	session.End()
	if _, err := s.resume(s.resumeConfig(state), nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a state after the logout: %v", err)
	}
	if _, err := session.ResumeState(); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a new state after the logout: %v", err)
	}
	if _, err := sent(session, 1, nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a request after the logout: %v", err)
	}

	// Closing the connection does not.
	s, session = loggedIn(t)
	state = stateOf(t, session)
	session.Wipe()
	if _, err := sent(session, 1, nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a request on a closed connection: %v", err)
	}
	if _, err := s.resume(s.resumeConfig(state), nil); err != nil {
		t.Errorf("a state after the close: %v", err)
	}

	if _, err := login.NewResume(login.ResumeConfig{Binding: s.binding, Now: fixedClock}); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("no state: %v", err)
	}
}

func TestResumeTruncated(t *testing.T) {
	s, session := loggedIn(t)
	h, err := login.NewResume(s.resumeConfig(stateOf(t, session)))
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Start()
	if err != nil {
		t.Fatal(err)
	}
	challenge := s.onReconnect(out)
	if out, err = h.Next(context.Background(), challenge); err != nil {
		t.Fatal(err)
	}
	grant := s.onReconnectProof(out)
	for cut := range len(challenge) {
		if _, err := frame.ReadReconnectChallenge(challenge[:cut]); !errors.Is(err, fault.ErrLayout) {
			t.Fatalf("the challenge cut at %d: %v", cut, err)
		}
	}
	for cut := range len(grant) {
		if _, err := frame.ReadReconnectGrant(grant[:cut]); !errors.Is(err, fault.ErrLayout) {
			t.Fatalf("the grant cut at %d: %v", cut, err)
		}
	}
}

// TestSessionPreparesAccountOperations checks that a session gives its own
// facts to a password change and to an enrollment.
func TestSessionPreparesAccountOperations(t *testing.T) {
	_, session := loggedIn(t)
	change, err := session.ChangePassword(crypto.NewSecret([]byte(testPassword)), crypto.NewSecret([]byte("another good password")),
		credential.KeepKeys, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := change.Begin()
	if err != nil || !bytes.HasPrefix(body, []byte{0x81, 0x09, 0x81, 0x00, 0xc4, 0x20}) || len(body) != 38 {
		t.Errorf("change password: % x, %v", body, err)
	}
	change.Wipe()

	key := loginKey(t, 0x45)
	begun := func(e credential.Enrollment, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		body, err := e.Begin(key.PublicKey(), "laptop")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	bob := "bob"
	for name, target := range map[string]*string{"own": nil, "bob": &bob} {
		want, err := frame.BeginEnrollment(target, key.PublicKey(), "laptop")
		if err != nil {
			t.Fatal(err)
		}
		got := begun(session.EnrollOwnKey())
		if target != nil {
			got = begun(session.EnrollKeyFor("Bob"))
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: got %x, want %x", name, got, want)
		}
	}
	// A form field that was left empty does not enroll the key for the caller.
	if _, err := session.EnrollKeyFor(""); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("another user without a name: %v", err)
	}
}
