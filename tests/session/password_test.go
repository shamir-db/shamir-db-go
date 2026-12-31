package session_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

func (s *server) passwordConfig() login.PasswordConfig {
	return login.PasswordConfig{
		Account: "ALICE", Password: crypto.NewSecret([]byte(testPassword)), Binding: s.binding,
		Trust: identity.Trust{Pin: s.pin()}, Now: fixedClock,
	}
}

// passwordLogin runs the exchange until it ends and returns the error.
func (s *server) passwordLogin(c login.PasswordConfig) (*login.Handshake, error) {
	s.t.Helper()
	h, err := login.NewPassword(c)
	if err != nil {
		return nil, err
	}
	out, err := h.Start()
	if err != nil {
		return h, err
	}
	steps := []func([]byte) []byte{
		s.onAuthInit,
		s.onProof,
		func([]byte) []byte { return s.activationChallenge() },
		s.onConfirm,
	}
	limits := []int{frame.MaxBeforeLogin, frame.MaxBeforeLogin, frame.MaxBeforeLogin, frame.MaxAfterLogin}
	for i, step := range steps {
		if h.Done() || h.Limit() != limits[i] {
			s.t.Fatalf("step %d: done %v, limit %d", i, h.Done(), h.Limit())
		}
		if out, err = h.Next(context.Background(), step(out)); err != nil {
			return h, err
		}
	}
	if out != nil || !h.Done() {
		s.t.Fatal("the exchange has not ended")
	}
	return h, nil
}

func TestPasswordLogin(t *testing.T) {
	s := newServer(t)
	h, err := s.passwordLogin(s.passwordConfig())
	if err != nil {
		t.Fatal(err)
	}
	session := h.Session()
	if session.Account() != testAccount || session.Pin() != *s.pin() || session.ExpiresAtNS() != s.grant.ExpiresAtNS ||
		session.QueryVersion() != 5 || !session.KDFUpgrade() {
		t.Fatalf("session: %v", session)
	}
	names := session.Dictionaries()
	if len(names) != 1 || names[0].Database != "default" || names[0].Repo != "main" || !names[0].Complete ||
		len(names[0].Entries) != 1 || names[0].Entries[0] != (frame.DictionaryEntry{ID: 1, Name: "id"}) {
		t.Fatalf("dictionaries: %+v", names)
	}
	if !bytes.Equal(session.Identity().Bytes(), s.grant.Identity.Bytes()) {
		t.Fatal("the identity of the session is not the one of the grant")
	}
	for want, body := range [][]byte{{0x01}, nil, bytes.Repeat([]byte{0x07}, 70_000)} {
		request, err := sent(session, uint32(want)+9, body)
		if err != nil {
			t.Fatal(err)
		}
		sequence, id, got := s.onRequest(request)
		if sequence != uint64(want) || id != uint32(want)+9 || !bytes.Equal(got, body) {
			t.Fatalf("request %d: sequence %d, id %d, %d bytes", want, sequence, id, len(got))
		}
	}
}

func TestPasswordLoginOnEveryChannel(t *testing.T) {
	socket := tlsBinding("ws", identity.WebSocket, 0x5b)
	for _, binding := range []identity.Binding{plainTCP(t), identity.LocalSocket(), socket} {
		s := newServer(t)
		s.binding = binding
		if _, err := s.passwordLogin(s.passwordConfig()); err != nil {
			t.Errorf("%s: %v", binding.Listener, err)
		}
	}
}

