package login

import (
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// KeyHelloTranscript is what both sides know after the hello of a key login.
func KeyHelloTranscript(h frame.KeyHello, c frame.KeyChallenge, origin frame.Origin, b identity.Binding) []byte {
	t := crypto.NewTranscript("SHAMIR-KEY-LOGIN-HELLO-v1").
		Text(h.Account).
		Text(h.KeyID).
		U8(frame.AlgorithmEd25519).
		Bytes(h.ClientNonce[:]).
		Text(h.Audience).
		Bytes(h.SessionKey[:]).
		Bytes(c.ServerKey[:]).
		U64(c.ServerVersion).
		Bytes(c.ConnectionNonce[:]).
		Text(h.Authority).
		OptionalText(origin.Text, origin.Set)
	b.Append(t)
	return t.Finish()
}

// KeyChallengeTranscript is what the server signs in the challenge of a key login.
func KeyChallengeTranscript(hello []byte, c frame.KeyChallenge) []byte {
	hash := crypto.SHA256(hello)
	return crypto.NewTranscript("SHAMIR-KEY-LOGIN-CHALLENGE-v1").
		Bytes(hash[:]).
		Bytes(c.ServerNonce[:]).
		Bytes(c.ChallengeID[:]).
		U64(c.ExpiresAtNS).
		Finish()
}

// CredentialTranscript is what the login key signs. hash is SHA-256 of the
// challenge transcript.
func CredentialTranscript(hash [32]byte) []byte {
	return crypto.NewTranscript("SHAMIR-KEY-LOGIN-CREDENTIAL-PROOF-v1").Bytes(hash[:]).Finish()
}

// SessionKeyTranscript is what the key of the session signs.
func SessionKeyTranscript(hash [32]byte) []byte {
	return crypto.NewTranscript("SHAMIR-KEY-LOGIN-SESSION-KEY-v1").Bytes(hash[:]).Finish()
}

// ReceiptTranscript is what the server signs over the session it opened.
func ReceiptTranscript(hash [32]byte, g frame.Grant) []byte {
	return crypto.NewTranscript("SHAMIR-KEY-LOGIN-RECEIPT-v1").
		Bytes(hash[:]).
		Bytes(g.Handle.Bytes()).
		Bytes(g.Identity.Bytes()).
		U64(g.Generation).
		Bytes(g.GenerationNonce.Bytes()).
		Finish()
}

// ActivationKey derives the key of the session from the password login.
func ActivationKey(clientKey crypto.Secret, authMessage []byte) (crypto.Secret, error) {
	salt := crypto.SHA256(authMessage)
	return crypto.HKDF(clientKey.Bytes(), salt[:], "SHAMIR-SESSION-ACTIVATION-HOLDER-v1")
}

// ActivationTranscript is what the activation proves with that key.
func ActivationTranscript(c frame.ActivationChallenge, origin frame.Origin, b identity.Binding) []byte {
	t := crypto.NewTranscript("SHAMIR-SESSION-ACTIVATION-v1").
		Bytes(c.Challenge[:]).
		Bytes(c.SessionID[:]).
		Text(Audience).
		OptionalText(origin.Text, origin.Set)
	b.Append(t)
	return t.Finish()
}

// HandleDigest names a session in its requests instead of the handle.
func HandleDigest(handle crypto.Secret) [32]byte {
	return crypto.SHA256([]byte("SHAMIR-SESSION-HANDLE-DIGEST-v1"), handle.Bytes())
}

// clientToServer is the direction of a request.
const clientToServer = 0

// RequestTranscript is what the key of the session signs in a request.
func RequestTranscript(h frame.RequestHeader, envelope []byte) []byte {
	hash := crypto.SHA256(envelope)
	return crypto.NewTranscript("SHAMIR-SESSION-REQUEST-v1").
		Bytes(h.HandleDigest[:]).
		U64(h.Generation).
		Bytes(h.ConnectionNonce.Bytes()).
		Bytes(h.GenerationNonce.Bytes()).
		U8(clientToServer).
		U64(h.Sequence).
		OptionalU32(h.ID.Value, h.ID.Set).
		Bytes(hash[:]).
		Finish()
}

// ReconnectTranscript is what the server signs in the challenge of a reconnect.
func ReconnectTranscript(c frame.ReconnectChallenge) []byte {
	return crypto.NewTranscript("SHAMIR-SESSION-RECONNECT-CHALLENGE-v1").
		Bytes(c.HandleDigest[:]).
		U64(c.Generation).
		Bytes(c.GenerationNonce.Bytes()).
		Bytes(c.ClientNonce[:]).
		Bytes(c.ServerNonce[:]).
		Bytes(c.NewConnectionNonce.Bytes()).
		Text(c.Audience).
		OptionalText(c.Origin.Text, c.Origin.Set).
		Text(c.Listener).
		U8(c.Transport).
		U8(c.Mode).
		Bytes(c.Exporter.Bytes()).
		Bytes(c.ServerKey[:]).
		U64(c.ServerVersion).
		U64(c.ExpiresAtNS).
		Finish()
}

// ReconnectProofTranscript is what the key of the session signs to reconnect.
func ReconnectProofTranscript(challenge []byte) []byte {
	hash := crypto.SHA256(challenge)
	return crypto.NewTranscript("SHAMIR-SESSION-RECONNECT-PROOF-v1").Bytes(hash[:]).Finish()
}
