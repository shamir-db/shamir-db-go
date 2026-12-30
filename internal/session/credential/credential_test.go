package credential

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

func repeat(b byte, n int) []byte { return bytes.Repeat([]byte{b}, n) }

func changeConfig() PasswordChangeConfig {
	binding := identity.Binding{
		Listener: "tcp", Transport: identity.TCP, Mode: identity.TLSExporter, Exporter: crypto.NewSecret(repeat(5, 32)),
	}
	return PasswordChangeConfig{
		Account: "Alice", Session: crypto.NewSecret(repeat(1, 32)), Binding: binding,
		Old: crypto.NewSecret([]byte("old password")), New: crypto.NewSecret([]byte("a new password")), Keys: KeepKeys,
		Random: bytes.NewReader(append(repeat(2, 32), repeat(6, 16)...)),
	}
}

func fastKDF() crypto.KDFParams {
	return crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version}
}

// TestPasswordChangeMessage uses the values of changepw_message.toml of the
// server, which is not among the JSON vectors.
func TestPasswordChangeMessage(t *testing.T) {
	p, err := NewPasswordChange(changeConfig())
	if err != nil {
		t.Fatal(err)
	}
	got := p.message([16]byte(repeat(4, 16)), PasswordChallenge{
		ServerNonce: repeat(3, 32), KDF: crypto.KDFParams{MemoryKB: 131072, Time: 4, Parallelism: 1, Version: 19},
	})
	want := hex.EncodeToString([]byte("SHAMIR-CHGPW-v1")) + "0005" + hex.EncodeToString([]byte("alice")) +
		hex.EncodeToString(repeat(1, 32)) + hex.EncodeToString(repeat(2, 32)) + hex.EncodeToString(repeat(3, 32)) +
		hex.EncodeToString(repeat(4, 16)) + "00020000" + "00000004" + "00000001" + "13" + "0101" + hex.EncodeToString(repeat(5, 32))
	if hex.EncodeToString(got) != want {
		t.Errorf("got %x\nwant %s", got, want)
	}
}