// TestPasswordLoginRefusesAlteredFrames changes one element of one frame.
func TestPasswordLoginRefusesAlteredFrames(t *testing.T) {
	set := func(index int, value any) func([]any) []any {
		return func(items []any) []any {
			items = slices.Clone(items)
			items[index] = value
			return items
		}
	}
	otherKey := publicKey(privateKey(0x44))
	cases := []struct {
		name  string
		step  string
		alter func([]any) []any
		want  error
	}{
		{"salt", "challenge", flip(0), fault.ErrIdentitySignature},
		{"memory", "challenge", flip(1), fault.ErrIdentitySignature},
		{"passes", "challenge", flip(2), fault.ErrIdentitySignature},
		{"lanes", "challenge", flip(3), fault.ErrIdentitySignature},
		{"version", "challenge", flip(4), fault.ErrIdentitySignature},
		{"server nonce", "challenge", flip(5), fault.ErrIdentitySignature},
		{"server key", "challenge", set(6, otherKey[:]), fault.ErrIdentitySignature},
		{"challenge signature", "challenge", flip(7), fault.ErrIdentitySignature},
		{"zero challenge signature", "challenge", set(7, make([]byte, 64)), fault.ErrIdentitySignature},
		{"rotation that is no array", "challenge", set(8, []byte{0x01}), fault.ErrLayout},
		{"salt of 15 bytes", "challenge", set(0, make([]byte, 15)), fault.ErrLayout},
		{"eight elements", "challenge", func(items []any) []any { return items[:8] }, fault.ErrLayout},
		{"ten elements", "challenge", func(items []any) []any { return append(items, uint64(0)) }, fault.ErrLayout},

		{"server proof", "auth_ok", flip(0), fault.ErrServerProof},
		{"changed key", "auth_ok", set(1, otherKey[:]), fault.ErrIdentitySignature},
		{"final signature", "auth_ok", flip(2), fault.ErrIdentitySignature},
		{"session id", "auth_ok", flip(3), fault.ErrIdentitySignature},
		{"expiry", "auth_ok", flip(4), fault.ErrIdentitySignature},
		{"query version above a byte", "auth_ok", set(7, uint64(256)), fault.ErrLayout},
		{"rotation hint of three elements", "auth_ok", set(8, []any{uint64(1), uint64(2), uint64(3)}), fault.ErrLayout},
		{"upgrade that is no boolean", "auth_ok", set(9, uint64(1)), fault.ErrLayout},
		{"nine elements", "auth_ok", func(items []any) []any { return items[:9] }, fault.ErrLayout},
		{"twelve elements", "auth_ok", func(items []any) []any { return append(items, nil) }, fault.ErrLayout},

		{"tag of the activation", "activation", set(0, uint64(0x21)), fault.ErrLayout},
		{"session of the activation", "activation", flip(3), fault.ErrProtocol},
		{"expired activation", "activation", set(2, testNow-1), fault.ErrExpired},

		{"tag of the grant", "activation grant", set(0, uint64(0x33)), fault.ErrLayout},
		{"short handle", "activation grant", set(2, make([]byte, 31)), fault.ErrLayout},
		{"another query version", "activation grant", set(7, []any{uint64(2), uint64(4)}), fault.ErrQueryVersion},
		{"no range of query versions", "activation grant", set(7, uint64(5)), fault.ErrQueryVersion},
		{"grant without dictionaries", "activation grant", func(items []any) []any { return items[:8] }, fault.ErrLayout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newServer(t)
			s.alter[c.step] = c.alter
			h, err := s.passwordLogin(s.passwordConfig())
			wantFault(t, err, c.want)
			if errors.Is(err, fault.ErrIdentity) {
				var identityFault *fault.Error
				if !errors.As(err, &identityFault) {
					t.Fatal("identity fault was not typed")
				}
				wantPin := c.name == "server proof"
				if (identityFault.Server != nil) != wantPin {
					t.Errorf("%s: presented pin is %v, want-present=%v", c.name, identityFault.Server, wantPin)
				}
				if identityFault.Server != nil {
					if identityFault.Server.PresentedPin != identity.PinOf(publicKey(s.key)) {
						t.Errorf("%s: presented pin does not match the server key", c.name)
					}
				}
			}
			mustBeOver(t, h)
		})
	}
}

// mustBeOver checks that an exchange that failed accepts nothing more.
func mustBeOver(t *testing.T, h *login.Handshake) {
	t.Helper()
	if h.Done() || h.Session() != nil {
		t.Error("a failed exchange has a session")
	}
	if _, err := h.Next(context.Background(), []byte{0x90}); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a frame after the end: %v", err)
	}
	if _, err := h.Start(); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a start after the end: %v", err)
	}
}

