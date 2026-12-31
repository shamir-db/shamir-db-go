package login

import (
	"fmt"
	"io"
	"math"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// sessionFacts are what a login learned besides the grant.
type sessionFacts struct {
	account string
	pin     identity.Pin
	// change is the change of the server's key that was under way at the login, or nil.
	change *fault.Rotation
	// serverVersion is the version of the server's key, 0 when it was not said.
	serverVersion uint64
	binding       identity.Binding
	queryVersion  uint8
	upgrade       bool
}

// QueryVersion is the version of the query language this client speaks.
const QueryVersion = 5

// agreeOnVersion returns the version both sides speak. A server that announces
// no range is older than this client and is refused before the first request.
func agreeOnVersion(step string, server frame.QueryVersions) (uint8, error) {
	if server.Announced && server.Min <= QueryVersion && server.Max >= QueryVersion {
		return QueryVersion, nil
	}
	announced := "no range"
	if server.Announced {
		announced = fmt.Sprintf("%d to %d", server.Min, server.Max)
	}
	return 0, fault.New(fault.Protocol, fault.CodeQueryVersion, step,
		fmt.Sprintf("this client speaks version %d of the query language, the server announces %s", QueryVersion, announced))
}

// Session signs the requests of one connection. It is safe for several goroutines.
type Session struct {
	facts  sessionFacts
	life   *life
	digest [32]byte

	mu         sync.Mutex
	identityMu sync.RWMutex
	grant      frame.Grant
	holder     credential.Holder
	sequence   uint64
	broken     bool
}

// newSession takes the secrets of grant and holder; life gets copies of its own.
func newSession(facts sessionFacts, grant frame.Grant, holder credential.Holder, life *life) *Session {
	life.advance(newGeneration(facts, grant, holder))
	return &Session{facts: facts, life: life, digest: HandleDigest(grant.Handle), grant: grant, holder: holder}
}

// requestOverhead covers everything of a request but its body.
const requestOverhead = 256

// Send signs body as the next request of the connection and gives the payload
// to write, which puts it on the connection as one frame. The server takes
// requests only in the order of their numbers, so Send holds a lock until
// write returns; write needs a deadline of its own and must not keep the
// payload, which is cleared. After a failed write the session refuses every
// further request on this connection.
func (s *Session) Send(id uint32, body []byte, write func(payload []byte) error) error {
	const step = "request"
	if len(body) > frame.MaxAfterLogin-requestOverhead {
		return fault.New(fault.Local, fault.CodeTooLarge, step, "the request is larger than a frame")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.ended() || s.grant.Handle.Len() == 0 {
		return sessionOver(step)
	}
	if s.broken {
		return fault.New(fault.Transport, fault.CodeIO, step, "an earlier write failed: the connection can not be used")
	}
	payload, err := s.sign(step, id, body)
	if err != nil {
		return err
	}
	defer clear(payload)
	// Unset only by a write that returns without an error.
	s.broken = true
	if err := write(payload); err != nil {
		return fault.Wrap(fault.Transport, fault.CodeIO, step, "the request may have been sent in part", err)
	}
	s.broken = false
	s.sequence++
	return nil
}

// sign needs the mutex.
func (s *Session) sign(step string, id uint32, body []byte) ([]byte, error) {
	if s.sequence == math.MaxUint64 {
		return nil, fault.New(fault.Local, fault.CodeSequence, step, "the connection has no request numbers left")
	}
	header := frame.RequestHeader{
		HandleDigest: s.digest, Generation: s.grant.Generation, ConnectionNonce: s.grant.ConnectionNonce,
		GenerationNonce: s.grant.GenerationNonce, Sequence: s.sequence, ID: frame.ID(id),
	}
	envelope, err := frame.RequestEnvelope(header, body)
	if err != nil {
		return nil, err
	}
	// The body may hold a password.
	defer clear(envelope)
	proof, err := s.holder.Prove(RequestTranscript(header, envelope))
	if err != nil {
		return nil, at(step, err)
	}
	return frame.Request(envelope, proof)
}

// String names the session by its account only.
func (s *Session) String() string { return "shamir session of " + s.facts.account }

func sessionOver(step string) error {
	return fault.New(fault.Refused, fault.CodePrimaryLogin, step, "the session is over: log in again")
}

// Account is the account as the server stores it.
func (s *Session) Account() string { return s.facts.account }

// Pin is the pin of the server that opened the session. Save it after a login
// that accepted a new server or a rotation.
func (s *Session) Pin() identity.Pin { return s.facts.pin }

// Change is the change of the server's key that was under way at the login, or nil. The pin of
// the session is that of the new key.
func (s *Session) Change() *fault.Rotation { return s.facts.change }

// ExpiresAtNS ends the session in Unix nanoseconds; a reconnect does not move it.
func (s *Session) ExpiresAtNS() uint64 { return s.grant.ExpiresAtNS }

// QueryVersion is the version of the query language both sides speak; every
// request that has a version names this one.
func (s *Session) QueryVersion() uint8 { return s.facts.queryVersion }

// Dictionaries are the field names the server sent with the grant.
func (s *Session) Dictionaries() []frame.Dictionary { return s.grant.Dictionaries }

// KDFUpgrade reports that the account's password has old Argon2id parameters.
func (s *Session) KDFUpgrade() bool { return s.facts.upgrade }

// Identity returns a copy of the session's identity, the key material of the
// tags on destructive operations. It is empty after Wipe.
func (s *Session) Identity() crypto.Secret {
	s.identityMu.RLock()
	defer s.identityMu.RUnlock()
	return s.grant.Identity.Clone()
}

// ChangePassword prepares a password change. Call End once the server
// accepted it.
func (s *Session) ChangePassword(old, fresh crypto.Secret, keys credential.ActiveKeys, random io.Reader) (*credential.PasswordChange, error) {
	id := s.Identity()
	defer id.Wipe()
	return credential.NewPasswordChange(credential.PasswordChangeConfig{
		Account: s.facts.account, Session: id, Binding: s.facts.binding, Old: old, New: fresh, Keys: keys, Random: random,
	})
}

// EnrollOwnKey prepares adding a login key to the session's own account.
func (s *Session) EnrollOwnKey() (credential.Enrollment, error) {
	return credential.OwnEnrollment(s.facts.account, s.facts.pin)
}

// EnrollKeyFor prepares adding a login key to the account of another user,
// which only an administrator may do. An empty name is refused.
func (s *Session) EnrollKeyFor(user string) (credential.Enrollment, error) {
	return credential.EnrollmentFor(user, s.facts.pin)
}

// Wipe forgets the secrets of this connection. A resume state somebody asked
// for stays usable. It waits for a Send at work: close the connection first.
func (s *Session) Wipe() {
	s.life.release()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grant.Handle.Wipe()
	s.identityMu.Lock()
	s.grant.Identity.Wipe()
	s.identityMu.Unlock()
	s.grant.GenerationNonce.Wipe()
	s.grant.ConnectionNonce.Wipe()
	s.holder.Wipe()
}

// Invalidated is what the answers session_expired and session_invalidated mean.
// They end the session only if this is its newest connection and no reconnect
// has sent its proof: a request on a connection that a reconnect has replaced
// gets them too, while the session lives on. Else it is Wipe.
func (s *Session) Invalidated() {
	s.life.endOf(s.grant.Generation)
	s.Wipe()
}

// End is Wipe for a session that no longer exists on the server, after a
// logout or a password change: its resume states are refused too.
func (s *Session) End() {
	s.life.end()
	s.Wipe()
}