func TestPasswordChange(t *testing.T) {
	ctx := context.Background()
	for keys, number := range map[ActiveKeys]uint64{KeepKeys: 0, RevokeKeys: 1} {
		c := changeConfig()
		c.Keys = keys
		p, err := NewPasswordChange(c)
		if err != nil {
			t.Fatal(err)
		}
		begin, err := p.Begin()
		if want := append([]byte{0x81, 0x09, 0x81, 0x00, 0xc4, 0x20}, repeat(2, 32)...); err != nil || !bytes.Equal(begin, want) {
			t.Errorf("the first request: % x, %v", begin, err)
		}
		salt := repeat(4, 16)
		challenge := PasswordChallenge{ServerNonce: repeat(3, 32), Salt: salt, KDF: fastKDF()}
		message := p.message([16]byte(salt), challenge)
		body, err := p.Answer(ctx, challenge)
		if err != nil {
			t.Fatal(err)
		}

		old, err := crypto.DeriveKeys(ctx, crypto.NewSecret([]byte("old password")), [16]byte(salt), fastKDF())
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := crypto.DeriveKeys(ctx, crypto.NewSecret([]byte("a new password")), [16]byte(repeat(6, 16)), fastKDF())
		if err != nil {
			t.Fatal(err)
		}
		proof := old.Proof(message)
		want, err := msgpack.Encode(msgpack.Map{{Key: uint64(10), Value: msgpack.Map{
			{Key: uint64(0), Value: proof[:]}, {Key: uint64(1), Value: repeat(6, 16)}, {Key: uint64(2), Value: fresh.Stored.Bytes()},
			{Key: uint64(3), Value: fresh.Server.Bytes()}, {Key: uint64(4), Value: number},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, want) {
			t.Errorf("the second request:\n got %x\nwant %x", body, want)
		}
		if p.old.Len() != 0 || p.new.Len() != 0 || p.session.Len() != 0 {
			t.Error("the passwords outlive the answer")
		}
		if c.Old.Len() == 0 || c.New.Len() == 0 {
			t.Error("the caller's passwords were wiped")
		}
		if _, err := p.Answer(ctx, challenge); !errors.Is(err, fault.ErrWrongState) {
			t.Errorf("a second answer: %v", err)
		}
	}
}

func TestPasswordChangeRefusals(t *testing.T) {
	input := map[string]func(*PasswordChangeConfig){
		"no account":         func(c *PasswordChangeConfig) { c.Account = "" },
		"no session":         func(c *PasswordChangeConfig) { c.Session = crypto.Secret{} },
		"no channel":         func(c *PasswordChangeConfig) { c.Binding = identity.Binding{} },
		"no old password":    func(c *PasswordChangeConfig) { c.Old = crypto.Secret{} },
		"short new password": func(c *PasswordChangeConfig) { c.New = crypto.NewSecret([]byte("short")) },
		"no choice":          func(c *PasswordChangeConfig) { c.Keys = 0 },
		"unknown choice":     func(c *PasswordChangeConfig) { c.Keys = 3 },
		"no randomness":      func(c *PasswordChangeConfig) { c.Random = bytes.NewReader(nil) },
	}
	for name, change := range input {
		c := changeConfig()
		change(&c)
		if _, err := NewPasswordChange(c); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v", name, err)
		}
	}

	good := PasswordChallenge{ServerNonce: repeat(3, 32), Salt: repeat(4, 16), KDF: fastKDF()}
	hostile := map[string]struct {
		change func(*PasswordChallenge)
		want   error
	}{
		"short nonce": {func(c *PasswordChallenge) { c.ServerNonce = c.ServerNonce[:31] }, fault.ErrLayout},
		"zero nonce":  {func(c *PasswordChallenge) { c.ServerNonce = make([]byte, 32) }, fault.ErrLayout},
		"long salt":   {func(c *PasswordChallenge) { c.Salt = repeat(4, 17) }, fault.ErrLayout},
		"much memory": {func(c *PasswordChallenge) { c.KDF.MemoryKB = crypto.MaxMemoryKB + 1 }, fault.ErrKDFRejected},
		"one pass":    {func(c *PasswordChallenge) { c.KDF.Time = 1 }, fault.ErrKDFRejected},
	}
	for name, h := range hostile {
		p, err := NewPasswordChange(changeConfig())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Answer(context.Background(), good); !errors.Is(err, fault.ErrWrongState) {
			t.Errorf("%s: an answer before the beginning: %v", name, err)
		}
		if _, err := p.Begin(); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Begin(); !errors.Is(err, fault.ErrWrongState) {
			t.Errorf("%s: a second beginning: %v", name, err)
		}
		c := good
		h.change(&c)
		if _, err := p.Answer(context.Background(), c); !errors.Is(err, h.want) {
			t.Errorf("%s: %v", name, err)
		}
		if p.old.Len() != 0 || p.new.Len() != 0 {
			t.Errorf("%s: the passwords outlive the failure", name)
		}
	}
}

func TestEnrollment(t *testing.T) {
	ctx := context.Background()
	key, err := NewEd25519(repeat(7, 32))
	if err != nil {
		t.Fatal(err)
	}
	public := key.PublicKey()
	enrollment := func(e Enrollment, err error) Enrollment {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := enrollment(OwnEnrollment("Alice", identity.Pin{1}))
	c := EnrollmentChallenge{ID: "ch-1", Nonce: repeat(0x21, 32), ExpiresAtNS: 9}

	own, err := e.Transcript(public, c)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Enrollment, *EnrollmentChallenge){
		"server":    func(e *Enrollment, _ *EnrollmentChallenge) { *e = enrollment(OwnEnrollment("alice", identity.Pin{2})) },
		"account":   func(e *Enrollment, _ *EnrollmentChallenge) { *e = enrollment(EnrollmentFor("bob", identity.Pin{1})) },
		"challenge": func(_ *Enrollment, c *EnrollmentChallenge) { c.ID = "ch-2" },
		"nonce":     func(_ *Enrollment, c *EnrollmentChallenge) { c.Nonce = repeat(0x22, 32) },
		"end":       func(_ *Enrollment, c *EnrollmentChallenge) { c.ExpiresAtNS = 10 },
	} {
		e, c := e, c
		change(&e, &c)
		if other, err := e.Transcript(public, c); err != nil || bytes.Equal(other, own) {
			t.Errorf("%s is not signed: %v", name, err)
		}
	}
	for _, length := range []int{0, 31, 33, 72} {
		c := c
		c.Nonce = repeat(0x21, length)
		if _, err := e.Add(ctx, key, c); !errors.Is(err, fault.ErrLayout) {
			t.Errorf("a nonce of %d bytes: %v", length, err)
		}
	}
	if _, err := e.Add(ctx, nil, c); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("no key: %v", err)
	}
	// An empty name never falls back to the account of the session.
	for _, name := range []string{"", " ", "\u3000"} {
		if _, err := EnrollmentFor(name, identity.Pin{1}); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("another user %q: %v", name, err)
		}
		if _, err := OwnEnrollment(name, identity.Pin{1}); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("own account %q: %v", name, err)
		}
	}
	if _, err := (Enrollment{}).Add(ctx, key, c); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("no account: %v", err)
	}
	if _, err := (Enrollment{}).Begin(public, "label"); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("no account: %v", err)
	}

	body, err := e.Add(ctx, key, c)
	if err != nil {
		t.Fatal(err)
	}
	want, err := frame.AddKey(nil, "ch-1", public, [64]byte(ed25519.Sign(ed25519.NewKeyFromSeed(repeat(7, 32)), own)))
	if err != nil || !bytes.Equal(body, want) {
		t.Errorf("got %x, want %x, %v", body, want, err)
	}
}

