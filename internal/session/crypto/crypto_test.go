package crypto

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

func TestSecretDoesNotPrint(t *testing.T) {
	raw := []byte("0123456789abcdef")
	type holder struct {
		Name   string
		Public Secret
		hidden Secret
	}
	s := NewSecret(raw)
	values := []any{s, &s, []Secret{s}, map[string]Secret{"k": s}, holder{"h", s, s}, &holder{"h", s, s}}
	forms := []string{string(raw), hex.EncodeToString(raw), strings.ToUpper(hex.EncodeToString(raw)), strings.Trim(fmt.Sprint(raw), "[]")}
	for _, value := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%o", "%t"} {
			text := fmt.Sprintf(verb, value)
			for _, form := range forms {
				if strings.Contains(text, form) {
					t.Errorf("%s of %T shows the secret: %s", verb, value, text)
				}
			}
		}
		encoded, err := json.Marshal(value)
		if err != nil || bytes.Contains(encoded, raw) {
			t.Errorf("JSON of %T: %s, %v", value, encoded, err)
		}
	}
	if s.String() != redacted {
		t.Errorf("String: %s", s.String())
	}
}

func TestSecretOwnsAndWipesItsBytes(t *testing.T) {
	raw := []byte{1, 2, 3}
	s := NewSecret(raw)
	raw[0] = 9
	if !bytes.Equal(s.Bytes(), []byte{1, 2, 3}) {
		t.Error("the secret shares the caller's bytes")
	}
	shared, own, live := s, s.Clone(), s.Bytes()
	s.Wipe()
	if s.Len() != 0 || shared.Len() != 0 || !bytes.Equal(live, []byte{0, 0, 0}) {
		t.Errorf("after Wipe: %d, %d bytes, % x", s.Len(), shared.Len(), live)
	}
	if !bytes.Equal(own.Bytes(), []byte{1, 2, 3}) {
		t.Error("Wipe reached a clone")
	}
	s.Wipe()
	Secret{}.Wipe()
	if Secret.Bytes(Secret{}) != nil {
		t.Error("an empty secret has bytes")
	}
}

func TestVerifyStrictRefusesWeakKeys(t *testing.T) {
	message := []byte("any message")
	for i, y := range smallOrder {
		for _, sign := range []byte{0, 0x80} {
			key := y
			key[31] |= sign
			// With A of small order and S = 0 the equation can hold for R of small order.
			for _, r := range smallOrder {
				var signature [64]byte
				copy(signature[:], r[:])
				if VerifyStrict(key, message, signature) {
					t.Errorf("a signature under the weak key %d is accepted", i)
				}
			}
			if strictPoint(key) {
				t.Errorf("the weak key %d with sign %x is accepted", i, sign)
			}
		}
	}
	// 2^255-19 and more are second encodings of small numbers.
	for low := 0xed; low <= 0xff; low++ {
		var key [32]byte
		for i := range key {
			key[i] = 0xff
		}
		key[0], key[31] = byte(low), 0x7f
		if strictPoint(key) {
			t.Errorf("the second encoding %02x is accepted", low)
		}
	}
}

func TestVerifyStrictAcceptsAnHonestSignature(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	public, message := [32]byte(private[32:]), []byte("message")
	signature := [64]byte(ed25519.Sign(private, message))
	if !VerifyStrict(public, message, signature) {
		t.Fatal("an honest signature is refused")
	}
	if VerifyStrict(public, []byte("massage"), signature) {
		t.Error("the signature covers another message")
	}
	// S + L is a second form of the same signature.
	order, _ := hex.DecodeString("edd3f55c1a631258d69cf7a2def9de1400000000000000000000000000000010")
	carry := 0
	second := signature
	for i, l := range order {
		sum := int(second[32+i]) + int(l) + carry
		second[32+i], carry = byte(sum), sum>>8
	}
	if VerifyStrict(public, message, second) {
		t.Error("a signature with S above the order is accepted")
	}
}

func TestKDFBounds(t *testing.T) {
	good := KDFParams{MemoryKB: MinMemoryKB, Time: MinTime, Parallelism: MinParallelism, Version: Argon2Version}
	accepted := []KDFParams{
		good,
		{MemoryKB: MaxMemoryKB, Time: MaxTime, Parallelism: MaxParallelism, Version: Argon2Version},
	}
	for _, p := range accepted {
		if err := p.Check(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	refused := []func(*KDFParams){
		func(p *KDFParams) { p.MemoryKB-- },
		func(p *KDFParams) { p.MemoryKB = MaxMemoryKB + 1 },
		func(p *KDFParams) { p.MemoryKB = 1<<32 - 1 },
		func(p *KDFParams) { p.Time-- },
		func(p *KDFParams) { p.Time = MaxTime + 1 },
		func(p *KDFParams) { p.Parallelism = 0 },
		func(p *KDFParams) { p.Parallelism = MaxParallelism + 1 },
		func(p *KDFParams) { p.Parallelism = 257 },
		func(p *KDFParams) { p.Version = 0x10 },
	}
	for i, change := range refused {
		p := good
		change(&p)
		if _, err := DeriveKeys(context.Background(), NewSecret([]byte("x")), [SaltBytes]byte{}, p); !errors.Is(err, fault.ErrKDFRejected) {
			t.Errorf("case %d, %+v: %v", i, p, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DeriveKeys(ctx, NewSecret([]byte("x")), [SaltBytes]byte{}, good); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled derivation: %v", err)
	}
}

func TestRandom(t *testing.T) {
	out := make([]byte, 4)
	if err := Random(bytes.NewReader([]byte{0, 0, 0, 0, 1, 2, 3, 4}), out); err != nil || !bytes.Equal(out, []byte{1, 2, 3, 4}) {
		t.Errorf("one draw of zeros: % x, %v", out, err)
	}
	if err := Random(bytes.NewReader(make([]byte, 8)), out); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("only zeros: %v", err)
	}
	if err := Random(bytes.NewReader([]byte{1}), out); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a source that ends: %v", err)
	}
	if err := Random(nil, out); err != nil || Zero(out) {
		t.Errorf("crypto/rand: % x, %v", out, err)
	}
}

func TestTranscript(t *testing.T) {
	got := NewTranscript("T").Bytes([]byte{1, 2}).Text("a").U8(9).U64(1).
		OptionalText("b", true).OptionalText("lost", false).OptionalU32(5, true).OptionalU32(5, false).Finish()
	want := "54" + "000000020102" + "0000000161" + "09" + "0000000000000001" + "010000000162" + "00" + "0100000005" + "00"
	if hex.EncodeToString(got) != want {
		t.Errorf("got %x, want %s", got, want)
	}
}