func TestPasswordLoginRefusesHostileKDF(t *testing.T) {
	good := crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version}
	cases := map[string]func(*crypto.KDFParams){
		"memory below": func(p *crypto.KDFParams) { p.MemoryKB = crypto.MinMemoryKB - 1 },
		"memory above": func(p *crypto.KDFParams) { p.MemoryKB = crypto.MaxMemoryKB + 1 },
		"passes below": func(p *crypto.KDFParams) { p.Time = crypto.MinTime - 1 },
		"passes above": func(p *crypto.KDFParams) { p.Time = crypto.MaxTime + 1 },
		"no lanes":     func(p *crypto.KDFParams) { p.Parallelism = 0 },
		"lanes above":  func(p *crypto.KDFParams) { p.Parallelism = crypto.MaxParallelism + 1 },
		"old version":  func(p *crypto.KDFParams) { p.Version = 0x10 },
	}
	for name, change := range cases {
		s := newServer(t)
		s.kdf = good
		change(&s.kdf)
		h, err := s.passwordLogin(s.passwordConfig())
		if !errors.Is(err, fault.ErrKDFRejected) || !errors.Is(err, fault.ErrProtocol) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		mustBeOver(t, h)
	}
}

func TestFirstUse(t *testing.T) {
	ctx := context.Background()
	store := identity.NewMemoryStore()
	s := newServer(t)

	c := s.passwordConfig()
	c.Trust = identity.Trust{}
	_, err := s.passwordLogin(c)
	if f := wantFault(t, err, fault.ErrUnknownServer); f.Server.PresentedPin != *s.pin() {
		t.Error("the refusal does not name the presented pin")
	}

	c.Trust.AcceptNew = true
	h, err := s.passwordLogin(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, "db", nil, h.Session().Pin()); err != nil {
		t.Fatal(err)
	}
	if c.Trust.Pin, err = store.Pin(ctx, "db"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.passwordLogin(c); err != nil {
		t.Errorf("the saved pin: %v", err)
	}

	// AcceptNew does not weaken a pin.
	s.key = privateKey(0x44)
	_, err = s.passwordLogin(c)
	if f := wantFault(t, err, fault.ErrPinMismatch); f.Server.PresentedPin != *s.pin() || f.Server.Rotation != nil {
		t.Errorf("another server: %+v", f.Server)
	}
}

func TestRotationOfTheServerKey(t *testing.T) {
	rotated := func(untilNS uint64) (*server, login.PasswordConfig) {
		s := newServer(t)
		c := s.passwordConfig()
		s.previous, s.key, s.untilNS = s.key, privateKey(0x44), untilNS
		return s, c
	}
	day := 24 * 3600 * testSecond

	s, c := rotated(testNow + day)
	_, err := s.passwordLogin(c)
	f := wantFault(t, err, fault.ErrPinMismatch)
	want := fault.Rotation{PreviousPin: *c.Trust.Pin, NewPin: *s.pin(), UntilNS: s.untilNS}
	if f.Server.Rotation == nil || *f.Server.Rotation != want {
		t.Errorf("a rotation nobody agreed to: %+v", f.Server.Rotation)
	}

	s, c = rotated(testNow + day)
	c.Trust.AcceptRotation = true
	h, err := s.passwordLogin(c)
	if err != nil {
		t.Fatalf("an accepted rotation: %v", err)
	}
	if h.Session().Pin() != *s.pin() {
		t.Error("the session has the old pin")
	}

	refusals := map[string]func(*server, *login.PasswordConfig){
		"overlap has ended":     func(s *server, _ *login.PasswordConfig) { s.untilNS = testNow },
		"overlap without end":   func(s *server, _ *login.PasswordConfig) { s.untilNS = testNow + 8*day },
		"signed by another key": func(s *server, _ *login.PasswordConfig) { s.previous = privateKey(0x45) },
		"no chain":              func(s *server, _ *login.PasswordConfig) { s.previous = nil },
		"no word in auth_ok": func(s *server, _ *login.PasswordConfig) {
			s.alter["auth_ok"] = func(items []any) []any { items[8] = nil; return items }
		},
		"forged word in auth_ok": func(s *server, _ *login.PasswordConfig) {
			s.alter["auth_ok"] = func(items []any) []any { items[8] = flip(1)(items[8].([]any)); return items }
		},
	}
	for name, change := range refusals {
		s, c := rotated(testNow + day)
		c.Trust.AcceptRotation = true
		change(s, &c)
		_, err := s.passwordLogin(c)
		if f := wantFault(t, err, fault.ErrPinMismatch); f.Server.Rotation != nil {
			t.Errorf("%s: a rotation is reported", name)
		}
	}
}

func TestPasswordLoginStates(t *testing.T) {
	s := newServer(t)
	fresh := func() *login.Handshake {
		h, err := login.NewPassword(s.passwordConfig())
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := fresh()
	if _, err := h.Next(context.Background(), []byte{0x90}); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a frame before the start: %v", err)
	}
	mustBeOver(t, h)

	h = fresh()
	if _, err := h.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Start(); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a second start: %v", err)
	}
	mustBeOver(t, h)

	h = fresh()
	if _, err := h.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Next(context.Background(), make([]byte, frame.MaxBeforeLogin+1)); !errors.Is(err, fault.ErrTooLarge) {
		t.Errorf("a large frame before the login: %v", err)
	}
	mustBeOver(t, h)

	h = fresh()
	h.Abort()
	mustBeOver(t, h)

	// A frame after the end is an error and changes nothing for the session.
	done, err := s.passwordLogin(s.passwordConfig())
	if err != nil {
		t.Fatal(err)
	}
	session := done.Session()
	if _, err := done.Next(context.Background(), []byte{0x90}); !errors.Is(err, fault.ErrWrongState) {
		t.Errorf("a frame after the grant: %v", err)
	}
	if _, err := sent(session, 1, []byte{1}); err != nil {
		t.Errorf("the session after a stray frame: %v", err)
	}
}

