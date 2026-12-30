package frame

import "github.com/shamir-db/shamir-db-go/internal/session/crypto"

// LoginVersion is the only version of the password login the server accepts.
const LoginVersion = 2

const (
	tagActivationChallenge = 0x20
	tagActivationConfirm   = 0x21
	tagActivationGrant     = 0x22
)

// AuthInit writes the first frame of a password login.
func AuthInit(account string, clientNonce [32]byte, bindingMode uint8) ([]byte, error) {
	return pack("auth_init", account, clientNonce[:], uint64(bindingMode), uint64(LoginVersion))
}

// Challenge is the server's signed answer to AuthInit.
type Challenge struct {
	Salt        [crypto.SaltBytes]byte
	KDF         crypto.KDFParams
	ServerNonce [32]byte
	ServerKey   [32]byte
	Signature   [64]byte
	// Rotation is the signed change from the previous server key, or nil.
	Rotation *Rotation
}

// Rotation says that the previous server key authorised the current one.
type Rotation struct {
	PreviousKey [32]byte
	// UntilNS is the end of the overlap in Unix nanoseconds.
	UntilNS uint64
	Proof   [64]byte
}

// ReadChallenge reads the nine elements of a challenge. Lengths and numbers
// may have any width, but no number may have a signed marker.
func ReadChallenge(in []byte) (Challenge, error) {
	r := open(in, "challenge", MaxBeforeLogin, 9)
	r.unsignedOnly = true
	var c Challenge
	copy(c.Salt[:], r.exact(len(c.Salt)))
	c.KDF = crypto.KDFParams{
		MemoryKB:    uint32(r.upTo(1<<32 - 1)),
		Time:        uint32(r.upTo(1<<32 - 1)),
		Parallelism: uint32(r.upTo(1<<32 - 1)),
		Version:     uint8(r.upTo(0xff)),
	}
	c.ServerNonce = r.bin32()
	c.ServerKey = r.bin32()
	c.Signature = r.bin64()
	if chain := r.bin(); r.ok() && len(chain) > 0 {
		rotation, err := ReadRotation(chain)
		if err != nil {
			return Challenge{}, err
		}
		c.Rotation = &rotation
	}
	return sealed(c, r)
}

// ReadRotation reads the three elements of a rotation chain.
func ReadRotation(in []byte) (Rotation, error) {
	r := open(in, "challenge_rotation", MaxBeforeLogin, 3)
	r.unsignedOnly = true
	return sealed(Rotation{PreviousKey: r.bin32(), UntilNS: r.uint(), Proof: r.bin64()}, r)
}

// ClientProof writes the proof of the password.
func ClientProof(proof [32]byte) ([]byte, error) { return pack("client_proof", proof[:]) }

// AuthOK is the server's own proof. The session starts only after the activation.
type AuthOK struct {
	ServerProof [32]byte
	ServerKey   [32]byte
	Signature   [64]byte
	SessionID   [32]byte
	ExpiresAtNS uint64
	// Rotation is set while the server's previous key is still valid.
	Rotation *RotationInProgress
	// KDFUpgrade asks for a password change: the account has old parameters.
	KDFUpgrade bool
}

// RotationInProgress is the previous key's side of this very login.
type RotationInProgress struct {
	Rotation
	// Signature is by the previous key over the same bytes as AuthOK.Signature.
	Signature [64]byte
}

// ReadAuthOK reads the eleven elements of auth_ok. Two of them belonged to
// resumption tickets, which no longer exist; the query version and the last
// one come with the grant: they are passed over.
func ReadAuthOK(in []byte) (AuthOK, error) {
	r := open(in, "auth_ok", MaxBeforeLogin, 11)
	ok := AuthOK{
		ServerProof: r.bin32(),
		ServerKey:   r.bin32(),
		Signature:   r.bin64(),
		SessionID:   r.bin32(),
		ExpiresAtNS: r.uint(),
	}
	r.skip()
	r.skip()
	r.upTo(0xff)
	if !r.none() {
		r.item++
		if r.array() != 4 {
			r.fail("rotation_in_progress is not an array of 4 elements")
		}
		hint := RotationInProgress{}
		hint.PreviousKey = r.bin32()
		hint.Signature = r.bin64()
		hint.UntilNS = r.uint()
		hint.Proof = r.bin64()
		ok.Rotation = &hint
	}
	if !r.none() {
		ok.KDFUpgrade = r.boolean()
	}
	r.skip()
	return sealed(ok, r)
}

// ActivationChallenge follows auth_ok.
type ActivationChallenge struct {
	Challenge   [32]byte
	ExpiresAtNS uint64
	SessionID   [32]byte
}

// ReadActivationChallenge reads the challenge of the activation.
func ReadActivationChallenge(in []byte) (ActivationChallenge, error) {
	r := openTagged(in, "activation challenge", MaxBeforeLogin, tagActivationChallenge, 4)
	return sealed(ActivationChallenge{Challenge: r.bin32(), ExpiresAtNS: r.uint(), SessionID: r.bin32()}, r)
}

// ActivationConfirm writes the answer to the activation challenge.
func ActivationConfirm(challenge, mac [32]byte) ([]byte, error) {
	return pack("activation confirm", uint64(tagActivationConfirm), challenge[:], mac[:])
}

// ReadActivationGrant reads the grant that ends a password login.
func ReadActivationGrant(in []byte) (Grant, error) {
	r := openTagged(in, "activation grant", MaxAfterLogin, tagActivationGrant, 9)
	return sealed(r.grant(), r)
}
