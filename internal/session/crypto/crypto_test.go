package crypto

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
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
	// Every way a program can hold a secret where fmt may not call its methods.
	type nested struct {
		value   holder
		pointer *holder
		list    []holder
		array   [1]Secret
		table   map[string]holder
		any     any
		secret  *Secret
	}
	s := NewSecret(raw)
	h := holder{"h", s, s}
	n := nested{h, &h, []holder{h}, [1]Secret{s}, map[string]holder{"k": h}, h, &s}
	values := []any{s, &s, []Secret{s}, map[string]Secret{"k": s}, h, &h, n, &n, []*nested{&n}, struct{ any }{&n}}
	forms := []string{string(raw), hex.EncodeToString(raw), strings.ToUpper(hex.EncodeToString(raw)), strings.Trim(fmt.Sprint(raw), "[]")}
	for _, number := range []string{"%#x", "%#o", "%b", "%o"} {
		text := fmt.Sprintf(number, raw)
		forms = append(forms, strings.Trim(text, "[]"))
	}
	var formats []string
	for verb := '!'; verb <= '~'; verb++ {
		if strings.ContainsRune("%*.[+-#0123456789", verb) {
			continue
		}
		for _, flags := range []string{"", "+", "#", "+#", " ", "-040", ".3"} {
			formats = append(formats, "%"+flags+string(verb))
		}
	}
	for _, value := range values {
		for _, format := range formats {
			text := fmt.Sprintf(format, value)
			for _, form := range forms {
				if strings.Contains(text, form) {
					t.Errorf("%s of %T shows the secret: %s", format, value, text)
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

// TestVerifyStrictRefusesAWeakNonce signs with an honest key and the nonce 0:
// R is the neutral point, S is the challenge times the private scalar. The
// equation holds, so only the check of R refuses it.
func TestVerifyStrictRefusesAWeakNonce(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	message := []byte("message")
	littleEndian := func(b []byte) *big.Int {
		b = bytes.Clone(b)
		slices.Reverse(b)
		return new(big.Int).SetBytes(b)
	}
	order, _ := new(big.Int).SetString("7237005577332262213973186563042994240857116359379907606001950938285454250989", 10)

	digest := sha512.Sum512(private.Seed())
	digest[0] &= 0xf8
	digest[31] = digest[31]&0x7f | 0x40
	signature := [64]byte{0x01}
	challenge := sha512.Sum512(slices.Concat(signature[:32], private[32:], message))
	s := new(big.Int).Mul(littleEndian(challenge[:]), littleEndian(digest[:32]))
	s.Mod(s, order).FillBytes(signature[32:])
	slices.Reverse(signature[32:])

	if !ed25519.Verify(ed25519.PublicKey(private[32:]), message, signature[:]) {
		t.Fatal("the signature of this test is not one the standard library accepts")
	}
	if VerifyStrict([32]byte(private[32:]), message, signature) {
		t.Error("a signature with a neutral nonce point is accepted")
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
