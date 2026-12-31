package peer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

// The one account of the server.
const (
	Account  = "alice"
	Password = "correct horse battery"
	KeyID    = "kid-1"
)

// Server plays the server's side of every login and of the requests after it. It
// has one session at a time.
type Server struct {
	// Authority is what it answers to in a login with a key.
	Authority string
	// Handle gets every request but a logout; Echo when nil. An error ends the
	// connection.
	Handle func(s *Session, r Request) error
	// Full is asked before that, for a logout too. When it says so, the server has too many
	// requests in this second and refuses this one unread.
	Full func(r Request) bool
	// Dictionaries come with every grant.
	Dictionaries []frame.Dictionary
	// Now is the clock of the server, time.Now when nil. A client whose clock a test moves
	// needs the same one here: every challenge has a time.
	Now func() time.Time

	key  ed25519.PrivateKey
	user *credential.Ed25519

	mu sync.Mutex
	// known is what the server keeps of the password.
	known verifier
	// revoked: the login key was ended by a change of the password.
	revoked bool
	// previous has signed key, if the server has changed its key in the proper way.
	previous ed25519.PrivateKey
	drop     int
	away     int
	babble   int
	silent   int
	late     time.Duration
	grant    *frame.Grant
	holder   holder
	events   []string
}

// holder is how the client proves the session.
type holder struct {
	mac crypto.Secret
	key [32]byte
}

// verifier is what the server keeps of a password.
type verifier struct {
	salt           [crypto.SaltBytes]byte
	stored, server []byte
}

// recover gives the client key of a proof over message, when it was made with the password.
func (v verifier) recover(message, proof []byte) (key []byte, isRight bool) {
	mask := crypto.HMAC(v.stored, message)
	if len(proof) != len(mask) {
		return nil, false
	}
	for i := range mask {
		mask[i] ^= proof[i]
	}
	sum := crypto.SHA256(mask[:])
	return mask[:], bytes.Equal(sum[:], v.stored)
}

func (s *Server) keeps() verifier {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.known
}

func (s *Server) isRevoked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revoked
}

// Numbers of what a change of the password sends and gets.
const (
	replyPasswordChallenge = 20

	proofOfOld, newSalt, newStored, newServer, activeKeys = 0, 1, 2, 3, 4

	revokeAll = 1
)

// PasswordChallenge begins a change of the password and gives the reply to it.
func (s *Session) PasswordChallenge(clientNonce []byte) any {
	known, nonce := s.server.keeps(), random32()
	s.changing = append(bytes.Clone(clientNonce), nonce[:]...)
	return Tree(replyPasswordChallenge, Tree(0, nonce[:], 1, known.salt[:], 2, int(kdf.MemoryKB), 3, int(kdf.Time),
		4, int(kdf.Parallelism), 5, int(kdf.Version)))
}

// ChangePassword takes the new password that is in secrets, when the proof of the old one is
// right. Then it ends the session. What the proof covers is written after AUTH_PROTOCOL.md
// of the server, not with the code under test.
func (s *Session) ChangePassword(secrets any) (changed bool) {
	known := s.server.keeps()
	message := append([]byte("SHAMIR-CHGPW-v1"), 0, byte(len(Account)))
	message = append(message, Account...)
	message = append(message, s.Identity()...)
	message = append(message, s.changing...)
	message = append(message, known.salt[:]...)
	message = kdf.Append(message)
	message = append(message, byte(s.Binding.Transport), byte(s.Binding.Mode))
	message = append(message, s.Binding.Exporter.Bytes()...)
	bytesOf := func(number int) []byte {
		member, _ := Member(secrets, number).([]byte)
		return member
	}
	if _, isRight := known.recover(message, bytesOf(proofOfOld)); !isRight || len(bytesOf(newSalt)) != crypto.SaltBytes {
		return false
	}
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.server.known = verifier{salt: [crypto.SaltBytes]byte(bytesOf(newSalt)), stored: bytesOf(newStored), server: bytesOf(newServer)}
	s.server.revoked = s.server.revoked || Member(secrets, activeKeys) == any(uint64(revokeAll))
	s.server.grant = nil
	s.server.events = append(s.server.events, "password changed")
	return true
}

