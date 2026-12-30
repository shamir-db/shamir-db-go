package session_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

// vectorBinding is the channel the session vectors were made for. Its listener
// has a name no real listener has.
func vectorBinding(exporter crypto.Secret) identity.Binding {
	return identity.Binding{Listener: "listener-tcp", Transport: identity.TCP, Mode: identity.TLSExporter, Exporter: exporter}
}

func TestVectorKeySession(t *testing.T) {
	var v struct {
		Fixed struct {
			ServerSeed           hexBytes `json:"server_identity_seed_hex"`
			ServerKey            hexBytes `json:"server_identity_public_hex"`
			CredentialSeed       hexBytes `json:"user_credential_seed_hex"`
			CredentialKey        hexBytes `json:"user_credential_public_hex"`
			SessionSeed          hexBytes `json:"session_key_seed_hex"`
			SessionKey           hexBytes `json:"session_key_public_hex"`
			ClientNonce          hexBytes `json:"client_nonce_hex"`
			ServerNonce          hexBytes `json:"server_nonce_hex"`
			ChallengeID          hexBytes `json:"challenge_id_hex"`
			ExpiresAtNS          uint64   `json:"expires_at_ns"`
			ConnectionNonce      hexBytes `json:"connection_nonce_hex"`
			GenerationNonce      hexBytes `json:"generation_nonce_hex"`
			Generation           uint64   `json:"generation"`
			Handle               hexBytes `json:"handle_hex"`
			Identity             hexBytes `json:"identity_hex"`
			ActivationKey        hexBytes `json:"activation_client_key_hex"`
			ActivationMessage    hexBytes `json:"activation_auth_message_hex"`
			ActivationChallenge  hexBytes `json:"activation_challenge_hex"`
			ActivationIdentity   hexBytes `json:"activation_session_identity_hex"`
			RequestSequence      uint64   `json:"request_sequence"`
			RequestID            uint32   `json:"request_id"`
			RequestBody          hexBytes `json:"request_body_hex"`
			ReconnectGeneration  uint64   `json:"reconnect_generation"`
			ReconnectClientNonce hexBytes `json:"reconnect_client_nonce_hex"`
			ReconnectServerNonce hexBytes `json:"reconnect_server_nonce_hex"`
			ReconnectConnection  hexBytes `json:"reconnect_new_connection_nonce_hex"`
			ReconnectExpiresAtNS uint64   `json:"reconnect_expires_at_ns"`
			ReconnectExporter    hexBytes `json:"reconnect_exporter_hex"`
		}
		Tags     map[string]hexBytes `json:"domain_tags"`
		Expected struct {
			Fingerprint         hexBytes `json:"fingerprint_hex"`
			HandleDigest        hexBytes `json:"handle_digest_hex"`
			Hello               hexBytes `json:"hello_transcript_hex"`
			Challenge           hexBytes `json:"challenge_transcript_hex"`
			ChallengeSignature  hexBytes `json:"challenge_sig_hex"`
			Credential          hexBytes `json:"credential_proof_transcript_hex"`
			CredentialSignature hexBytes `json:"credential_sig_hex"`
			SessionKey          hexBytes `json:"session_key_transcript_hex"`
			SessionKeySignature hexBytes `json:"session_key_sig_hex"`
			Receipt             hexBytes `json:"receipt_transcript_hex"`
			ReceiptSignature    hexBytes `json:"receipt_sig_hex"`
			Activation          hexBytes `json:"activation_transcript_hex"`
			ActivationHolderKey hexBytes `json:"activation_holder_key_hex"`
			ActivationMAC       hexBytes `json:"activation_mac_hex"`
			Reconnect           hexBytes `json:"reconnect_challenge_transcript_hex"`
			ReconnectSignature  hexBytes `json:"reconnect_challenge_sig_hex"`
			ReconnectProof      hexBytes `json:"reconnect_proof_transcript_hex"`
			RequestEnvelope     hexBytes `json:"request_envelope_bytes_hex"`
			RequestTranscript   hexBytes `json:"request_proof_transcript_hex"`
			RequestSignature    hexBytes `json:"request_proof_sig_hex"`
			RequestFrame        hexBytes `json:"request_frame_bytes_hex"`
		}
	}
	loadVector(t, "auth_key_session_v1.json", &v)
	in, want := v.Fixed, v.Expected
	server := ed25519.NewKeyFromSeed(in.ServerSeed)
	user, err := credential.NewEd25519(in.CredentialSeed)
	if err != nil {
		t.Fatal(err)
	}
	// The key of a session is made of the 32 bytes the random source gives.
	holder, sessionKey, err := credential.NewSessionKey(bytes.NewReader(in.SessionSeed))
	if err != nil {
		t.Fatal(err)
	}
	userKey, fingerprint := user.PublicKey(), credential.Fingerprint(user.PublicKey())
	same(t, "server key", server[32:], in.ServerKey)
	same(t, "login key", userKey[:], in.CredentialKey)
	same(t, "session key", sessionKey[:], in.SessionKey)
	same(t, "fingerprint", fingerprint[:], want.Fingerprint)
	digest := login.HandleDigest(in.Handle.secret())
	same(t, "handle digest", digest[:], want.HandleDigest)

	origin := frame.Origin{Text: "https://shamir.example", Set: true}
	exporter := fill(0x5a)
	binding := vectorBinding(crypto.NewSecret(exporter[:]))
	hello := frame.KeyHello{
		Account: "alice", KeyID: "kid-1", ClientNonce: in.ClientNonce.b32(), Audience: login.Audience, SessionKey: sessionKey, Authority: "shamir.example:443",
	}
	challenge := frame.KeyChallenge{
		ConnectionNonce: in.ConnectionNonce.b32(), ServerNonce: in.ServerNonce.b32(), ChallengeID: in.ChallengeID.b16(),
		ExpiresAtNS: in.ExpiresAtNS, ServerKey: in.ServerKey.b32(), ServerVersion: 7,
	}
	helloBytes := login.KeyHelloTranscript(hello, challenge, origin, binding)
	same(t, "hello", helloBytes, want.Hello)
	challengeBytes := login.KeyChallengeTranscript(helloBytes, challenge)
	same(t, "challenge", challengeBytes, want.Challenge)
	same(t, "challenge signature", ed25519.Sign(server, challengeBytes), want.ChallengeSignature)
	if !crypto.VerifyStrict(challenge.ServerKey, challengeBytes, want.ChallengeSignature.b64()) {
		t.Error("the challenge signature does not verify")
	}

	hash := crypto.SHA256(challengeBytes)
	credentialBytes := login.CredentialTranscript(hash)
	same(t, "credential proof", credentialBytes, want.Credential)
	signature, err := credential.Sign(context.Background(), user, credentialBytes)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "credential signature", signature[:], want.CredentialSignature)
	sessionKeyBytes := login.SessionKeyTranscript(hash)
	same(t, "session key proof", sessionKeyBytes, want.SessionKey)
	prove := func(what string, transcript, signature []byte) []byte {
		proof, err := holder.Prove(transcript)
		if err != nil {
			t.Fatal(err)
		}
		same(t, what, proof, append([]byte{1}, signature...))
		return proof
	}
	prove("session key signature", sessionKeyBytes, want.SessionKeySignature)

	receiptBytes := login.ReceiptTranscript(hash, frame.Grant{
		Handle: in.Handle.secret(), Identity: in.Identity.secret(), Generation: in.Generation, GenerationNonce: in.GenerationNonce.secret(),
	})
	same(t, "receipt", receiptBytes, want.Receipt)
	same(t, "receipt signature", ed25519.Sign(server, receiptBytes), want.ReceiptSignature)

	activationBytes := login.ActivationTranscript(
		frame.ActivationChallenge{Challenge: in.ActivationChallenge.b32(), SessionID: in.ActivationIdentity.b32()}, origin, binding)
	same(t, "activation", activationBytes, want.Activation)
	key, err := login.ActivationKey(in.ActivationKey.secret(), in.ActivationMessage)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "activation key", key.Bytes(), want.ActivationHolderKey)
	mac, err := credential.NewMACHolder(key).Prove(activationBytes)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "activation MAC", mac, append([]byte{2}, want.ActivationMAC...))

	reconnectBytes := login.ReconnectTranscript(frame.ReconnectChallenge{
		HandleDigest: digest, Generation: in.ReconnectGeneration, GenerationNonce: in.GenerationNonce.secret(),
		ClientNonce: in.ReconnectClientNonce.b32(), ServerNonce: in.ReconnectServerNonce.b32(), NewConnectionNonce: in.ReconnectConnection.secret(),
		Audience: login.Audience, Origin: frame.Origin{Text: "https://new.example", Set: true}, Listener: "listener-tcp", Transport: 1, Mode: 1,
		Exporter: in.ReconnectExporter.secret(), ServerKey: in.ServerKey.b32(), ServerVersion: 7, ExpiresAtNS: in.ReconnectExpiresAtNS,
	})
	same(t, "reconnect challenge", reconnectBytes, want.Reconnect)
	same(t, "reconnect signature", ed25519.Sign(server, reconnectBytes), want.ReconnectSignature)
	same(t, "reconnect proof", login.ReconnectProofTranscript(reconnectBytes), want.ReconnectProof)

	header := frame.RequestHeader{
		HandleDigest: digest, Generation: in.ReconnectGeneration, ConnectionNonce: in.ConnectionNonce.secret(),
		GenerationNonce: in.GenerationNonce.secret(), Sequence: in.RequestSequence, ID: frame.ID(in.RequestID),
	}
	envelope, err := frame.RequestEnvelope(header, in.RequestBody)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "request envelope", envelope, want.RequestEnvelope)
	requestBytes := login.RequestTranscript(header, envelope)
	same(t, "request", requestBytes, want.RequestTranscript)
	request, err := frame.Request(envelope, prove("request signature", requestBytes, want.RequestSignature))
	if err != nil {
		t.Fatal(err)
	}
	same(t, "request frame", request, want.RequestFrame)

	// Three tags have no transcript of their own; their results are compared above.
	transcripts := map[string][]byte{
		"key_login_hello_v1": helloBytes, "key_login_challenge_v1": challengeBytes, "key_login_credential_proof_v1": credentialBytes,
		"key_login_session_key_v1": sessionKeyBytes, "key_login_receipt_v1": receiptBytes, "session_activation_v1": activationBytes,
		"session_request_v1": requestBytes, "session_reconnect_challenge_v1": reconnectBytes, "session_reconnect_proof_v1": want.ReconnectProof,
		"auth_key_fingerprint_v1": nil, "session_activation_holder_v1": nil, "session_handle_digest_v1": nil,
	}
	for name, tag := range v.Tags {
		transcript, known := transcripts[name]
		if !known || transcript != nil && !bytes.HasPrefix(transcript, tag) {
			t.Errorf("the domain tag %s (%q) is unknown or differs", name, tag)
		}
	}
}

