package frame

import "github.com/shamir-db/shamir-db-go/internal/session/crypto"

const (
	tagKeyHello           = 0x10
	tagKeyChallenge       = 0x11
	tagKeyProofs          = 0x12
	tagKeyGrant           = 0x13
	tagReconnectRequest   = 0x30
	tagReconnectChallenge = 0x31
	tagReconnectProof     = 0x32
	tagReconnectGrant     = 0x33
)

// AlgorithmEd25519 is the only algorithm of login keys.
const AlgorithmEd25519 = 1

// KeyHello opens a login with a key.
type KeyHello struct {
	Account     string
	KeyID       string
	ClientNonce [32]byte
	Audience    string
	// SessionKey is the public key made for this session only.
	SessionKey [32]byte
	// Authority is what the client dialled: host:port, or the local endpoint.
	Authority string
}

// Encode writes the frame.
func (h KeyHello) Encode() ([]byte, error) {
	return pack("key login hello", uint64(tagKeyHello), h.Account, h.KeyID, uint64(AlgorithmEd25519),
		h.ClientNonce[:], h.Audience, h.SessionKey[:], h.Authority)
}

// KeyChallenge is the server's signed answer to KeyHello.
type KeyChallenge struct {
	ConnectionNonce [32]byte
	ServerNonce     [32]byte
	ChallengeID     [16]byte
	ExpiresAtNS     uint64
	ServerKey       [32]byte
	ServerVersion   uint64
	Rotation        *Rotation
	Signature       [64]byte
}

// ReadKeyChallenge reads the challenge of a login with a key.
func ReadKeyChallenge(in []byte) (KeyChallenge, error) {
	r := openTagged(in, "key login challenge", MaxBeforeLogin, tagKeyChallenge, 9)
	var c KeyChallenge
	c.ConnectionNonce = r.bin32()
	c.ServerNonce = r.bin32()
	copy(c.ChallengeID[:], r.exact(len(c.ChallengeID)))
	c.ExpiresAtNS = r.uint()
	c.ServerKey = r.bin32()
	c.ServerVersion = r.uint()
	if !r.none() {
		if chain := r.bin(); r.ok() {
			rotation, err := ReadRotation(chain)
			if err != nil {
				return KeyChallenge{}, err
			}
			c.Rotation = &rotation
		}
	}
	c.Signature = r.bin64()
	return sealed(c, r)
}

// KeyProofs answers KeyChallenge.
type KeyProofs struct {
	ChallengeID [16]byte
	// Credential is the signature of the login key.
	Credential [64]byte
	// Holder is the proof of the session key, with its kind byte.
	Holder         []byte
	ServerKey      [32]byte
	TranscriptHash [32]byte
}

// Encode writes the frame.
func (p KeyProofs) Encode() ([]byte, error) {
	return pack("key login proofs", uint64(tagKeyProofs), p.ChallengeID[:], p.Credential[:], p.Holder,
		p.ServerKey[:], p.TranscriptHash[:])
}

// KeyGrant ends a login with a key: a signed receipt and the session.
type KeyGrant struct {
	Account        string
	KeyID          string
	SessionKey     [32]byte
	Audience       string
	ServerKey      [32]byte
	ServerVersion  uint64
	TranscriptHash [32]byte
	Receipt        [64]byte
	Session        Grant
}

// ReadKeyGrant reads the grant of a login with a key.
func ReadKeyGrant(in []byte) (KeyGrant, error) {
	r := openTagged(in, "key login grant", MaxAfterLogin, tagKeyGrant, 17)
	return sealed(KeyGrant{
		Account:        r.text(),
		KeyID:          r.text(),
		SessionKey:     r.bin32(),
		Audience:       r.text(),
		ServerKey:      r.bin32(),
		ServerVersion:  r.uint(),
		TranscriptHash: r.bin32(),
		Receipt:        r.bin64(),
		Session:        r.grant(),
	}, r)
}

// Origin is the web origin a browser session is bound to. Native clients have none.
type Origin struct {
	Text string
	Set  bool
}

// ReconnectRequest asks to continue a session on a new connection.
type ReconnectRequest struct {
	Handle        crypto.Secret
	ClientNonce   [32]byte
	Audience      string
	Origin        Origin
	Listener      string
	Transport     uint8
	Mode          uint8
	Exporter      crypto.Secret
	ServerVersion uint64
}

// Encode writes the frame. It holds the handle: clear it after sending.
func (q ReconnectRequest) Encode() ([]byte, error) {
	var origin any
	if q.Origin.Set {
		origin = q.Origin.Text
	}
	return pack("reconnect request", uint64(tagReconnectRequest), q.Handle.Bytes(), q.ClientNonce[:], q.Audience,
		origin, q.Listener, uint64(q.Transport), uint64(q.Mode), q.Exporter.Bytes(), q.ServerVersion)
}

// ReconnectChallenge is the server's signed answer to ReconnectRequest.
type ReconnectChallenge struct {
	HandleDigest       [32]byte
	Generation         uint64
	GenerationNonce    crypto.Secret
	ClientNonce        [32]byte
	ServerNonce        [32]byte
	NewConnectionNonce crypto.Secret
	Audience           string
	Origin             Origin
	Listener           string
	Transport          uint8
	Mode               uint8
	Exporter           crypto.Secret
	ServerKey          [32]byte
	ServerVersion      uint64
	ExpiresAtNS        uint64
	Signature          [64]byte
}

// ReadReconnectChallenge reads the challenge of a reconnect.
func ReadReconnectChallenge(in []byte) (ReconnectChallenge, error) {
	r := openTagged(in, "reconnect challenge", MaxBeforeLogin, tagReconnectChallenge, 17)
	return sealed(ReconnectChallenge{
		HandleDigest:       r.bin32(),
		Generation:         r.uint(),
		GenerationNonce:    r.secret32(),
		ClientNonce:        r.bin32(),
		ServerNonce:        r.bin32(),
		NewConnectionNonce: r.secret32(),
		Audience:           r.text(),
		Origin:             r.origin(),
		Listener:           r.text(),
		Transport:          uint8(r.upTo(0xff)),
		Mode:               uint8(r.upTo(0xff)),
		Exporter:           r.secret32(),
		ServerKey:          r.bin32(),
		ServerVersion:      r.uint(),
		ExpiresAtNS:        r.uint(),
		Signature:          r.bin64(),
	}, r)
}

func (r *reader) origin() Origin {
	if r.none() {
		return Origin{}
	}
	return Origin{Text: r.text(), Set: true}
}

// ReconnectProof writes the proof of the session key, with its kind byte.
func ReconnectProof(holder []byte) ([]byte, error) {
	return pack("reconnect proof", uint64(tagReconnectProof), holder)
}

// ReadReconnectGrant reads the grant of the next generation.
func ReadReconnectGrant(in []byte) (Grant, error) {
	r := openTagged(in, "reconnect grant", MaxAfterLogin, tagReconnectGrant, 9)
	return sealed(r.grant(), r)
}
