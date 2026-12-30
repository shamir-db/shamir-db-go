package session_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

const vectorFolder = "../../testdata/contract/crates/net/shamir-connect/test-vectors"

// vectorFiles names every file of the folder: how it is used, or why it does
// not concern a native client.
var vectorFiles = map[string]string{
	"argon2id_default.json":                "TestVectorPasswordKeys",
	"scram_flow_default.json":              "TestVectorPasswordKeys",
	"auth_message_default.json":            "TestVectorAuthMessage",
	"kdf_canonical_string_default.json":    "TestVectorKDFParams",
	"challenge_identity_v2.json":           "TestVectorChallengeIdentity",
	"challenge_layout_v2.json":             "TestVectorChallengeLayouts",
	"challenge_outer_layout_v2.json":       "TestVectorChallengeLayouts",
	"identity_sig_default.json":            "TestVectorFinalIdentity",
	"identity_rotation_signed_by_old.json": "TestVectorRotationEvent",
	"auth_key_enrollment_v1.json":          "TestVectorEnrollment",
	"auth_key_session_v1.json":             "TestVectorKeySession",
	"session_frames_v1.json":               "TestVectorSessionFrames",
	"numeric_session_envelopes.json":       "TestVectorEnvelopes",
	"auth_ok_base.msgpack":                 "TestVectorAuthOK",
	"auth_ok_hinted.msgpack":               "TestVectorAuthOK",
	"rest_request_proof_v1.json":           "TestVectorHandleDigest; the proof itself is for the REST listener",

	"fake_blob_default.json":           "not for a client: what the server answers about unknown accounts",
	"http_login_transcript_v1.json":    "not for a client: the login over HTTP was removed",
	"resumption_ticket_roundtrip.json": "not for a client: tickets were sealed for the server alone and are no longer issued",
}

func TestEveryVectorFileIsNamed(t *testing.T) {
	entries, err := os.ReadDir(filepath.FromSlash(vectorFolder))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, entry := range entries {
		found[entry.Name()] = true
		if vectorFiles[entry.Name()] == "" {
			t.Errorf("%s: no test names this vector file", entry.Name())
		}
	}
	for name := range vectorFiles {
		if !found[name] {
			t.Errorf("%s: the vector file is gone", name)
		}
	}
}

