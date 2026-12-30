package frame

import (
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

const (
	roleResponse = 1
	roleError    = 2
	rolePush     = 3
	roleRequest  = 4
)

// RequestID connects a reply with its request; it may be absent on the wire.
type RequestID struct {
	Value uint32
	Set   bool
}

// ID returns a present request id.
func ID(value uint32) RequestID { return RequestID{Value: value, Set: true} }

// RequestHeader is what a signed request says about its session.
type RequestHeader struct {
	HandleDigest    [32]byte
	Generation      uint64
	ConnectionNonce crypto.Secret
	GenerationNonce crypto.Secret
	Sequence        uint64
	ID              RequestID
}

// RequestEnvelope writes the part of a request that is signed. It holds the
// body: clear it after use.
func RequestEnvelope(h RequestHeader, body []byte) ([]byte, error) {
	var id any
	if h.ID.Set {
		id = uint64(h.ID.Value)
	}
	if body == nil {
		body = []byte{}
	}
	return pack("request", h.HandleDigest[:], h.Generation, h.ConnectionNonce.Bytes(), h.GenerationNonce.Bytes(),
		h.Sequence, id, body)
}

// Request writes a request: the envelope and the proof of the session key.
func Request(envelope, holder []byte) ([]byte, error) {
	return pack("request", uint64(roleRequest), envelope, holder)
}

// Reply is one frame of the server after the login: exactly one of Response,
// Refusal and Push is set.
type Reply struct {
	ID       RequestID
	Response *Response
	Refusal  *Refusal
	Push     *Push
}

// Response carries the reply body as it came.
type Response struct{ Body []byte }

// Refusal is an error of the session layer. Its code is the server's, for
// example session_expired or session_invalidated, cut to what a code can be.
type Refusal struct{ Code string }

const maxCodeChars = 64

// printableCode keeps the length and the letters of a code: the text of the
// server reaches logs and terminals.
func printableCode(text string) string {
	var code []byte
	for _, c := range text {
		if len(code) == maxCodeChars {
			break
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' {
			code = append(code, byte(c))
		} else {
			code = append(code, '?')
		}
	}
	return string(code)
}

// Err returns the refusal as an error.
func (f Refusal) Err() error {
	return fault.New(fault.Refused, f.Code, "request", "the server refused the request")
}

// ReadReply reads a frame of the server after the login. Any other role, the
// roles of requests included, breaks the protocol. The body is a copy.
func ReadReply(in []byte) (Reply, error) {
	r := begin(in, "session frame", MaxAfterLogin)
	count := r.array()
	role := r.uint()
	switch {
	case !r.ok():
		return Reply{}, r.failure
	case role == roleResponse && count == 3:
		reply := Reply{ID: r.requestID()}
		reply.Response = &Response{Body: append([]byte{}, r.bin()...)}
		return sealed(reply, r)
	case role == roleError && count == 3:
		reply := Reply{ID: r.requestID()}
		reply.Refusal = &Refusal{Code: printableCode(r.text())}
		return sealed(reply, r)
	case role == rolePush && count == 2:
		push := r.push()
		return sealed(Reply{Push: &push}, r)
	}
	r.fail("an unknown role or a wrong number of elements")
	return Reply{}, r.failure
}

func (r *reader) requestID() RequestID {
	if r.none() {
		return RequestID{}
	}
	return ID(uint32(r.upTo(1<<32 - 1)))
}

// PushKind says what a push of a subscription means.
type PushKind uint8

const (
	// PushEvent carries data.
	PushEvent PushKind = iota
	// PushGap says that events were lost.
	PushGap
	// PushSlowConsumer ends a stream the client reads too slowly.
	PushSlowConsumer
	// PushReady ends the initial snapshot.
	PushReady
	// PushClosed ends the stream.
	PushClosed
)

// Push is a frame of a subscription.
type Push struct {
	Kind         PushKind
	Subscription uint64
	Sequence     uint64
	// Data is set for PushEvent only.
	Data []byte
	// GapAt is where a gap begins, if the server knows it.
	GapAt    uint64
	HasGapAt bool
}

// push reads a map with the keys 0 to 4, each at most once.
func (r *reader) push() Push {
	r.item++
	r.unsignedOnly = true
	var p Push
	var seen [5]bool
	for count := r.mapping(); count > 0 && r.ok(); count-- {
		member := r.uint()
		if member >= uint64(len(seen)) || seen[member] {
			r.fail("an unknown or repeated push member")
			break
		}
		seen[member] = true
		switch member {
		case 0:
			p.Kind = PushKind(r.upTo(uint64(PushClosed)))
		case 1:
			p.Subscription = r.uint()
		case 2:
			p.Sequence = r.uint()
		case 3:
			p.Data = append([]byte{}, r.bin()...)
		case 4:
			p.GapAt, p.HasGapAt = r.uint(), true
		}
	}
	if !seen[0] || !seen[1] || !seen[2] {
		r.fail("a push member is missing")
	}
	if seen[3] != (p.Kind == PushEvent) || seen[4] && p.Kind != PushGap {
		r.fail("push members that do not belong together")
	}
	return p
}

// Numeric database requests the session layer writes itself.
const (
	opPasswordChallenge = 9
	opPasswordVerify    = 10
	opBeginEnrollment   = 29
	opAddKey            = 30
	opLogout            = 32
)

func operation(what string, op uint64, members ...any) ([]byte, error) {
	fields := make(msgpack.Map, len(members))
	for i, member := range members {
		fields[i] = msgpack.Entry{Key: uint64(i), Value: member}
	}
	out, err := msgpack.Encode(msgpack.Map{{Key: op, Value: fields}})
	if err != nil {
		return nil, fault.Wrap(fault.Local, fault.CodeInput, what, "the request can not be written", err)
	}
	return out, nil
}

// LogoutRequest is the body that ends the session it is sent in, and no other.
func LogoutRequest() ([]byte, error) { return operation("logout", opLogout, false) }

// PasswordChallengeRequest is the body that asks for a password change.
func PasswordChallengeRequest(nonce [32]byte) ([]byte, error) {
	return operation("change password", opPasswordChallenge, nonce[:])
}

// PasswordVerify is what a password change sends.
type PasswordVerify struct {
	OldProof  crypto.Secret
	NewSalt   [crypto.SaltBytes]byte
	NewStored crypto.Secret
	NewServer crypto.Secret
	// RevokeKeys revokes every login key of the account.
	RevokeKeys bool
}

// Encode writes the body. It holds the new keys: clear it after sending.
func (v PasswordVerify) Encode() ([]byte, error) {
	var keys uint64
	if v.RevokeKeys {
		keys = 1
	}
	return operation("change password", opPasswordVerify, v.OldProof.Bytes(), v.NewSalt[:],
		v.NewStored.Bytes(), v.NewServer.Bytes(), keys)
}

// algorithm number of Ed25519 in database requests; the login frames use another.
const enrollEd25519 = 0

// BeginEnrollment is the body that asks for the challenge of a new login key.
// A nil account means the account of the session.
func BeginEnrollment(account *string, public [32]byte, label string) ([]byte, error) {
	return operation("enroll key", opBeginEnrollment, optional(account), uint64(enrollEd25519), public[:], label)
}

// AddKey is the body that completes an enrollment.
func AddKey(account *string, challengeID string, public [32]byte, signature [64]byte) ([]byte, error) {
	return operation("enroll key", opAddKey, optional(account), challengeID, public[:], signature[:])
}

func optional(text *string) any {
	if text == nil {
		return nil
	}
	return *text
}