var salt = [crypto.SaltBytes]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

var kdf = crypto.KDFParams{MemoryKB: crypto.MinMemoryKB, Time: crypto.MinTime, Parallelism: 1, Version: crypto.Argon2Version}

// derived is made once: Argon2id is slow on purpose.
var derived = sync.OnceValues(func() (*crypto.PasswordKeys, error) {
	return crypto.DeriveKeys(context.Background(), crypto.NewSecret([]byte(Password)), salt, kdf)
})

// NewServer returns a server with a key of its own.
func NewServer(t testing.TB) *Server {
	t.Helper()
	keys, err := derived()
	if err != nil {
		t.Fatal(err)
	}
	user, err := credential.GenerateEd25519(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{user: user, known: verifier{salt: salt, stored: keys.Stored.Bytes(), server: keys.Server.Bytes()}}
	s.ReplaceKey(t)
	return s
}

// ReplaceKey gives the server another identity.
func (s *Server) ReplaceKey(t testing.TB) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key = key
}

// Rotate gives the server another identity that the one before has signed.
func (s *Server) Rotate(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	previous := s.key
	s.mu.Unlock()
	s.ReplaceKey(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.previous = previous
}

// rotation returns the elements of the change to public: the previous key, the end
// of the overlap and the proof. They are nil without a change.
func (s *Server) rotation(public [32]byte) (previous ed25519.PrivateKey, items []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.previous == nil {
		return nil, nil
	}
	old, until := [32]byte(s.previous[32:]), s.after(time.Hour)
	return s.previous, []any{old[:], until, ed25519.Sign(s.previous, identity.RotationTranscript(old, public, until))}
}

// Drop makes the server cut the next connections when they have sent a password,
// right or wrong, as one that crashes.
func (s *Server) Drop(connections int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop = connections
}

func (s *Server) drops() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.drop == 0 {
		return false
	}
	s.drop--
	return true
}

// errDropped ends a connection without a farewell.
var errDropped = errors.New("the server is gone")

// Pin is the pin of the server.
func (s *Server) Pin() identity.Pin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return identity.PinOf([32]byte(s.key[32:]))
}

// Signer is the login key of the account.
func (s *Server) Signer() credential.Signer { return s.user }

// Leave makes the server close the next connections before TLS, as a full one.
func (s *Server) Leave(connections int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away = connections
}

func (s *Server) isAway() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.away == 0 {
		return false
	}
	s.away--
	s.events = append(s.events, "away")
	return true
}

// Delay makes a refused password wait for its end, as after many wrong ones.
func (s *Server) Delay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.late = d
}

// Babble puts another program in the server's place for the next connections: one
// that does not speak TLS.
func (s *Server) Babble(connections int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.babble = connections
}

func (s *Server) isBabbling() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.babble == 0 {
		return false
	}
	s.babble--
	s.events = append(s.events, "another program")
	return true
}

// Silence makes the server close the next connections without a word.
func (s *Server) Silence(connections int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = connections
}

// ForgetSession is a restart: the server knows no session any more.
func (s *Server) ForgetSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grant = nil
}

// Events are what happened so far: away, another program, silent, logout, password
// changed, and password, key and reconnect, the last three with " refused" behind them
// where the login came to nothing, and password with " dropped".
func (s *Server) Events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