// TestEnrollmentBodies uses four rows of numeric_vectors.json.
func TestEnrollmentBodies(t *testing.T) {
	var public [32]byte
	var signature [64]byte
	for i := range signature {
		signature[i] = byte(i + 1)
		if i < len(public) {
			public[i] = byte(i + 1)
		}
	}
	keyHex, signatureHex := hex.EncodeToString(public[:]), hex.EncodeToString(signature[:])
	begin := func(e Enrollment, err error) func() ([]byte, error) {
		return func() ([]byte, error) {
			if err != nil {
				return nil, err
			}
			return e.Begin(public, "lab")
		}
	}
	carol := "carol"
	rows := []struct {
		name string
		body func() ([]byte, error)
		want string
	}{
		{"begin-self", begin(OwnEnrollment("alice", identity.Pin{})), "811d8400c0010002c420" + keyHex + "03a36c6162"},
		{"begin-user", begin(EnrollmentFor("Bob", identity.Pin{})), "811d8400a3626f62010002c420" + keyHex + "03a36c6162"},
		{"add-self", func() ([]byte, error) { return frame.AddKey(nil, "ch-1", public, signature) }, "811e8400c001a463682d3102c420" + keyHex + "03c440" + signatureHex},
		{"add-user", func() ([]byte, error) { return frame.AddKey(&carol, "ch-1", public, signature) }, "811e8400a56361726f6c01a463682d3102c420" + keyHex + "03c440" + signatureHex},
	}
	for _, row := range rows {
		if got, err := row.body(); err != nil || hex.EncodeToString(got) != row.want {
			t.Errorf("%s: got %x, %v, want %s", row.name, got, err, row.want)
		}
	}
}

func TestLoginKey(t *testing.T) {
	for _, length := range []int{0, 31, 33, 64} {
		if _, err := NewEd25519(make([]byte, length)); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("a seed of %d bytes: %v", length, err)
		}
	}
	seed := repeat(7, 32)
	key, err := NewEd25519(seed)
	if err != nil || !bytes.Equal(seed, repeat(7, 32)) {
		t.Fatalf("the seed changed: %v", err)
	}
	message := []byte("message")
	signature, err := Sign(context.Background(), key, message)
	if err != nil || !crypto.VerifyStrict(key.PublicKey(), message, signature) {
		t.Errorf("a signature: %v", err)
	}
	key.Wipe()
	if _, err := Sign(context.Background(), key, message); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a wiped key: %v", err)
	}
	one, err1 := GenerateEd25519(nil)
	two, err2 := GenerateEd25519(nil)
	if err1 != nil || err2 != nil || one.PublicKey() == two.PublicKey() {
		t.Errorf("generated keys: %v, %v", err1, err2)
	}
}

func TestHolder(t *testing.T) {
	transcript := []byte("transcript")
	holder, public, err := NewSessionKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := holder.Prove(transcript)
	if err != nil || len(proof) != 65 || proof[0] != 1 || !crypto.VerifyStrict(public, transcript, [64]byte(proof[1:])) {
		t.Errorf("an Ed25519 proof: % x, %v", proof, err)
	}
	mac := NewMACHolder(crypto.NewSecret(repeat(9, 32)))
	want := crypto.HMAC(repeat(9, 32), transcript)
	if proof, err := mac.Prove(transcript); err != nil || !bytes.Equal(proof, append([]byte{2}, want[:]...)) {
		t.Errorf("a MAC proof: % x, %v", proof, err)
	}
	for _, h := range []Holder{holder, mac, {}} {
		clone := h.Clone()
		h.Wipe()
		if _, err := h.Prove(transcript); !errors.Is(err, fault.ErrPrimaryLoginRequired) {
			t.Errorf("a wiped key proves: %v", err)
		}
		if _, err := clone.Prove(transcript); (err == nil) != (h.kind != 0) {
			t.Errorf("a clone: %v", err)
		}
	}
}

func TestCheckKeyID(t *testing.T) {
	for _, id := range []string{"k", "kid-1", "A_z-09", string(repeat('a', 64))} {
		if err := CheckKeyID(id); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
	for _, id := range []string{"", "a b", "ключ", "a.b", string(repeat('a', 65))} {
		if err := CheckKeyID(id); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%q: %v", id, err)
		}
	}
}

// lateContext ends after two looks: one before each derivation.
type lateContext struct {
	context.Context
	looks int
}

func (c *lateContext) Err() error {
	c.looks++
	if c.looks > 2 {
		return context.DeadlineExceeded
	}
	return nil
}

// TestNoPasswordChangeAfterTheDeadline lets the deadline pass during the second
// derivation: a change nobody waits for must not be sent.
func TestNoPasswordChangeAfterTheDeadline(t *testing.T) {
	p, err := NewPasswordChange(changeConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	ctx := &lateContext{Context: context.Background()}
	body, err := p.Answer(ctx, PasswordChallenge{ServerNonce: repeat(3, 32), Salt: repeat(4, 16), KDF: fastKDF()})
	if body != nil || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a change after the deadline: %d bytes, %v", len(body), err)
	}
	if ctx.looks != 3 || p.old.Len() != 0 || p.new.Len() != 0 {
		t.Errorf("the deadline did not pass during the derivation, or the passwords are left: %d looks", ctx.looks)
	}
}
