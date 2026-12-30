package session_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

const (
	testNow      = uint64(1_700_000_000_000_000_000)
	testSecond   = uint64(1_000_000_000)
	testAccount  = "alice"
	testPassword = "correct horse battery"
)

func fixedClock() time.Time { return time.Unix(0, int64(testNow)) }

// fill returns 32 equal bytes.
func fill(b byte) [32]byte { return [32]byte(bytes.Repeat([]byte{b}, 32)) }

func secret(b byte) crypto.Secret {
	raw := fill(b)
	return crypto.NewSecret(raw[:])
}

func privateKey(seed byte) ed25519.PrivateKey {
	raw := fill(seed)
	return ed25519.NewKeyFromSeed(raw[:])
}

func publicKey(private ed25519.PrivateKey) [32]byte { return [32]byte(private[32:]) }

func pack(t *testing.T, items ...any) []byte {
	t.Helper()
	out, err := msgpack.Encode(items)
	if err != nil {
		t.Fatalf("encode a server frame: %v", err)
	}
	return out
}

// unpack reads a client frame with the canonical decoder.
func unpack(t *testing.T, in []byte) []any {
	t.Helper()
	v, err := msgpack.Decode(in)
	if err != nil {
		t.Fatalf("the client sent a frame that is not canonical: %v", err)
	}
	items, ok := v.([]any)
	if !ok {
		t.Fatalf("the client sent %T, not an array", v)
	}
	return items
}

func bytes32(t *testing.T, v any) [32]byte {
	t.Helper()
	b, ok := v.([]byte)
	if !ok || len(b) != 32 {
		t.Fatalf("want 32 bytes, got %T of %d", v, len(b))
	}
	return [32]byte(b)
}

// server plays the server's side of every exchange. Its frames are built from
// plain values, not with the readers under test.
type server struct {
	t       *testing.T
	key     ed25519.PrivateKey
	binding identity.Binding
	version uint64
	kdf     crypto.KDFParams
	// previous signs a rotation until untilNS, if it is set.
	previous ed25519.PrivateKey
	untilNS  uint64
	// authority is what the listener answers to in a key login.
	authority string
	// expiresNS ends every challenge.
	expiresNS uint64
	// alter changes a frame after it was signed. The key is the step.
	alter map[string]func(items []any) []any

	clientNonce [32]byte
	challenge   frame.Challenge
	message     []byte
	keys        *crypto.PasswordKeys
	sessionID   [32]byte
	activation  frame.ActivationChallenge

	hello        frame.KeyHello
	keyChallenge frame.KeyChallenge
	keyHash      [32]byte
	credential   [32]byte

	grant     frame.Grant
	proveMAC  crypto.Secret
	proveKey  [32]byte
	reconnect frame.ReconnectChallenge
}

// tlsBinding is a binding as TLS would give it, with a made up exporter.
func tlsBinding(listener string, transport identity.Transport, exporter byte) identity.Binding {
	return identity.Binding{Listener: listener, Transport: transport, Mode: identity.TLSExporter, Exporter: secret(exporter)}
}

