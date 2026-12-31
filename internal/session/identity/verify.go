package identity

import (
	"math"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

const (
	second = uint64(1_000_000_000)
	// maxOverlapNS bounds a rotation: 7 days and an hour for the clocks. A
	// signature that never ended would outlive a stolen key.
	maxOverlapNS = (7*24 + 1) * 3600 * second
	// minOverlapNS is how much of the overlap a rotation event must leave.
	minOverlapNS = 60 * second
)

// Refuse returns an identity error about a server key that has not been proved.
// The key is intentionally omitted from Server: showing it is not proof.
func Refuse(code, step, detail string, _ [32]byte) *fault.Error {
	return fault.New(fault.Identity, code, step, detail)
}

// Proved returns an identity error about a key whose identity signature was verified.
func Proved(code, step, detail string, key [32]byte) *fault.Error {
	err := fault.New(fault.Identity, code, step, detail)
	err.Server = &fault.Server{PresentedPin: PinOf(key)}
	return err
}

// Pending returns the error of a verified rotation nobody agreed to.
func Pending(step string, key [32]byte, rotation *fault.Rotation) *fault.Error {
	err := Proved(fault.CodePinMismatch, step, "the server changed its key and the old key signed the change", key)
	err.Server.Rotation = rotation
	return err
}

// CheckChallenge verifies the server's signature over a challenge, then the pin.
// It returns the rotation that leads from the pin to the shown key, if there is one.
func CheckChallenge(c frame.Challenge, clientNonce [32]byte, b Binding, trust Trust, nowNS uint64) (*fault.Rotation, error) {
	const step = "challenge"
	if !crypto.VerifyStrict(c.ServerKey, ChallengeTranscript(c, clientNonce, b), c.Signature) {
		return nil, Refuse(fault.CodeSignature, step, "the server did not prove the key it shows", c.ServerKey)
	}
	return CheckPin(step, c.ServerKey, c.Rotation, trust, nowNS)
}

// CheckPin compares a key the server has proved with the pin. The key may
// differ only by a rotation the pinned key signed, which is returned: the
// caller decides whether it was agreed to.
func CheckPin(step string, key [32]byte, chain *frame.Rotation, trust Trust, nowNS uint64) (*fault.Rotation, error) {
	pin := PinOf(key)
	if trust.Pin == nil {
		if trust.AcceptNew {
			return nil, nil
		}
		return nil, Proved(fault.CodeUnknownServer, step, "no pin is set and new servers are not accepted", key)
	}
	if trust.Pin.Equal(pin) {
		return nil, nil
	}
	if chain == nil {
		return nil, Proved(fault.CodePinMismatch, step, "the server's key is not the pinned one", key)
	}
	if !trust.Pin.Equal(PinOf(chain.PreviousKey)) || !verifyRotation(*chain, key) || !openOverlap(chain.UntilNS, nowNS) {
		return nil, Proved(fault.CodePinMismatch, step, "the rotation does not lead from the pinned key", key)
	}
	return &fault.Rotation{PreviousPin: *trust.Pin, NewPin: pin, UntilNS: chain.UntilNS}, nil
}

// UnderWay is the change of the server's key that a challenge tells of, nil when there is none or
// the old key has not signed it for this moment. key is the present one, which the server has
// proved. It is for people who keep pins: what is accepted, CheckPin decides.
func UnderWay(key [32]byte, chain *frame.Rotation, nowNS uint64) *fault.Rotation {
	if chain == nil || !verifyRotation(*chain, key) || !openOverlap(chain.UntilNS, nowNS) {
		return nil
	}
	return &fault.Rotation{PreviousPin: PinOf(chain.PreviousKey), NewPin: PinOf(key), UntilNS: chain.UntilNS}
}

// CheckFinal verifies the server's signature in auth_ok. challengeKey is the
// key of the challenge: the server may not change it within a login.
func CheckFinal(ok frame.AuthOK, transcript []byte, challengeKey [32]byte) error {
	const step = "auth_ok"
	if !crypto.VerifyStrict(ok.ServerKey, transcript, ok.Signature) {
		return Refuse(fault.CodeSignature, step, "the server did not prove its key", ok.ServerKey)
	}
	if ok.ServerKey != challengeKey {
		return Proved(fault.CodePinMismatch, step, "the server changed its key within the login", ok.ServerKey)
	}
	return nil
}

// CheckRecovery verifies that the previous key takes part in this very login.
// transcript is the one CheckFinal verified.
func CheckRecovery(ok frame.AuthOK, transcript []byte, trust Trust, nowNS uint64) error {
	hint := ok.Rotation
	if hint == nil || trust.Pin == nil || !trust.Pin.Equal(PinOf(hint.PreviousKey)) ||
		!crypto.VerifyStrict(hint.PreviousKey, transcript, hint.Signature) ||
		!verifyRotation(hint.Rotation, ok.ServerKey) || !openOverlap(hint.UntilNS, nowNS) {
		return Proved(fault.CodePinMismatch, "auth_ok", "the pinned key does not confirm the change of the key", ok.ServerKey)
	}
	return nil
}

// RotationTranscript is what the previous key signs to authorise the next one.
func RotationTranscript(previous, current [32]byte, untilNS uint64) []byte {
	pin := PinOf(previous)
	out := append([]byte("SHAMIR-ROTATE-PROOF-v1"), pin[:]...)
	out = append(out, current[:]...)
	return appendU64(out, untilNS)
}

func verifyRotation(r frame.Rotation, current [32]byte) bool {
	return crypto.VerifyStrict(r.PreviousKey, RotationTranscript(r.PreviousKey, current, r.UntilNS), r.Proof)
}

func openOverlap(untilNS, nowNS uint64) bool {
	return untilNS > nowNS && untilNS <= saturate(nowNS, maxOverlapNS)
}

func saturate(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// RotationEvent announces a rotation to a live session.
type RotationEvent struct {
	OldKey  [32]byte
	NewKey  [32]byte
	UntilNS uint64
	// SessionID names the session the event was made for.
	SessionID [32]byte
	Signature [64]byte
}

// Transcript is what the old key signs.
func (e RotationEvent) Transcript() []byte {
	pin := PinOf(e.OldKey)
	out := append([]byte("SHAMIR-ROTATE-v1"), pin[:]...)
	out = append(out, e.NewKey[:]...)
	out = appendU64(out, e.UntilNS)
	return append(out, e.SessionID[:]...)
}

// Check verifies the event against the pin and the session it arrived in. The
// returned rotation is proven, not agreed to.
func (e RotationEvent) Check(pin Pin, sessionID [32]byte, nowNS uint64) (*fault.Rotation, error) {
	const step = "identity rotation"
	if !pin.Equal(PinOf(e.OldKey)) || !crypto.Equal(e.SessionID[:], sessionID[:]) {
		return nil, Refuse(fault.CodePinMismatch, step, "the event is not about this server and session", e.NewKey)
	}
	if !crypto.VerifyStrict(e.OldKey, e.Transcript(), e.Signature) {
		return nil, Refuse(fault.CodeSignature, step, "the old key did not sign the change", e.NewKey)
	}
	if e.UntilNS <= saturate(nowNS, minOverlapNS) || !openOverlap(e.UntilNS, nowNS) {
		return nil, Refuse(fault.CodeSignature, step, "the overlap has ended or is too long", e.NewKey)
	}
	return &fault.Rotation{PreviousPin: pin, NewPin: PinOf(e.NewKey), UntilNS: e.UntilNS}, nil
}