func readVector(t *testing.T, name string) []byte {
	t.Helper()
	if vectorFiles[name] == "" {
		t.Fatalf("%s is not in the list of vector files", name)
	}
	body, err := os.ReadFile(filepath.Join(filepath.FromSlash(vectorFolder), name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func loadVector(t *testing.T, name string, into any) {
	t.Helper()
	if err := json.Unmarshal(readVector(t, name), into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// hexBytes is a hexadecimal string of a vector.
type hexBytes []byte

func (h *hexBytes) UnmarshalJSON(raw []byte) error {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	b, err := hex.DecodeString(text)
	*h = b
	return err
}

// the fixed lengths panic on a vector of another length, which fails the test.
func (h hexBytes) b16() [16]byte         { return [16]byte(exact(h, 16)) }
func (h hexBytes) b32() [32]byte         { return [32]byte(exact(h, 32)) }
func (h hexBytes) b64() [64]byte         { return [64]byte(exact(h, 64)) }
func (h hexBytes) secret() crypto.Secret { return crypto.NewSecret(h) }

func exact(b []byte, n int) []byte {
	if len(b) != n {
		panic("a vector field has the wrong length")
	}
	return b
}

func same(t *testing.T, what string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Errorf("%s:\n got %x\nwant %x", what, got, want)
	}
}

type kdfVector struct {
	MemoryKB    uint32 `json:"memory_kb"`
	Time        uint32 `json:"time"`
	Parallelism uint32 `json:"parallelism"`
	Version     uint8  `json:"argon2_version"`
}

func (k kdfVector) params() crypto.KDFParams {
	return crypto.KDFParams{MemoryKB: k.MemoryKB, Time: k.Time, Parallelism: k.Parallelism, Version: k.Version}
}

func TestVectorPasswordKeys(t *testing.T) {
	var argon struct {
		Inputs struct {
			Password string    `json:"password"`
			Salt     hexBytes  `json:"salt_hex"`
			KDF      kdfVector `json:"kdf_params"`
		}
		Expected struct {
			Salted hexBytes `json:"salted_password_hex"`
		}
	}
	var scram struct {
		Inputs struct {
			Password    string    `json:"password"`
			Salt        hexBytes  `json:"salt_hex"`
			KDF         kdfVector `json:"kdf_params"`
			AuthMessage hexBytes  `json:"auth_message_hex"`
		}
		Expected struct {
			Salted      hexBytes `json:"salted_password_hex"`
			ClientKey   hexBytes `json:"client_key_hex"`
			ServerKey   hexBytes `json:"server_key_hex"`
			StoredKey   hexBytes `json:"stored_key_hex"`
			ClientProof hexBytes `json:"client_proof_hex"`
			ServerProof hexBytes `json:"server_signature_hex"`
		}
	}
	loadVector(t, "argon2id_default.json", &argon)
	loadVector(t, "scram_flow_default.json", &scram)
	if argon.Inputs.Password != scram.Inputs.Password || !bytes.Equal(argon.Inputs.Salt, scram.Inputs.Salt) || argon.Inputs.KDF != scram.Inputs.KDF {
		t.Fatal("the two vectors are no longer about the same password")
	}
	keys, err := crypto.DeriveKeys(context.Background(), crypto.NewSecret([]byte(argon.Inputs.Password)), argon.Inputs.Salt.b16(), argon.Inputs.KDF.params())
	if err != nil {
		t.Fatal(err)
	}
	// The Argon2id output does not leave DeriveKeys: compare what is made of it.
	fromSalted := crypto.HMAC(argon.Expected.Salted, []byte("Client Key"))
	same(t, "salted password", keys.Client.Bytes(), fromSalted[:])
	same(t, "salted password of both files", argon.Expected.Salted, scram.Expected.Salted)
	same(t, "client key", keys.Client.Bytes(), scram.Expected.ClientKey)
	same(t, "server key", keys.Server.Bytes(), scram.Expected.ServerKey)
	same(t, "stored key", keys.Stored.Bytes(), scram.Expected.StoredKey)
	proof := keys.Proof(scram.Inputs.AuthMessage)
	same(t, "client proof", proof[:], scram.Expected.ClientProof)
	if !keys.VerifyServer(scram.Inputs.AuthMessage, scram.Expected.ServerProof.b32()) {
		t.Error("the server's proof does not verify")
	}
	forged := scram.Expected.ServerProof.b32()
	forged[31] ^= 1
	if keys.VerifyServer(scram.Inputs.AuthMessage, forged) {
		t.Error("a forged proof of the server verifies")
	}
}

func TestVectorAuthMessage(t *testing.T) {
	var v struct {
		Inputs struct {
			Username    string    `json:"username"`
			ClientNonce hexBytes  `json:"client_nonce_hex"`
			ServerNonce hexBytes  `json:"server_nonce_hex"`
			Salt        hexBytes  `json:"salt_hex"`
			KDF         kdfVector `json:"kdf_params"`
			Transport   uint8     `json:"transport_kind"`
			Mode        uint8     `json:"binding_mode"`
			Exporter    hexBytes  `json:"tls_exporter_hex"`
			Version     uint8     `json:"supported_version"`
		}
		// auth_message_total_bytes of this file says 148 and is not read: the
		// bytes themselves, the TOML twin and the server's own test have 149.
		Expected struct {
			Message hexBytes `json:"auth_message_hex"`
		}
	}
	loadVector(t, "auth_message_default.json", &v)
	in := v.Inputs
	challenge := frame.Challenge{Salt: in.Salt.b16(), KDF: in.KDF.params(), ServerNonce: in.ServerNonce.b32()}
	binding := identity.Binding{Listener: "tcp", Transport: identity.Transport(in.Transport), Mode: identity.Mode(in.Mode), Exporter: in.Exporter.secret()}
	got := identity.AuthMessage(in.Username, challenge, in.ClientNonce.b32(), binding, in.Version)
	same(t, "auth_message", got, v.Expected.Message)
	if len(got) != 149 {
		t.Errorf("%d bytes, want 149", len(got))
	}
}

func TestVectorKDFParams(t *testing.T) {
	var v struct {
		Inputs   kdfVector
		Expected struct {
			Length int      `json:"total_bytes"`
			Bytes  hexBytes `json:"canonical_string_hex"`
		}
	}
	loadVector(t, "kdf_canonical_string_default.json", &v)
	got := v.Inputs.params().Append(nil)
	same(t, "parameters", got, v.Expected.Bytes)
	if len(got) != v.Expected.Length {
		t.Errorf("%d bytes, want %d", len(got), v.Expected.Length)
	}
}

func TestVectorChallengeIdentity(t *testing.T) {
	var v struct {
		Inputs struct {
			kdfVector
			Seed        hexBytes `json:"ed25519_seed_hex"`
			Tag         string   `json:"domain_tag"`
			ClientNonce hexBytes `json:"client_nonce_hex"`
			ServerNonce hexBytes `json:"server_nonce_hex"`
			Salt        hexBytes `json:"salt_hex"`
			Transport   uint8    `json:"transport_kind"`
			Mode        uint8    `json:"binding_mode"`
			Exporter    hexBytes `json:"tls_exporter_hex"`
		}
		Expected struct {
			Key       hexBytes `json:"server_pub_key_hex"`
			Pin       hexBytes `json:"server_pub_key_sha256_hex"`
			Input     hexBytes `json:"challenge_identity_input_hex"`
			Length    int      `json:"challenge_identity_input_total_bytes"`
			Signature hexBytes `json:"challenge_sig_hex"`
		}
	}
	loadVector(t, "challenge_identity_v2.json", &v)
	in, want := v.Inputs, v.Expected
	challenge := frame.Challenge{
		Salt: in.Salt.b16(), KDF: in.params(), ServerNonce: in.ServerNonce.b32(), ServerKey: want.Key.b32(), Signature: want.Signature.b64(),
	}
	binding := identity.Binding{Listener: "tcp", Transport: identity.Transport(in.Transport), Mode: identity.Mode(in.Mode), Exporter: in.Exporter.secret()}
	input := identity.ChallengeTranscript(challenge, in.ClientNonce.b32(), binding)
	same(t, "signed bytes", input, want.Input)
	if len(input) != want.Length || !bytes.HasPrefix(input, []byte(in.Tag)) {
		t.Errorf("%d bytes, want %d after %q", len(input), want.Length, in.Tag)
	}
	pin := identity.PinOf(want.Key.b32())
	same(t, "pin", pin[:], want.Pin)
	same(t, "signature", ed25519.Sign(ed25519.NewKeyFromSeed(in.Seed), input), want.Signature)

	check := func(c frame.Challenge, nonce [32]byte, b identity.Binding) error {
		_, err := identity.CheckChallenge(c, nonce, b, identity.Trust{Pin: &pin}, testNow)
		return err
	}
	if err := check(challenge, in.ClientNonce.b32(), binding); err != nil {
		t.Errorf("the challenge of the vector: %v", err)
	}
	for bit := range 512 {
		c := challenge
		c.Signature[bit/8] ^= 1 << (bit % 8)
		if !errors.Is(check(c, in.ClientNonce.b32(), binding), fault.ErrIdentitySignature) {
			t.Fatalf("the signature with bit %d changed is accepted", bit)
		}
	}
	nonce := in.ClientNonce.b32()
	nonce[0] ^= 1
	if !errors.Is(check(challenge, nonce, binding), fault.ErrIdentitySignature) {
		t.Error("a challenge for another client nonce is accepted")
	}
	other := tlsBinding("tcp", identity.TCP, 0x01)
	if !errors.Is(check(challenge, in.ClientNonce.b32(), other), fault.ErrIdentitySignature) {
		t.Error("a challenge from another TLS session is accepted")
	}
}

func TestVectorChallengeLayouts(t *testing.T) {
	readers := map[string]func([]byte) error{
		"challenge_layout_v2.json":       func(b []byte) error { _, err := frame.ReadRotation(b); return err },
		"challenge_outer_layout_v2.json": func(b []byte) error { _, err := frame.ReadChallenge(b); return err },
	}
	for name, read := range readers {
		var v struct {
			Rows []struct {
				Name     string   `json:"name"`
				Expected string   `json:"expected"`
				Hex      hexBytes `json:"hex"`
			}
		}
		loadVector(t, name, &v)
		if len(v.Rows) == 0 {
			t.Errorf("%s has no rows", name)
		}
		for _, row := range v.Rows {
			err := read(row.Hex)
			switch row.Expected {
			case "accept":
				if err != nil {
					t.Errorf("%s/%s: %v", name, row.Name, err)
				}
			case "reject":
				if !errors.Is(err, fault.ErrLayout) {
					t.Errorf("%s/%s: got %v, want a layout error", name, row.Name, err)
				}
			default:
				t.Errorf("%s/%s: unknown verdict %q", name, row.Name, row.Expected)
			}
		}
	}
}

// TestVectorAuthOK reads frames the server itself wrote.
func TestVectorAuthOK(t *testing.T) {
	want := frame.AuthOK{
		ServerProof: fill(1), ServerKey: fill(2), Signature: [64]byte(bytes.Repeat([]byte{3}, 64)), SessionID: fill(4), ExpiresAtNS: 7,
	}
	for name, upgrade := range map[string]bool{"auth_ok_base.msgpack": false, "auth_ok_hinted.msgpack": true} {
		in := readVector(t, name)
		want.KDFUpgrade = upgrade
		if got, err := frame.ReadAuthOK(in); err != nil || got != want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		for cut := range len(in) {
			if _, err := frame.ReadAuthOK(in[:cut]); !errors.Is(err, fault.ErrLayout) {
				t.Fatalf("%s cut at %d: %v", name, cut, err)
			}
		}
	}
}

func TestVectorFinalIdentity(t *testing.T) {
	var v struct {
		Inputs struct {
			Seed        hexBytes `json:"ed25519_seed_hex"`
			Transport   uint8    `json:"transport_kind"`
			Mode        uint8    `json:"binding_mode"`
			Exporter    hexBytes `json:"tls_exporter_hex"`
			AuthMessage hexBytes `json:"auth_message_hex"`
			SessionID   hexBytes `json:"session_id_hex"`
			ExpiresAtNS uint64   `json:"expires_at_ns"`
		}
		Expected struct {
			Key       hexBytes `json:"server_pub_key_hex"`
			Input     hexBytes `json:"identity_input_hex"`
			Signature hexBytes `json:"identity_sig_hex"`
		}
	}
	loadVector(t, "identity_sig_default.json", &v)
	in, want := v.Inputs, v.Expected
	ok := frame.AuthOK{ServerKey: want.Key.b32(), Signature: want.Signature.b64(), SessionID: in.SessionID.b32(), ExpiresAtNS: in.ExpiresAtNS}
	binding := identity.Binding{Listener: "tcp", Transport: identity.Transport(in.Transport), Mode: identity.Mode(in.Mode), Exporter: in.Exporter.secret()}
	input := identity.FinalTranscript(ok, in.AuthMessage, binding)
	same(t, "signed bytes", input, want.Input)
	same(t, "signature", ed25519.Sign(ed25519.NewKeyFromSeed(in.Seed), input), want.Signature)
	if err := identity.CheckFinal(ok, input, ok.ServerKey); err != nil {
		t.Errorf("auth_ok of the vector: %v", err)
	}
	ok.Signature[0] ^= 1
	if !errors.Is(identity.CheckFinal(ok, input, ok.ServerKey), fault.ErrIdentitySignature) {
		t.Error("a forged signature is accepted")
	}
}

func TestVectorRotationEvent(t *testing.T) {
	var v struct {
		Inputs struct {
			OldSeed   hexBytes `json:"old_ed25519_seed_hex"`
			UntilNS   uint64   `json:"transition_until_ns"`
			SessionID hexBytes `json:"recipient_session_id_hex"`
		}
		Expected struct {
			OldKey    hexBytes `json:"old_pub_hex"`
			NewKey    hexBytes `json:"new_pub_hex"`
			Input     hexBytes `json:"rotate_event_input_hex"`
			Signature hexBytes `json:"signed_by_old_hex"`
		}
	}
	loadVector(t, "identity_rotation_signed_by_old.json", &v)
	in, want := v.Inputs, v.Expected
	event := identity.RotationEvent{
		OldKey: want.OldKey.b32(), NewKey: want.NewKey.b32(), UntilNS: in.UntilNS, SessionID: in.SessionID.b32(), Signature: want.Signature.b64(),
	}
	same(t, "signed bytes", event.Transcript(), want.Input)
	same(t, "signature", ed25519.Sign(ed25519.NewKeyFromSeed(in.OldSeed), event.Transcript()), want.Signature)

	pin, now := identity.PinOf(event.OldKey), in.UntilNS-3600*testSecond
	rotation, err := event.Check(pin, event.SessionID, now)
	if err != nil || rotation.PreviousPin != pin || rotation.NewPin != identity.PinOf(event.NewKey) {
		t.Fatalf("the event of the vector: %+v, %v", rotation, err)
	}
	forged := event
	forged.Signature[40] ^= 1
	refusals := map[string]func() error{
		"another pin":     func() error { _, err := event.Check(identity.PinOf(event.NewKey), event.SessionID, now); return err },
		"another session": func() error { _, err := event.Check(pin, fill(1), now); return err },
		"forged":          func() error { _, err := forged.Check(pin, event.SessionID, now); return err },
		"last minute":     func() error { _, err := event.Check(pin, event.SessionID, in.UntilNS-60*testSecond); return err },
		"too far":         func() error { _, err := event.Check(pin, event.SessionID, in.UntilNS-8*24*3600*testSecond); return err },
	}
	for name, check := range refusals {
		if err := check(); !errors.Is(err, fault.ErrIdentity) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVectorEnrollment(t *testing.T) {
	var v struct {
		Fixed struct {
			ServerKey   hexBytes `json:"server_identity_public_hex"`
			Seed        hexBytes `json:"user_credential_seed_hex"`
			Public      hexBytes `json:"user_credential_public_hex"`
			Account     string   `json:"account"`
			ChallengeID string   `json:"challenge_id"`
			Nonce       hexBytes `json:"nonce_hex"`
			ExpiresAtNS uint64   `json:"expires_at_ns"`
		}
		Names []struct {
			Raw        string `json:"raw"`
			Normalized string `json:"normalized"`
		} `json:"username_forms"`
		Tags     map[string]hexBytes `json:"domain_tags"`
		Expected struct {
			Pin         hexBytes `json:"server_identity_pin_hex"`
			Fingerprint hexBytes `json:"fingerprint_hex"`
			Transcript  hexBytes `json:"transcript_hex"`
			Signature   hexBytes `json:"signature_hex"`
		}
	}
	loadVector(t, "auth_key_enrollment_v1.json", &v)
	if len(v.Names) == 0 {
		t.Error("the vector has no account names")
	}
	for _, name := range v.Names {
		if got, err := account.Normalize(name.Raw); err != nil || got != name.Normalized {
			t.Errorf("%+q: got %+q, %v, want %+q", name.Raw, got, err, name.Normalized)
		}
	}

	in, want := v.Fixed, v.Expected
	pin := identity.PinOf(in.ServerKey.b32())
	same(t, "pin", pin[:], want.Pin)
	key, err := credential.NewEd25519(in.Seed)
	if err != nil {
		t.Fatal(err)
	}
	public, fingerprint := key.PublicKey(), credential.Fingerprint(key.PublicKey())
	same(t, "public key", public[:], in.Public)
	same(t, "fingerprint", fingerprint[:], want.Fingerprint)

	enrollment, err := credential.OwnEnrollment("Alice", pin)
	if err != nil {
		t.Fatal(err)
	}
	challenge := credential.EnrollmentChallenge{ID: in.ChallengeID, Nonce: in.Nonce, ExpiresAtNS: in.ExpiresAtNS}
	transcript, err := enrollment.Transcript(public, challenge)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "transcript", transcript, want.Transcript)
	if !bytes.HasPrefix(transcript, v.Tags["auth_key_enroll_v1"]) || len(v.Tags) != 1 {
		t.Error("the domain tag is not the one of the vector")
	}
	body, err := enrollment.Add(context.Background(), key, challenge)
	if err != nil {
		t.Fatal(err)
	}
	wantBody, err := frame.AddKey(nil, in.ChallengeID, public, want.Signature.b64())
	if err != nil {
		t.Fatal(err)
	}
	same(t, "request", body, wantBody)
}

func TestVectorHandleDigest(t *testing.T) {
	var v struct {
		Cases []struct {
			Input struct {
				Handle hexBytes `json:"handle_hex"`
			}
			Expected struct {
				Digest hexBytes `json:"handle_digest_hex"`
			}
		}
	}
	loadVector(t, "rest_request_proof_v1.json", &v)
	if len(v.Cases) == 0 {
		t.Fatal("the vector has no cases")
	}
	for _, c := range v.Cases {
		digest := login.HandleDigest(c.Input.Handle.secret())
		same(t, "handle digest", digest[:], c.Expected.Digest)
	}
}
