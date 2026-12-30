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
		request, err := next.Request(4, []byte{0x05})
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
	exporter := fill(0x5b)
	socket, err := identity.WebSocketTLS(exporter[:])
	if err != nil {
		t.Fatal(err)
	}
	s.binding = socket
	if _, err := s.resume(s.resumeConfig(stateOf(t, session)), nil); err != nil {
		t.Errorf("TCP to WebSocket: %v", err)
	}

	state := stateOf(t, session)
	c := s.resumeConfig(state)
	c.Binding = identity.PlainTCP()
	if _, err := login.NewResume(c); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("the handle would cross a channel without TLS: %v", err)
	}
}

func TestResumeStateWorksOnce(t *testing.T) {
	s, session := loggedIn(t)
	state := stateOf(t, session)
	if _, err := s.resume(s.resumeConfig(state), nil); err != nil {
		t.Fatal(err)
	}
	h, err := s.resume(s.resumeConfig(state), nil)
	wantFault(t, err, fault.ErrPrimaryLoginRequired)
	mustBeOver(t, h)

	// Two exchanges with one state: only the first sends a proof.
	s, session = loggedIn(t)
	state = stateOf(t, session)
	start := func() (*login.Handshake, []byte) {
		h, err := login.NewResume(s.resumeConfig(state))
		if err != nil {
			t.Fatal(err)
		}
		out, err := h.Start()
		if err != nil {
			t.Fatal(err)
		}
		return h, s.onReconnect(out)
	}
	first, challenge1 := start()
	second, challenge2 := start()
	if _, err := first.Next(context.Background(), challenge1); err != nil {
		t.Fatal(err)
	}
	out, err := second.Next(context.Background(), challenge2)
	if !errors.Is(err, fault.ErrPrimaryLoginRequired) || out != nil {
		t.Errorf("a second proof: %v", err)
	}
}

func TestResumeForgetsAfterARefusal(t *testing.T) {
	forgotten := func(t *testing.T, s *server, state *login.ResumeState) {
		t.Helper()
		h, err := login.NewResume(s.resumeConfig(state))
		if err != nil {
			t.Fatal(err)
		}
		if out, err := h.Start(); !errors.Is(err, fault.ErrPrimaryLoginRequired) || out != nil {
			t.Errorf("the state was kept: %v", err)
		}
	}

	s, session := loggedIn(t)
	state := stateOf(t, session)
	h, err := login.NewResume(s.resumeConfig(state))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Start(); err != nil {
		t.Fatal(err)
	}
	wantFault(t, h.Closed(), fault.ErrPrimaryLoginRequired)
	forgotten(t, s, state)

	// A challenge that does not know the session is a refusal too.
	refusals := map[string]func(*frame.ReconnectChallenge){
		"expired":            func(c *frame.ReconnectChallenge) { c.ExpiresAtNS = testNow - 1 },
		"another nonce":      func(c *frame.ReconnectChallenge) { c.ClientNonce[0] ^= 1 },
		"another handle":     func(c *frame.ReconnectChallenge) { c.HandleDigest[0] ^= 1 },
		"another generation": func(c *frame.ReconnectChallenge) { c.Generation++ },
		"another secret":     func(c *frame.ReconnectChallenge) { c.GenerationNonce = secret(0x01) },
		"zero connection":    func(c *frame.ReconnectChallenge) { c.NewConnectionNonce = secret(0) },
	}
	for name, change := range refusals {
		t.Run(name, func(t *testing.T) {
			s, session := loggedIn(t)
			state := stateOf(t, session)
			h, err := s.resume(s.resumeConfig(state), func() []byte { return s.signReconnect(change) })
			wantFault(t, err, fault.ErrPrimaryLoginRequired)
			mustBeOver(t, h)
			forgotten(t, s, state)
		})
	}
}

func TestResumeKeepsTheStateOtherwise(t *testing.T) {
	cases := map[string]struct {
		change func(*server) func() []byte
		want   error
	}{
		"unsigned challenge": {func(s *server) func() []byte {
			s.alter["reconnect challenge"] = flip(16)
			return func() []byte { return s.signReconnect(nil) }
		}, fault.ErrIdentitySignature},
		"another server": {func(s *server) func() []byte {
			return func() []byte {
				s.key = privateKey(0x44)
				return s.signReconnect(func(c *frame.ReconnectChallenge) { c.ServerKey = publicKey(s.key) })
			}
		}, fault.ErrPinMismatch},
		"another key version": {func(s *server) func() []byte {
			return func() []byte {
				return s.signReconnect(func(c *frame.ReconnectChallenge) { c.ServerVersion++ })
			}
		}, fault.ErrPinMismatch},
		"another audience": {func(s *server) func() []byte {
			return func() []byte {
				return s.signReconnect(func(c *frame.ReconnectChallenge) { c.Audience = "other" })
			}
		}, fault.ErrProtocol},
		"an origin": {func(s *server) func() []byte {
			return func() []byte {
				return s.signReconnect(func(c *frame.ReconnectChallenge) { c.Origin = frame.Origin{Text: "https://a", Set: true} })
			}
		}, fault.ErrProtocol},
		"another channel": {func(s *server) func() []byte {
			return func() []byte {
				return s.signReconnect(func(c *frame.ReconnectChallenge) { c.Exporter = secret(0x01) })
			}
		}, fault.ErrProtocol},
		"broken frame": {func(*server) func() []byte { return func() []byte { return []byte{0x91} } }, fault.ErrLayout},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, session := loggedIn(t)
			state := stateOf(t, session)
			key := s.key
			h, err := s.resume(s.resumeConfig(state), c.change(s))
			wantFault(t, err, c.want)
			mustBeOver(t, h)

			// The right server still continues the session.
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
	if _, err := session.Request(1, nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
		t.Errorf("a request after the logout: %v", err)
	}

	// Closing the connection does not.
	s, session = loggedIn(t)
	state = stateOf(t, session)
	session.Wipe()
	if _, err := session.Request(1, nil); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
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
	s, session := loggedIn(t)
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

	enrollment := session.Enrollment("")
	if enrollment.Account != testAccount || enrollment.Server != *s.pin() || enrollment.ForUser != "" {
		t.Errorf("enrollment: %+v", enrollment)
	}
}