func TestVectorSessionFrames(t *testing.T) {
	var v struct {
		Fixed struct {
			Username             string   `json:"username"`
			KeyID                string   `json:"kid"`
			Algorithm            uint8    `json:"algorithm"`
			ClientNonce          hexBytes `json:"client_nonce_hex"`
			Audience             string   `json:"audience"`
			Authority            string   `json:"authority"`
			SessionKey           hexBytes `json:"session_signing_key_hex"`
			ServerKey            hexBytes `json:"server_identity_key_hex"`
			ServerVersion        uint64   `json:"server_identity_version"`
			ServerNonce          hexBytes `json:"server_nonce_hex"`
			ChallengeID          hexBytes `json:"challenge_id_hex"`
			ChallengeSignature   hexBytes `json:"challenge_sig_hex"`
			ExpiresAtNS          uint64   `json:"expires_at_ns"`
			CredentialProof      hexBytes `json:"credential_proof_hex"`
			SessionKeyProof      hexBytes `json:"session_key_proof_hex"`
			TranscriptHash       hexBytes `json:"challenge_transcript_hash_hex"`
			Receipt              hexBytes `json:"receipt_sig_hex"`
			QueryVersion         uint8    `json:"server_query_version"`
			QueryVersionMin      uint8    `json:"server_query_version_min"`
			Database             string   `json:"dictionary_database"`
			Repo                 string   `json:"dictionary_repo"`
			Incarnation          hexBytes `json:"dictionary_incarnation_hex"`
			Watermark            uint64   `json:"dictionary_watermark"`
			EntryID              uint64   `json:"dictionary_entry_id"`
			EntryName            string   `json:"dictionary_entry_name"`
			Identity             hexBytes `json:"internal_identity_hex"`
			Handle               hexBytes `json:"handle_hex"`
			Generation           uint64   `json:"generation"`
			GenerationNonce      hexBytes `json:"generation_nonce_hex"`
			ConnectionNonce      hexBytes `json:"connection_nonce_hex"`
			ActivationChallenge  hexBytes `json:"activation_challenge_hex"`
			ActivationMAC        hexBytes `json:"activation_mac_hex"`
			HandleDigest         hexBytes `json:"handle_digest_hex"`
			ReconnectClientNonce hexBytes `json:"reconnect_client_nonce_hex"`
			ReconnectServerNonce hexBytes `json:"reconnect_server_nonce_hex"`
			ReconnectConnection  hexBytes `json:"reconnect_new_connection_nonce_hex"`
			ReconnectOrigin      string   `json:"reconnect_origin"`
			ReconnectListener    string   `json:"reconnect_listener_profile"`
			ReconnectTransport   uint8    `json:"reconnect_transport_kind"`
			ReconnectMode        uint8    `json:"reconnect_binding_mode"`
			ReconnectExporter    hexBytes `json:"reconnect_exporter_hex"`
			ReconnectGeneration  uint64   `json:"reconnect_generation"`
			ReconnectSignature   hexBytes `json:"reconnect_challenge_sig_hex"`
			ReconnectProof       hexBytes `json:"reconnect_proof_hex"`
			RequestGeneration    uint64   `json:"request_generation"`
			RequestSequence      uint64   `json:"request_sequence"`
			RequestID            uint32   `json:"request_id"`
			RequestBody          hexBytes `json:"request_body_hex"`
			RequestProof         hexBytes `json:"request_proof_hex"`
			ResponseBody         hexBytes `json:"response_body_hex"`
			ErrorMessage         string   `json:"error_message"`
		}
		Expected map[string]hexBytes
	}
	loadVector(t, "session_frames_v1.json", &v)
	in, want := v.Fixed, v.Expected
	if len(want) != 14 {
		t.Errorf("the vector has %d frames, this test reads 14", len(want))
	}
	if in.Algorithm != frame.AlgorithmEd25519 || in.Audience != login.Audience {
		t.Errorf("algorithm %d, audience %q", in.Algorithm, in.Audience)
	}
	origin := frame.Origin{Text: in.ReconnectOrigin, Set: true}

	// What the client writes.
	envelope, err := frame.RequestEnvelope(frame.RequestHeader{
		HandleDigest: in.HandleDigest.b32(), Generation: in.RequestGeneration, ConnectionNonce: in.ConnectionNonce.secret(),
		GenerationNonce: in.GenerationNonce.secret(), Sequence: in.RequestSequence, ID: frame.ID(in.RequestID),
	}, in.RequestBody)
	if err != nil {
		t.Fatal(err)
	}
	written := map[string]func() ([]byte, error){
		"key_login_hello_hex": frame.KeyHello{
			Account: in.Username, KeyID: in.KeyID, ClientNonce: in.ClientNonce.b32(), Audience: in.Audience, SessionKey: in.SessionKey.b32(), Authority: in.Authority,
		}.Encode,
		"key_login_proofs_hex": frame.KeyProofs{
			ChallengeID: in.ChallengeID.b16(), Credential: in.CredentialProof.b64(), Holder: in.SessionKeyProof, ServerKey: in.ServerKey.b32(), TranscriptHash: in.TranscriptHash.b32(),
		}.Encode,
		"activation_confirm_hex": func() ([]byte, error) {
			return frame.ActivationConfirm(in.ActivationChallenge.b32(), in.ActivationMAC.b32())
		},
		"reconnect_request_hex": frame.ReconnectRequest{
			Handle: in.Handle.secret(), ClientNonce: in.ReconnectClientNonce.b32(), Audience: in.Audience, Origin: origin, Listener: in.ReconnectListener,
			Transport: in.ReconnectTransport, Mode: in.ReconnectMode, Exporter: in.ReconnectExporter.secret(), ServerVersion: in.ServerVersion,
		}.Encode,
		"reconnect_proof_hex": func() ([]byte, error) { return frame.ReconnectProof(in.ReconnectProof) },
		"session_request_hex": func() ([]byte, error) { return frame.Request(envelope, in.RequestProof) },
	}
	for name, write := range written {
		got, err := write()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		same(t, name, got, want[name])
	}

	// What the client reads.
	versions := frame.QueryVersions{Min: in.QueryVersionMin, Max: in.QueryVersion, Announced: true}
	checkGrant := func(name string, g frame.Grant, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		same(t, name+" identity", g.Identity.Bytes(), in.Identity)
		same(t, name+" handle", g.Handle.Bytes(), in.Handle)
		same(t, name+" generation nonce", g.GenerationNonce.Bytes(), in.GenerationNonce)
		same(t, name+" connection nonce", g.ConnectionNonce.Bytes(), in.ConnectionNonce)
		if g.Generation != in.Generation || g.ExpiresAtNS != in.ExpiresAtNS || g.QueryVersions != versions || len(g.Dictionaries) != 1 {
			t.Errorf("%s: %+v", name, g)
			return
		}
		d := g.Dictionaries[0]
		if d.Database != in.Database || d.Repo != in.Repo || d.Incarnation != in.Incarnation.b16() || d.Watermark != in.Watermark ||
			!d.Complete || len(d.Entries) != 1 || d.Entries[0] != (frame.DictionaryEntry{ID: in.EntryID, Name: in.EntryName}) {
			t.Errorf("%s: %+v", name, d)
		}
	}
	activation, err := frame.ReadActivationChallenge(want["activation_challenge_hex"])
	if err != nil || activation.Challenge != in.ActivationChallenge.b32() || activation.ExpiresAtNS != in.ExpiresAtNS || activation.SessionID != in.Identity.b32() {
		t.Errorf("activation challenge: %+v, %v", activation, err)
	}
	grant, err := frame.ReadActivationGrant(want["activation_grant_hex"])
	checkGrant("activation grant", grant, err)
	grant, err = frame.ReadReconnectGrant(want["reconnect_grant_hex"])
	checkGrant("reconnect grant", grant, err)

	key, err := frame.ReadKeyChallenge(want["key_login_challenge_hex"])
	wantKey := frame.KeyChallenge{
		ConnectionNonce: in.ConnectionNonce.b32(), ServerNonce: in.ServerNonce.b32(), ChallengeID: in.ChallengeID.b16(), ExpiresAtNS: in.ExpiresAtNS,
		ServerKey: in.ServerKey.b32(), ServerVersion: in.ServerVersion, Signature: in.ChallengeSignature.b64(),
	}
	if err != nil || key != wantKey {
		t.Errorf("key login challenge: %+v, %v", key, err)
	}
	keyGrant, err := frame.ReadKeyGrant(want["key_login_grant_hex"])
	checkGrant("key login grant", keyGrant.Session, err)
	if keyGrant.Account != in.Username || keyGrant.KeyID != in.KeyID || keyGrant.SessionKey != in.SessionKey.b32() || keyGrant.Audience != in.Audience ||
		keyGrant.ServerKey != in.ServerKey.b32() || keyGrant.ServerVersion != in.ServerVersion || keyGrant.TranscriptHash != in.TranscriptHash.b32() ||
		keyGrant.Receipt != in.Receipt.b64() {
		t.Errorf("key login grant: %+v", keyGrant)
	}

	c, err := frame.ReadReconnectChallenge(want["reconnect_challenge_hex"])
	if err != nil {
		t.Fatal(err)
	}
	same(t, "generation nonce", c.GenerationNonce.Bytes(), in.GenerationNonce)
	same(t, "new connection nonce", c.NewConnectionNonce.Bytes(), in.ReconnectConnection)
	same(t, "exporter", c.Exporter.Bytes(), in.ReconnectExporter)
	if c.HandleDigest != in.HandleDigest.b32() || c.Generation != in.ReconnectGeneration || c.ClientNonce != in.ReconnectClientNonce.b32() ||
		c.ServerNonce != in.ReconnectServerNonce.b32() || c.Audience != in.Audience || c.Origin != origin || c.Listener != in.ReconnectListener ||
		c.Transport != in.ReconnectTransport || c.Mode != in.ReconnectMode || c.ServerKey != in.ServerKey.b32() || c.ServerVersion != in.ServerVersion ||
		c.ExpiresAtNS != in.ExpiresAtNS || c.Signature != in.ReconnectSignature.b64() {
		t.Errorf("reconnect challenge: %+v", c)
	}

	response, err := frame.ReadReply(want["session_response_hex"])
	if err != nil || response.Response == nil || response.ID != frame.ID(in.RequestID) || !bytes.Equal(response.Response.Body, in.ResponseBody) {
		t.Errorf("response: %+v, %v", response, err)
	}
	refusal, err := frame.ReadReply(want["session_error_hex"])
	if err != nil || refusal.Refusal == nil || refusal.ID != frame.ID(in.RequestID) || refusal.Refusal.Code != in.ErrorMessage {
		t.Errorf("error: %+v, %v", refusal, err)
	}
	// A signed request never comes from a server.
	if _, err := frame.ReadReply(want["session_request_hex"]); !errors.Is(err, fault.ErrLayout) {
		t.Errorf("a request from the server: %v", err)
	}
}