func plainTCP(t *testing.T) identity.Binding {
	t.Helper()
	binding, err := identity.PlainTCP(netip.MustParseAddr("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

// sent sends a request and returns a copy of what was written.
func sent(session *login.Session, id uint32, body []byte) ([]byte, error) {
	var payload []byte
	err := session.Send(id, body, func(p []byte) error {
		payload = bytes.Clone(p)
		return nil
	})
	return payload, err
}

func newServer(t *testing.T) *server {
	t.Helper()
	return &server{
		t: t, key: privateKey(0x41), binding: tlsBinding("tcp", identity.TCP, 0x5a), version: 7,
		kdf:       crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version},
		authority: "db.example:7331", expiresNS: testNow + 15*testSecond,
		credential: publicKey(privateKey(0x42)),
		alter:      map[string]func([]any) []any{},
	}
}

func (s *server) pin() *identity.Pin {
	pin := identity.PinOf(publicKey(s.key))
	return &pin
}

// send applies the change of a step and encodes.
func (s *server) send(step string, items ...any) []byte {
	if change := s.alter[step]; change != nil {
		items = change(items)
	}
	return pack(s.t, items...)
}

func (s *server) sign(key ed25519.PrivateKey, message []byte) []byte {
	return ed25519.Sign(key, message)
}

// rotation returns the chain from the previous key, or nil.
func (s *server) rotation() *frame.Rotation {
	if s.previous == nil {
		return nil
	}
	previous := publicKey(s.previous)
	r := &frame.Rotation{PreviousKey: previous, UntilNS: s.untilNS}
	copy(r.Proof[:], s.sign(s.previous, identity.RotationTranscript(previous, publicKey(s.key), s.untilNS)))
	return r
}

func (s *server) rotationBytes() []byte {
	r := s.rotation()
	if r == nil {
		return []byte{}
	}
	return pack(s.t, r.PreviousKey[:], r.UntilNS, r.Proof[:])
}

var testSalt = [crypto.SaltBytes]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

// accountKeys are derived once: Argon2id is slow on purpose.
var accountKeys = sync.OnceValues(func() (*crypto.PasswordKeys, error) {
	params := crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version}
	return crypto.DeriveKeys(context.Background(), crypto.NewSecret([]byte(testPassword)), testSalt, params)
})

// onAuthInit answers the first frame of a password login.
func (s *server) onAuthInit(in []byte) []byte {
	items := unpack(s.t, in)
	if len(items) != 4 || items[0] != testAccount || items[2] != uint64(s.binding.Mode) || items[3] != uint64(2) {
		s.t.Fatalf("auth_init: %v", items)
	}
	s.clientNonce = bytes32(s.t, items[1])
	s.challenge = frame.Challenge{Salt: testSalt, KDF: s.kdf, ServerNonce: fill(0x21), ServerKey: publicKey(s.key)}
	signature := s.sign(s.key, identity.ChallengeTranscript(s.challenge, s.clientNonce, s.binding))
	return s.send("challenge", testSalt[:], uint64(s.kdf.MemoryKB), uint64(s.kdf.Time), uint64(s.kdf.Parallelism),
		uint64(s.kdf.Version), s.challenge.ServerNonce[:], s.challenge.ServerKey[:], signature, s.rotationBytes())
}

// onProof checks the password and answers with auth_ok.
func (s *server) onProof(in []byte) []byte {
	proof := bytes32(s.t, unpack(s.t, in)[0])
	keys, err := accountKeys()
	if err != nil {
		s.t.Fatal(err)
	}
	s.keys = keys
	s.message = identity.AuthMessage(testAccount, s.challenge, s.clientNonce, s.binding, 2)
	if proof != keys.Proof(s.message) {
		s.t.Fatal("the proof of the password is wrong")
	}
	s.sessionID = fill(0x63)
	ok := frame.AuthOK{ServerKey: publicKey(s.key), SessionID: s.sessionID, ExpiresAtNS: testNow + 3600*testSecond}
	transcript := identity.FinalTranscript(ok, s.message, s.binding)
	mac := crypto.HMAC(keys.Server.Bytes(), s.message)
	var hint any
	if r := s.rotation(); r != nil {
		hint = []any{r.PreviousKey[:], s.sign(s.previous, transcript), r.UntilNS, r.Proof[:]}
	}
	return s.send("auth_ok", mac[:], ok.ServerKey[:], s.sign(s.key, transcript), s.sessionID[:], ok.ExpiresAtNS,
		[]byte{}, uint64(0), uint64(5), hint, true, []any{})
}

func (s *server) activationChallenge() []byte {
	s.activation = frame.ActivationChallenge{Challenge: fill(0x72), ExpiresAtNS: s.expiresNS, SessionID: s.sessionID}
	return s.send("activation", uint64(0x20), s.activation.Challenge[:], s.activation.ExpiresAtNS, s.activation.SessionID[:])
}

func (s *server) onConfirm(in []byte) []byte {
	items := unpack(s.t, in)
	if len(items) != 3 || items[0] != uint64(0x21) || bytes32(s.t, items[1]) != s.activation.Challenge {
		s.t.Fatalf("activation confirm: %v", items)
	}
	key, err := login.ActivationKey(s.keys.Client, s.message)
	if err != nil {
		s.t.Fatal(err)
	}
	if bytes32(s.t, items[2]) != crypto.HMAC(key.Bytes(), login.ActivationTranscript(s.activation, frame.Origin{}, s.binding)) {
		s.t.Fatal("the activation MAC is wrong")
	}
	s.proveMAC = key
	s.openGrant(1)
	return s.send("activation grant", append([]any{uint64(0x22)}, s.grantItems()...)...)
}

// openGrant makes the secrets of a generation.
func (s *server) openGrant(generation uint64) {
	s.grant = frame.Grant{
		Identity: secret(0x64), Handle: secret(0x80 + byte(generation)), Generation: generation,
		GenerationNonce: secret(0x90 + byte(generation)), ConnectionNonce: secret(0xa0 + byte(generation)),
		ExpiresAtNS: testNow + 8*3600*testSecond, QueryVersions: frame.QueryVersions{Min: 2, Max: 7, Announced: true},
	}
}

func (s *server) grantItems() []any {
	incarnation := bytes.Repeat([]byte{0xab}, 16)
	g := s.grant
	return []any{
		g.Identity.Bytes(), g.Handle.Bytes(), g.Generation, g.GenerationNonce.Bytes(), g.ConnectionNonce.Bytes(),
		g.ExpiresAtNS, []any{uint64(g.QueryVersions.Min), uint64(g.QueryVersions.Max)},
		[]any{msgpack.Map{
			{Key: uint64(0), Value: "default"}, {Key: uint64(1), Value: "main"}, {Key: uint64(2), Value: incarnation},
			{Key: uint64(3), Value: uint64(1)}, {Key: uint64(4), Value: true},
			{Key: uint64(5), Value: []any{[]any{uint64(1), "id"}}},
		}},
	}
}

// onHello answers the first frame of a key login.
func (s *server) onHello(in []byte) []byte {
	items := unpack(s.t, in)
	if len(items) != 8 || items[0] != uint64(0x10) || items[3] != uint64(1) || items[5] != login.Audience || items[7] != s.authority {
		s.t.Fatalf("key login hello: %v", items)
	}
	s.hello = frame.KeyHello{
		Account: items[1].(string), KeyID: items[2].(string), ClientNonce: bytes32(s.t, items[4]), Audience: login.Audience,
		SessionKey: bytes32(s.t, items[6]), Authority: s.authority,
	}
	c := frame.KeyChallenge{
		ConnectionNonce: fill(0x51), ServerNonce: fill(0x21), ChallengeID: [16]byte(bytes.Repeat([]byte{0x22}, 16)),
		ExpiresAtNS: s.expiresNS, ServerKey: publicKey(s.key), ServerVersion: s.version,
	}
	transcript := login.KeyChallengeTranscript(login.KeyHelloTranscript(s.hello, c, frame.Origin{}, s.binding), c)
	s.keyChallenge, s.keyHash = c, crypto.SHA256(transcript)
	var rotation any
	if s.previous != nil {
		rotation = s.rotationBytes()
	}
	return s.send("key challenge", uint64(0x11), c.ConnectionNonce[:], c.ServerNonce[:], c.ChallengeID[:], c.ExpiresAtNS,
		c.ServerKey[:], c.ServerVersion, rotation, s.sign(s.key, transcript))
}

func (s *server) onKeyProofs(in []byte) []byte {
	items := unpack(s.t, in)
	holder := items[3].([]byte)
	if len(items) != 6 || items[0] != uint64(0x12) || !bytes.Equal(items[1].([]byte), s.keyChallenge.ChallengeID[:]) ||
		!ed25519.Verify(s.credential[:], login.CredentialTranscript(s.keyHash), items[2].([]byte)) ||
		holder[0] != 1 || !ed25519.Verify(s.hello.SessionKey[:], login.SessionKeyTranscript(s.keyHash), holder[1:]) ||
		bytes32(s.t, items[4]) != s.keyChallenge.ServerKey || bytes32(s.t, items[5]) != s.keyHash {
		s.t.Fatal("the proofs of the key login are wrong")
	}
	s.proveKey = s.hello.SessionKey
	s.openGrant(1)
	receipt := s.sign(s.key, login.ReceiptTranscript(s.keyHash, s.grant))
	return s.send("key grant", append([]any{
		uint64(0x13), s.hello.Account, s.hello.KeyID, s.hello.SessionKey[:], login.Audience, s.keyChallenge.ServerKey[:],
		s.version, s.keyHash[:], receipt,
	}, s.grantItems()...)...)
}

// onReconnect answers the first frame of a reconnect on the channel binding.
func (s *server) onReconnect(in []byte) []byte {
	items := unpack(s.t, in)
	if len(items) != 10 || items[0] != uint64(0x30) || !bytes.Equal(items[1].([]byte), s.grant.Handle.Bytes()) ||
		items[3] != login.Audience || items[4] != nil || items[5] != s.binding.Listener ||
		items[6] != uint64(s.binding.Transport) || items[7] != uint64(s.binding.Mode) ||
		!bytes.Equal(items[8].([]byte), s.binding.Exporter.Bytes()) {
		s.t.Fatal("the reconnect request is wrong")
	}
	s.reconnect = frame.ReconnectChallenge{
		HandleDigest: login.HandleDigest(s.grant.Handle), Generation: s.grant.Generation, GenerationNonce: s.grant.GenerationNonce,
		ClientNonce: bytes32(s.t, items[2]), ServerNonce: fill(0x34), NewConnectionNonce: secret(0xa0 + byte(s.grant.Generation+1)),
		Audience: login.Audience, Listener: s.binding.Listener, Transport: uint8(s.binding.Transport), Mode: uint8(s.binding.Mode),
		Exporter: s.binding.Exporter, ServerKey: publicKey(s.key), ServerVersion: s.version, ExpiresAtNS: s.expiresNS,
	}
	return s.signReconnect(nil)
}

// signReconnect signs the challenge after change was applied to it.
func (s *server) signReconnect(change func(*frame.ReconnectChallenge)) []byte {
	c := s.reconnect
	if change != nil {
		change(&c)
	}
	var origin any
	if c.Origin.Set {
		origin = c.Origin.Text
	}
	signature := s.sign(s.key, login.ReconnectTranscript(c))
	return s.send("reconnect challenge", uint64(0x31), c.HandleDigest[:], c.Generation, c.GenerationNonce.Bytes(),
		c.ClientNonce[:], c.ServerNonce[:], c.NewConnectionNonce.Bytes(), c.Audience, origin, c.Listener,
		uint64(c.Transport), uint64(c.Mode), c.Exporter.Bytes(), c.ServerKey[:], c.ServerVersion, c.ExpiresAtNS, signature)
}

func (s *server) onReconnectProof(in []byte) []byte {
	items := unpack(s.t, in)
	if len(items) != 2 || items[0] != uint64(0x32) {
		s.t.Fatalf("reconnect proof: %v", items)
	}
	s.checkHolder(login.ReconnectProofTranscript(login.ReconnectTranscript(s.reconnect)), items[1].([]byte))
	s.openGrant(s.grant.Generation + 1)
	return s.send("reconnect grant", append([]any{uint64(0x33)}, s.grantItems()...)...)
}

func (s *server) checkHolder(transcript, proof []byte) {
	s.t.Helper()
	if s.proveMAC.Len() > 0 {
		mac := crypto.HMAC(s.proveMAC.Bytes(), transcript)
		if !bytes.Equal(proof, append([]byte{2}, mac[:]...)) {
			s.t.Fatal("the MAC of the session is wrong")
		}
		return
	}
	if len(proof) != 65 || proof[0] != 1 || !ed25519.Verify(s.proveKey[:], transcript, proof[1:]) {
		s.t.Fatal("the signature of the session is wrong")
	}
}

// onRequest checks a signed request and returns its number, id and body.
func (s *server) onRequest(in []byte) (sequence uint64, id uint32, body []byte) {
	s.t.Helper()
	outer := unpack(s.t, in)
	if len(outer) != 3 || outer[0] != uint64(4) {
		s.t.Fatalf("request: %d elements", len(outer))
	}
	envelope := outer[1].([]byte)
	items := unpack(s.t, envelope)
	if len(items) != 7 || bytes32(s.t, items[0]) != login.HandleDigest(s.grant.Handle) || items[1] != s.grant.Generation ||
		!bytes.Equal(items[2].([]byte), s.grant.ConnectionNonce.Bytes()) || !bytes.Equal(items[3].([]byte), s.grant.GenerationNonce.Bytes()) {
		s.t.Fatal("the request names another session")
	}
	sequence, id, body = items[4].(uint64), uint32(items[5].(uint64)), items[6].([]byte)
	header := frame.RequestHeader{
		HandleDigest: login.HandleDigest(s.grant.Handle), Generation: s.grant.Generation,
		ConnectionNonce: s.grant.ConnectionNonce, GenerationNonce: s.grant.GenerationNonce, Sequence: sequence, ID: frame.ID(id),
	}
	s.checkHolder(login.RequestTranscript(header, envelope), outer[2].([]byte))
	return sequence, id, body
}

// flip returns a change of one element: a bit of a binary value, or a number plus one.
func flip(index int) func([]any) []any {
	return func(items []any) []any {
		items = slices.Clone(items)
		switch v := items[index].(type) {
		case []byte:
			v = slices.Clone(v)
			v[len(v)/2] ^= 0x01
			items[index] = v
		case uint64:
			items[index] = v + 1
		case string:
			items[index] = v + "x"
		default:
			panic("the element can not be changed")
		}
		return items
	}
}

// wantFault checks the kind and code of an error, and that errors.As finds it.
func wantFault(t *testing.T, err error, target error) *fault.Error {
	t.Helper()
	var f *fault.Error
	if !errors.As(err, &f) || !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
	return f
}