// TestLostConnection tells a refusal of the server from a connection that
// anyone on the path could have cut.
func TestLostConnection(t *testing.T) {
	closed := fault.New(fault.Transport, fault.CodeClosed, "", "")
	ended := fault.New(fault.Transport, fault.CodeEnded, "", "")
	timeout := errors.New("i/o timeout")
	cases := []struct {
		name string
		err  error
		cut  bool
		want error
	}{
		{"close frame", closed, false, fault.ErrLoginRefused},
		{"close frame before a cut", closed, true, fault.ErrLoginRefused},
		{"close_notify, or an end without TLS", ended, false, fault.ErrLoginRefused},
		{"cut", ended, true, fault.ErrEnded},
		{"timeout", timeout, false, timeout},
		{"no error given", nil, true, fault.ErrEnded},
	}
	for _, c := range cases {
		s := newServer(t)
		h, err := login.NewPassword(s.passwordConfig())
		if err != nil {
			t.Fatal(err)
		}
		out, err := h.Start()
		if err != nil {
			t.Fatal(err)
		}
		// After the proof the difference matters most: "wrong password" or not.
		if _, err := h.Next(context.Background(), s.onAuthInit(out)); err != nil {
			t.Fatal(err)
		}
		got := h.Lost(c.err, c.cut)
		if !errors.Is(got, c.want) || errors.Is(got, fault.ErrRefused) != (c.want == fault.ErrLoginRefused) {
			t.Errorf("%s: %v", c.name, got)
		}
		mustBeOver(t, h)
		// Later losses change nothing.
		if again := h.Lost(timeout, false); again != timeout {
			t.Errorf("%s: a loss after the end: %v", c.name, again)
		}
	}
}

func TestPasswordLoginCanceled(t *testing.T) {
	s := newServer(t)
	h, err := login.NewPassword(s.passwordConfig())
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Start()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = h.Next(ctx, s.onAuthInit(out))
	if !errors.Is(err, context.Canceled) || !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a canceled login: %v", err)
	}
	mustBeOver(t, h)
}