func TestVectorEnvelopes(t *testing.T) {
	var rows []struct {
		Name string   `json:"name"`
		Hex  hexBytes `json:"hex"`
	}
	loadVector(t, "numeric_session_envelopes.json", &rows)
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.Name] = true
		reply, err := frame.ReadReply(row.Hex)
		good := err == nil
		switch row.Name {
		case "session-envelope-request":
			// The server no longer takes this unsigned request, and never sends one.
			good = errors.Is(err, fault.ErrLayout)
		case "session-envelope-response":
			good = good && reply.Response != nil && reply.ID == frame.ID(7) && bytes.Equal(reply.Response.Body, []byte{0xaa, 0xbb})
		case "session-envelope-error":
			good = good && reply.Refusal != nil && !reply.ID.Set && reply.Refusal.Code == "invalid_request"
		case "session-envelope-push-ready":
			good = good && reply.Push != nil && reply.Push.Kind == frame.PushReady && reply.Push.Subscription == 1 &&
				reply.Push.Sequence == 2 && reply.Push.Data == nil && !reply.Push.HasGapAt
		default:
			t.Errorf("%s: no test names this envelope", row.Name)
		}
		if !good {
			t.Errorf("%s: %+v, %v", row.Name, reply, err)
		}
	}
	if len(seen) != 4 {
		t.Errorf("the vector has %d envelopes, want 4", len(seen))
	}
}