func (s *Server) note(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

// Serve takes the connections of l until it is closed. Each has its goroutine,
// and all are gone when the test ends.
func (s *Server) Serve(t testing.TB, l *Listener) {
	t.Helper()
	if s.Authority == "" {
		s.Authority = l.Endpoint.Authority()
	}
	var all sync.WaitGroup
	var mu sync.Mutex
	open := map[*Conn]struct{}{}
	all.Go(func() {
		for {
			raw, err := l.inner.Accept()
			if err != nil {
				return
			}
			if s.isAway() {
				_ = raw.Close()
				continue
			}
			all.Go(func() {
				if s.isBabbling() {
					// Read first: a close with unread bytes would be a reset.
					_, _ = raw.Read(make([]byte, 16<<10))
					_, _ = raw.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
					_ = raw.Close()
					return
				}
				c, err := l.finish(raw)
				if err != nil {
					_ = raw.Close()
					return
				}
				mu.Lock()
				open[c] = struct{}{}
				mu.Unlock()
				s.serve(c)
				c.Close()
				mu.Lock()
				delete(open, c)
				mu.Unlock()
			})
		}
	})
	t.Cleanup(func() {
		_ = l.inner.Close()
		mu.Lock()
		for c := range open {
			c.Cut()
		}
		mu.Unlock()
		all.Wait()
	})
}

// serve runs one connection. A refusal is a farewell, as the real server does it.
func (s *Server) serve(c *Conn) {
	s.mu.Lock()
	silent := s.silent > 0
	if silent {
		s.silent--
	}
	s.mu.Unlock()
	// Read first: a close with unread bytes would be a reset, not an end.
	first, err := c.Read()
	if err != nil {
		return
	}
	if silent {
		s.note("silent")
		s.sayGoodbye(c)
		return
	}
	name, session, err := s.login(c, first)
	if errors.Is(err, errDropped) {
		s.note(name + " dropped")
		c.Cut()
		return
	}
	if err != nil {
		s.note(name + " refused")
		if name == "password" {
			s.mu.Lock()
			late := s.late
			s.mu.Unlock()
			time.Sleep(late)
		}
		s.sayGoodbye(c)
		return
	}
	session.requests()
}

// sayGoodbye closes as the real server does: a WebSocket with a close frame, a
// stream by its end.
func (s *Server) sayGoodbye(c *Conn) {
	if c.web {
		_ = c.WriteRaw(c.Goodbye())
	}
}

func (s *Server) login(c *Conn, first []byte) (name string, session *Session, err error) {
	decoded, err := msgpack.Decode(first)
	if err != nil {
		return "nothing", nil, err
	}
	items, ok := decoded.([]any)
	if !ok || len(items) == 0 {
		return "nothing", nil, errors.New("the first frame is not an array")
	}
	exchange := s.password
	switch name = "password"; items[0] {
	case uint64(0x10):
		name, exchange = "key", s.keyLogin
	case uint64(0x30):
		name, exchange = "reconnect", s.reconnect
	}
	defer func() {
		// A frame of another shape than the server expects.
		if broken := recover(); broken != nil {
			err = fmt.Errorf("the client sent something else: %v", broken)
		}
	}()
	session, err = exchange(c, items)
	return name, session, err
}

func send(c *Conn, items ...any) error {
	payload, err := msgpack.Encode(items)
	if err != nil {
		return err
	}
	return c.Write(payload)
}

func receive(c *Conn) ([]any, error) {
	payload, err := c.Read()
	if err != nil {
		return nil, err
	}
	decoded, err := msgpack.Decode(payload)
	if err != nil {
		return nil, err
	}
	return decoded.([]any), nil
}

// deadline is the end of a challenge that is made now.
func (s *Server) deadline() uint64 { return s.after(15 * time.Second) }

func (s *Server) after(d time.Duration) uint64 {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	end := now().Add(d)
	return uint64(end.Unix())*uint64(time.Second) + uint64(end.Nanosecond())
}

func random32() (out [32]byte) {
	_, _ = rand.Read(out[:])
	return out
}

func randomSecret() crypto.Secret {
	raw := random32()
	return crypto.NewSecret(raw[:])
}

func (s *Server) keys() (ed25519.PrivateKey, [32]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key, [32]byte(s.key[32:])
}

func (s *Server) password(c *Conn, items []any) (*Session, error) {
	key, public := s.keys()
	known := s.keeps()
	nonce := [32]byte(items[1].([]byte))
	challenge := frame.Challenge{Salt: known.salt, KDF: kdf, ServerNonce: random32(), ServerKey: public}
	signature := ed25519.Sign(key, identity.ChallengeTranscript(challenge, nonce, c.Binding))
	chain := []byte{}
	previous, change := s.rotation(public)
	if change != nil {
		var err error
		if chain, err = msgpack.Encode(change); err != nil {
			return nil, err
		}
	}
	if err := send(c, known.salt[:], uint64(kdf.MemoryKB), uint64(kdf.Time), uint64(kdf.Parallelism), uint64(kdf.Version),
		challenge.ServerNonce[:], public[:], signature, chain); err != nil {
		return nil, err
	}
	answer, err := receive(c)
	if err != nil {
		return nil, err
	}
	if s.drops() {
		return nil, errDropped
	}
	message := identity.AuthMessage(items[0].(string), challenge, nonce, c.Binding, frame.LoginVersion)
	client, isRight := known.recover(message, answer[0].([]byte))
	if items[0] != Account || !isRight {
		return nil, errors.New("wrong account or password")
	}
	ok := frame.AuthOK{ServerKey: public, SessionID: random32(), ExpiresAtNS: s.deadline()}
	mac := crypto.HMAC(known.server, message)
	transcript := identity.FinalTranscript(ok, message, c.Binding)
	var hint any
	if change != nil {
		// The previous key takes part in this very login.
		hint = []any{change[0], ed25519.Sign(previous, transcript), change[1], change[2]}
	}
	if err := send(c, mac[:], public[:], ed25519.Sign(key, transcript), ok.SessionID[:],
		ok.ExpiresAtNS, []byte{}, uint64(0), uint64(5), hint, nil, []any{}); err != nil {
		return nil, err
	}
	activation := frame.ActivationChallenge{Challenge: random32(), ExpiresAtNS: s.deadline(), SessionID: ok.SessionID}
	if err := send(c, uint64(0x20), activation.Challenge[:], activation.ExpiresAtNS, activation.SessionID[:]); err != nil {
		return nil, err
	}
	if answer, err = receive(c); err != nil {
		return nil, err
	}
	session, err := login.ActivationKey(crypto.NewSecret(client), message)
	if err != nil {
		return nil, err
	}
	if want := crypto.HMAC(session.Bytes(), login.ActivationTranscript(activation, frame.Origin{}, c.Binding)); !bytes.Equal(answer[2].([]byte), want[:]) {
		return nil, errors.New("wrong activation")
	}
	grant := s.open("password", nil, holder{mac: session}, randomSecret())
	return s.session(c, grant), send(c, append([]any{uint64(0x22)}, grantItems(grant)...)...)
}

func (s *Server) keyLogin(c *Conn, items []any) (*Session, error) {
	key, public := s.keys()
	if items[7] != s.Authority {
		return nil, errors.New("another authority")
	}
	hello := frame.KeyHello{
		Account: items[1].(string), KeyID: items[2].(string), ClientNonce: [32]byte(items[4].([]byte)), Audience: login.Audience,
		SessionKey: [32]byte(items[6].([]byte)), Authority: s.Authority,
	}
	challenge := frame.KeyChallenge{
		ConnectionNonce: random32(), ServerNonce: random32(), ChallengeID: [16]byte{1}, ExpiresAtNS: s.deadline(), ServerKey: public, ServerVersion: 1,
	}
	transcript := login.KeyChallengeTranscript(login.KeyHelloTranscript(hello, challenge, frame.Origin{}, c.Binding), challenge)
	hash := crypto.SHA256(transcript)
	var chain any
	if _, change := s.rotation(public); change != nil {
		encoded, err := msgpack.Encode(change)
		if err != nil {
			return nil, err
		}
		chain = encoded
	}
	if err := send(c, uint64(0x11), challenge.ConnectionNonce[:], challenge.ServerNonce[:], challenge.ChallengeID[:],
		challenge.ExpiresAtNS, public[:], challenge.ServerVersion, chain, ed25519.Sign(key, transcript)); err != nil {
		return nil, err
	}
	answer, err := receive(c)
	if err != nil {
		return nil, err
	}
	user := s.user.PublicKey()
	if hello.Account != Account || hello.KeyID != KeyID || s.isRevoked() || !ed25519.Verify(user[:], login.CredentialTranscript(hash), answer[2].([]byte)) {
		return nil, errors.New("wrong account or key")
	}
	grant := s.open("key", nil, holder{key: hello.SessionKey}, randomSecret())
	receipt := ed25519.Sign(key, login.ReceiptTranscript(hash, *grant))
	return s.session(c, grant), send(c, append([]any{
		uint64(0x13), hello.Account, hello.KeyID, hello.SessionKey[:], login.Audience, public[:], challenge.ServerVersion, hash[:], receipt,
	}, grantItems(grant)...)...)
}

func (s *Server) reconnect(c *Conn, items []any) (*Session, error) {
	key, public := s.keys()
	s.mu.Lock()
	old, holds := s.grant, s.holder
	s.mu.Unlock()
	if old == nil || !bytes.Equal(items[1].([]byte), old.Handle.Bytes()) || !bytes.Equal(items[8].([]byte), c.Binding.Exporter.Bytes()) {
		return nil, errors.New("an unknown session")
	}
	challenge := frame.ReconnectChallenge{
		HandleDigest: login.HandleDigest(old.Handle), Generation: old.Generation, GenerationNonce: old.GenerationNonce,
		ClientNonce: [32]byte(items[2].([]byte)), ServerNonce: random32(), NewConnectionNonce: randomSecret(), Audience: login.Audience,
		Listener: c.Binding.Listener, Transport: uint8(c.Binding.Transport), Mode: uint8(c.Binding.Mode), Exporter: c.Binding.Exporter,
		ServerKey: public, ServerVersion: 1, ExpiresAtNS: s.deadline(),
	}
	transcript := login.ReconnectTranscript(challenge)
	if err := send(c, uint64(0x31), challenge.HandleDigest[:], challenge.Generation, challenge.GenerationNonce.Bytes(),
		challenge.ClientNonce[:], challenge.ServerNonce[:], challenge.NewConnectionNonce.Bytes(), challenge.Audience, nil,
		challenge.Listener, uint64(challenge.Transport), uint64(challenge.Mode), challenge.Exporter.Bytes(), public[:],
		challenge.ServerVersion, challenge.ExpiresAtNS, ed25519.Sign(key, transcript)); err != nil {
		return nil, err
	}
	answer, err := receive(c)
	if err != nil {
		return nil, err
	}
	if !holds.verify(login.ReconnectProofTranscript(transcript), answer[1].([]byte)) {
		return nil, errors.New("wrong proof")
	}
	grant := s.open("reconnect", old, holds, challenge.NewConnectionNonce)
	return s.session(c, grant), send(c, append([]any{uint64(0x33)}, grantItems(grant)...)...)
}

func (h holder) verify(transcript, proof []byte) bool {
	if h.mac.Len() > 0 {
		mac := crypto.HMAC(h.mac.Bytes(), transcript)
		return bytes.Equal(proof, append([]byte{2}, mac[:]...))
	}
	return len(proof) == 65 && proof[0] == 1 && ed25519.Verify(h.key[:], transcript, proof[1:])
}

// open makes the first generation of a session, or the one after old. It notes
// the event before the client hears of it.
func (s *Server) open(event string, old *frame.Grant, holds holder, connection crypto.Secret) *frame.Grant {
	grant := &frame.Grant{
		Identity: randomSecret(), Handle: randomSecret(), Generation: 1, GenerationNonce: randomSecret(),
		ConnectionNonce: connection, ExpiresAtNS: s.after(8 * time.Hour),
		Dictionaries: s.Dictionaries,
	}
	if old != nil {
		grant.Identity, grant.Generation, grant.ExpiresAtNS = old.Identity, old.Generation+1, old.ExpiresAtNS
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grant, s.holder = grant, holds
	s.events = append(s.events, event)
	return grant
}

func grantItems(g *frame.Grant) []any {
	return []any{
		g.Identity.Bytes(), g.Handle.Bytes(), g.Generation, g.GenerationNonce.Bytes(), g.ConnectionNonce.Bytes(), g.ExpiresAtNS,
		[]any{uint64(login.QueryVersion), uint64(login.QueryVersion)}, dictionaryItems(g.Dictionaries),
	}
}

func dictionaryItems(dictionaries []frame.Dictionary) []any {
	items := []any{}
	for _, d := range dictionaries {
		entries := []any{}
		for _, entry := range d.Entries {
			entries = append(entries, []any{entry.ID, entry.Name})
		}
		items = append(items, msgpack.Map{
			{Key: uint64(0), Value: d.Database}, {Key: uint64(1), Value: d.Repo}, {Key: uint64(2), Value: d.Incarnation[:]},
			{Key: uint64(3), Value: d.Watermark}, {Key: uint64(4), Value: d.Complete}, {Key: uint64(5), Value: entries},
		})
	}
	return items
}