func TestPasswordLoginInput(t *testing.T) {
	cases := map[string]func(*login.PasswordConfig){
		"no account":     func(c *login.PasswordConfig) { c.Account = " " },
		"no password":    func(c *login.PasswordConfig) { c.Password = crypto.Secret{} },
		"no clock":       func(c *login.PasswordConfig) { c.Now = nil },
		"no binding":     func(c *login.PasswordConfig) { c.Binding = identity.Binding{} },
		"zero exporter":  func(c *login.PasswordConfig) { c.Binding.Exporter = crypto.NewSecret(make([]byte, 32)) },
		"short exporter": func(c *login.PasswordConfig) { c.Binding.Exporter = crypto.NewSecret([]byte{1}) },
	}
	for name, change := range cases {
		c := newServer(t).passwordConfig()
		change(&c)
		if _, err := login.NewPassword(c); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v", name, err)
		}
	}

	c := newServer(t).passwordConfig()
	c.Random = io.LimitReader(bytes.NewReader(nil), 0)
	h, err := login.NewPassword(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Start(); !errors.Is(err, fault.ErrLocal) || !errors.Is(err, io.EOF) {
		t.Errorf("no randomness: %v", err)
	}
	mustBeOver(t, h)
}

func TestPasswordLoginClock(t *testing.T) {
	s := newServer(t)
	c := s.passwordConfig()
	c.Now = func() time.Time { return time.Unix(-1, 0) }
	h, err := s.passwordLogin(c)
	wantFault(t, err, fault.ErrLocal)
	mustBeOver(t, h)
}

// TestPasswordLoginTruncated cuts every frame of the server at every byte.
func TestPasswordLoginTruncated(t *testing.T) {
	steps := []string{"challenge", "auth_ok", "activation challenge", "activation grant"}
	whole := recordPasswordLogin(t)
	for i, in := range whole {
		read := []func([]byte) error{
			func(b []byte) error { _, err := frame.ReadChallenge(b); return err },
			func(b []byte) error { _, err := frame.ReadAuthOK(b); return err },
			func(b []byte) error { _, err := frame.ReadActivationChallenge(b); return err },
			func(b []byte) error { _, err := frame.ReadActivationGrant(b); return err },
		}[i]
		if err := read(in); err != nil {
			t.Fatalf("%s: %v", steps[i], err)
		}
		for cut := range len(in) {
			if err := read(in[:cut]); !errors.Is(err, fault.ErrLayout) {
				t.Fatalf("%s cut at %d of %d: %v", steps[i], cut, len(in), err)
			}
		}
		if err := read(append(slices.Clone(in), 0xc0)); !errors.Is(err, fault.ErrLayout) {
			t.Errorf("%s with one byte more: %v", steps[i], err)
		}
	}
}

// recordPasswordLogin returns the four frames of the server.
func recordPasswordLogin(t *testing.T) [][]byte {
	t.Helper()
	s := newServer(t)
	h, err := login.NewPassword(s.passwordConfig())
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Start()
	if err != nil {
		t.Fatal(err)
	}
	var frames [][]byte
	next := func(in []byte) {
		frames = append(frames, in)
		if out, err = h.Next(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	next(s.onAuthInit(out))
	next(s.onProof(out))
	next(s.activationChallenge())
	next(s.onConfirm(out))
	return frames
}

// TestLoginOverAStream sends the frames of a login through length prefixes.
func TestLoginOverAStream(t *testing.T) {
	var stream bytes.Buffer
	frames := recordPasswordLogin(t)
	for _, payload := range frames {
		wire, err := frame.Append(nil, payload, frame.MaxAfterLogin)
		if err != nil {
			t.Fatal(err)
		}
		if binary.BigEndian.Uint32(wire) != uint32(len(payload)) {
			t.Fatalf("prefix % x of %d bytes", wire[:4], len(payload))
		}
		stream.Write(wire)
	}
	stream.Write(frame.AppendClose(nil))
	for i, payload := range frames {
		got, err := frame.Read(&stream, frame.MaxAfterLogin)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
	if _, err := frame.Read(&stream, frame.MaxAfterLogin); !errors.Is(err, fault.ErrClosed) {
		t.Fatalf("the close: %v", err)
	}
}
