package shamir_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of wire-dictionary.json.
const (
	requestPasswordChallenge = 9
	requestPasswordVerify    = 10
	requestListKeys          = 28
	requestBeginKey          = 29
	requestAddKey            = 30
	requestLogout            = 32
	requestKick              = 33

	replySuperuserSet  = 5
	replyReplicatorSet = 6
	replyCancelOutcome = 25
	replyKeys          = 28
	replyKeyChallenge  = 29
	replyKeyAdded      = 30
	replyKeyRevoked    = 31
	replySessionsEnded = 32

	// recordValues is what an operation answers with that gives nothing but values.
	recordValues = 24

	faultAccessDenied     = 3
	faultValidation       = 6
	faultPermissionDenied = 79
)

// passwordChanged is the reply to a change of the password.
const passwordChanged = uint64(21)

var errCut = errors.New("the test cuts the connection")

// patient is a context that ends only when something is broken.
func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), peer.Patience/2)
	t.Cleanup(cancel)
	return ctx
}

// serve starts a server within the test, over TCP without TLS. set changes it before that.
func serve(t testing.TB, answer func(a *peer.Asked) (any, error), set ...func(server *peer.Server)) (*peer.Server, string) {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = peer.Numeric(answer)
	for _, change := range set {
		change(server)
	}
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	return server, l.Endpoint.String()
}

func open(t testing.TB, server *peer.Server, addr string, with shamir.Credentials) *shamir.Client {
	t.Helper()
	client, err := shamir.Open(patient(t), addr, with, shamir.WithPin(shamir.Pin(server.Pin())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })
	return client
}

// startWithKey connects with the login key: no Argon2id where the password does not matter.
func startWithKey(t testing.TB, answer func(a *peer.Asked) (any, error), set ...func(server *peer.Server)) (*shamir.Client, *peer.Server) {
	t.Helper()
	server, addr := serve(t, answer, set...)
	return open(t, server, addr, shamir.Key(peer.Account, peer.KeyID, server.Signer())), server
}

// wantFailure checks the code and the outcome of an error, and that no password is in it.
func wantFailure(t testing.TB, what string, err error, code shamir.Code, outcome shamir.Outcome) *shamir.Error {
	t.Helper()
	var failure *shamir.Error
	switch {
	case !errors.As(err, &failure):
		t.Errorf("%s: got %v, want a *shamir.Error with %s", what, err, code)
		return &shamir.Error{Code: "none", Message: "there was no *shamir.Error"}
	case !errors.Is(err, code) || failure.Outcome != outcome:
		t.Errorf("%s: got %v, want %s with the outcome %s", what, err, code, outcome)
	}
	for _, secret := range []string{peer.Password, freshPassword, "horse", "passphrase"} {
		if text := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(text, secret) {
			t.Errorf("%s: the error shows a password: %s", what, text)
		}
	}
	return failure
}

func wantEvents(t testing.TB, server *peer.Server, want ...string) {
	t.Helper()
	if got := server.Events(); !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

func mustPing(t testing.TB, client *shamir.Client) {
	t.Helper()
	if err := client.Ping(patient(t)); err != nil {
		t.Errorf("a ping: %v", err)
	}
}

const freshPassword = "another long passphrase"

// changePassword answers both requests of a change of the password.
func changePassword(a *peer.Asked) (any, error) {
	switch a.Kind {
	case requestPasswordChallenge:
		nonce, _ := peer.Member(a.Members, 0).([]byte)
		return a.PasswordChallenge(nonce), nil
	case requestPasswordVerify:
		if !a.ChangePassword(a.Members) {
			return peer.Refusal(faultAccessDenied), nil
		}
		return nil, a.Last(passwordChanged)
	}
	return nil, fmt.Errorf("the server of the test does not know the request %d", a.Kind)
}

// After the change the client logs in again by itself: with the new password, or with a key
// that is still in use. Nobody gets in with the old password any more.
func TestChangePassword(t *testing.T) {
	password := shamir.Password(peer.Account, peer.Password)
	for name, test := range map[string]struct {
		withKey bool
		keys    shamir.ActiveKeys
		login   []string
	}{
		"a password, and the keys stay": {false, shamir.KeepActiveKeys, []string{"password", "password"}},
		"a password, and the keys end":  {false, shamir.RevokeActiveKeys, []string{"password", "password"}},
		"a key that stays":              {true, shamir.KeepActiveKeys, []string{"key", "key"}},
		"a key that ends":               {true, shamir.RevokeActiveKeys, []string{"key", "password"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, addr := serve(t, changePassword)
			with := password
			if test.withKey {
				with = shamir.Key(peer.Account, peer.KeyID, server.Signer())
			}
			client := open(t, server, addr, with)
			if err := client.ChangePassword(patient(t), peer.Password, freshPassword, test.keys); err != nil {
				t.Fatal(err)
			}
			mustPing(t, client)
			wantEvents(t, server, test.login[0], "password changed", test.login[1])

			pin := shamir.WithPin(shamir.Pin(server.Pin()))
			_, err := shamir.Open(patient(t), addr, password, pin)
			wantFailure(t, "a login with the old password", err, shamir.ErrLoginRefused, shamir.NotApplied)
			mustPing(t, open(t, server, addr, shamir.Password(peer.Account, freshPassword)))
		})
	}
}

// The server has no room for a request when it comes first. The same is sent again, with the same
// challenge and the same proof.
func TestChangePasswordWithoutRoom(t *testing.T) {
	server, addr := serve(t, changePassword, func(server *peer.Server) { server.Full = peer.Once() })
	client := open(t, server, addr, shamir.Password(peer.Account, peer.Password))
	if err := client.ChangePassword(patient(t), peer.Password, freshPassword, shamir.KeepActiveKeys); err != nil {
		t.Fatal(err)
	}
	mustPing(t, client)
	wantEvents(t, server, "password", "password changed", "password")
}

// The names of an account are one account in whatever letters, as for the server.
func TestAccountInOtherLetters(t *testing.T) {
	server, addr := serve(t, nil)
	client := open(t, server, strings.Replace(addr, "://", "://Alice@", 1), shamir.Key("ALICE", peer.KeyID, server.Signer()))
	key := shamir.LoginKey{AuthKey: receipt.AuthKey{ID: peer.KeyID}, Account: peer.Account}
	if err := client.SetCredentials(key.Credentials()); err != nil {
		t.Error(err)
	}
	wantFailure(t, "another account", client.SetCredentials(shamir.Key("alicia", peer.KeyID, server.Signer())), shamir.ErrInvalid, shamir.NotApplied)
	if got := client.Session().Account; got != peer.Account {
		t.Errorf("the session is of %q", got)
	}
}

// A session deadline above the signed nanosecond range remains an absolute UTC time.
func TestSessionDeadlineBeyondMaxInt64Nanoseconds(t *testing.T) {
	want := time.Unix(9_223_372_036, 978_232_596).UTC()
	server, addr := serve(t, nil, func(server *peer.Server) {
		server.Now = func() time.Time { return want.Add(-8 * time.Hour) }
	})
	client := open(t, server, addr, shamir.Key(peer.Account, peer.KeyID, server.Signer()))
	got := client.Session().Ends
	if !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("session ends at %v (%v), want %v (UTC)", got, got.Location(), want)
	}
}

// What the client knows of the server, with a change of its key that is under way.
func TestSessionOfTheClient(t *testing.T) {
	server, addr := serve(t, nil)
	old := shamir.Pin(server.Pin())
	session := open(t, server, addr, shamir.Key(peer.Account, peer.KeyID, server.Signer())).Session()
	if session.Account != peer.Account || session.Pin != old || session.Change != nil || session.QueryVersion != 5 || !session.Ends.After(time.Now()) {
		t.Errorf("the session is %+v", session)
	}

	server.Rotate(t)
	present := shamir.Pin(server.Pin())
	for name, with := range map[string]shamir.Credentials{
		"a password": shamir.Password(peer.Account, peer.Password),
		"a key":      shamir.Key(peer.Account, peer.KeyID, server.Signer()),
	} {
		for _, pin := range []shamir.Pin{old, present} {
			client, err := shamir.Open(patient(t), addr, with, shamir.WithPin(pin), shamir.TrustRotation())
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			session := client.Session()
			if session.Pin != present || session.Change == nil || session.Change.Previous != old || !session.Change.Until.After(time.Now()) {
				t.Errorf("%s, with the pin %v: the session is %+v", name, pin, session)
			}
			if err := client.Close(patient(t)); err != nil {
				t.Error(err)
			}
		}
	}
}

// What is refused changes nothing, and the session goes on.
func TestRefusedChangeOfThePassword(t *testing.T) {
	server, addr := serve(t, changePassword)
	client := open(t, server, addr, shamir.Password(peer.Account, peer.Password))
	const keep = shamir.KeepActiveKeys
	for name, test := range map[string]struct {
		old, fresh string
		keys       shamir.ActiveKeys
		code       shamir.Code
	}{
		"a wrong old password":        {"a wrong passphrase", freshPassword, keep, shamir.ErrAccessDenied},
		"no old password":             {"", freshPassword, keep, shamir.ErrInvalid},
		"no choice":                   {peer.Password, freshPassword, 0, shamir.ErrInvalid},
		"a choice that is none":       {peer.Password, freshPassword, 3, shamir.ErrInvalid},
		"a short password":            {peer.Password, "horse", keep, shamir.ErrInvalidPassword},
		"a password of one character": {peer.Password, strings.Repeat("a", 20), keep, shamir.ErrInvalidPassword},
	} {
		err := client.ChangePassword(patient(t), test.old, test.fresh, test.keys)
		failure := wantFailure(t, name, err, test.code, shamir.NotApplied)
		// The refusal may be the trace of an earlier call that was in effect.
		if test.code == shamir.ErrAccessDenied && !strings.Contains(failure.Message, "this call has changed nothing, but an earlier one") {
			t.Errorf("%s: the error does not say what is known: %v", name, failure)
		}
	}
	ended, end := context.WithCancel(context.Background())
	end()
	err := client.ChangePassword(ended, peer.Password, freshPassword, keep)
	wantFailure(t, "a context that has ended", err, shamir.ErrCanceled, shamir.NotApplied)
	mustPing(t, client)
	wantEvents(t, server, "password")

	if err := client.Close(patient(t)); err != nil {
		t.Error(err)
	}
	err = client.ChangePassword(patient(t), peer.Password, freshPassword, keep)
	wantFailure(t, "a closed client", err, shamir.ErrClosed, shamir.NotApplied)
}

// The connection breaks before the answer. A login with the new password tells what has
// become of the change.
func TestLostAnswerToAChangeOfThePassword(t *testing.T) {
	cut := func(changes bool) func(a *peer.Asked) (any, error) {
		return func(a *peer.Asked) (any, error) {
			if a.Kind != requestPasswordVerify {
				return changePassword(a)
			}
			if changes && !a.ChangePassword(a.Members) {
				return peer.Refusal(faultAccessDenied), nil
			}
			return nil, errCut
		}
	}
	t.Run("in effect", func(t *testing.T) {
		t.Parallel()
		server, addr := serve(t, cut(true))
		client := open(t, server, addr, shamir.Password(peer.Account, peer.Password))
		if err := client.ChangePassword(patient(t), peer.Password, freshPassword, shamir.KeepActiveKeys); err != nil {
			t.Error(err)
		}
		mustPing(t, client)
		wantEvents(t, server, "password", "password changed", "password", "logout", "password")
	})
	t.Run("not in effect", func(t *testing.T) {
		t.Parallel()
		server, addr := serve(t, cut(false))
		client := open(t, server, addr, shamir.Password(peer.Account, peer.Password))
		err := client.ChangePassword(patient(t), peer.Password, freshPassword, shamir.KeepActiveKeys)
		failure := wantFailure(t, "a lost answer", err, shamir.ErrConnection, shamir.OutcomeUnknown)
		if failure.Retryable || !strings.Contains(failure.Message, "the server has refused the new password since") {
			t.Errorf("the error does not say what is known: %#v", failure)
		}
		// The client still has the old one, and its session.
		mustPing(t, client)
		wantEvents(t, server, "password", "password refused", "reconnect")
	})
}

// With the same password again a login works whether the keys were revoked or not, so it is no
// proof, and nobody asks for one.
func TestLostAnswerWithTheSamePassword(t *testing.T) {
	server, addr := serve(t, func(a *peer.Asked) (any, error) {
		if a.Kind != requestPasswordVerify {
			return changePassword(a)
		}
		return nil, errCut
	})
	client := open(t, server, addr, shamir.Password(peer.Account, peer.Password))
	err := client.ChangePassword(patient(t), peer.Password, peer.Password, shamir.RevokeActiveKeys)
	if failure := wantFailure(t, "a lost answer", err, shamir.ErrConnection, shamir.OutcomeUnknown); !strings.Contains(failure.Message, "call it again") {
		t.Errorf("the error does not say what to do: %v", failure)
	}
	wantEvents(t, server, "password")
	mustPing(t, client)
	wantEvents(t, server, "password", "reconnect")
}

// The answer comes when nobody waits for it any more. The client logs in with the new password
// all the same.
func TestLateAnswerToAChangeOfThePassword(t *testing.T) {
	reached, release, over := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	server, addr := serve(t, func(a *peer.Asked) (any, error) {
		if a.Kind != requestPasswordVerify {
			return changePassword(a)
		}
		reached <- struct{}{}
		peer.Held(release)
		defer close(over)
		return changePassword(a)
	})
	client := open(t, server, addr, shamir.Password(peer.Account, peer.Password))
	ctx, leave := context.WithCancel(patient(t))
	defer leave()
	failed := make(chan error, 1)
	go func() {
		failed <- client.ChangePassword(ctx, peer.Password, freshPassword, shamir.KeepActiveKeys)
	}()
	peer.Soon(t, "the change at the server", reached)
	leave()
	err := peer.Soon(t, "the end of the call", failed)
	wantFailure(t, "a change that nobody waits for", err, shamir.ErrCanceled, shamir.OutcomeUnknown)
	close(release)
	// Only then the client has read the answer and has left the old connection.
	peer.Soon(t, "the end of the old connection", over)
	mustPing(t, client)
	wantEvents(t, server, "password", "password changed", "password")
}

// keyring plays the login keys of the server. It has one place, for the key of peer.Server.
type keyring struct {
	pin identity.Pin
	// nonce is that of the challenge, lost cuts the connection behind the enrollment, full
	// takes no further key, and refuse is a fault for every request.
	nonce  []byte
	lost   bool
	full   bool
	refuse int

	mu     sync.Mutex
	public []byte
	view   any
	asked  []string
}

const challengeID = "challenge-1"

var challengeEnds = time.Unix(2_000_000_000, 0)

func (k *keyring) answer(a *peer.Asked) (any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.refuse != 0 {
		return peer.Refusal(k.refuse), nil
	}
	owner, isOther := peer.Member(a.Members, 0).(string)
	if !isOther {
		owner = peer.Account
	}
	public, _ := peer.Member(a.Members, 2).([]byte)
	ends := int(challengeEnds.UnixNano())
	switch a.Kind {
	case requestListKeys:
		k.asked = append(k.asked, "list of "+owner)
		// The same key was revoked once.
		revoked := keyView("kid-0", k.public, "an old one", uint64(5))
		return peer.Tree(replyKeys, peer.Tree(0, []any{revoked, k.view})), nil
	case requestBeginKey:
		label, _ := peer.Member(a.Members, 3).(string)
		k.asked = append(k.asked, "begin "+label+" for "+owner)
		if k.full {
			return peer.Refusal(faultValidation), nil
		}
		k.public, k.view = public, keyView(peer.KeyID, public, label, nil)
		return peer.Tree(replyKeyChallenge, peer.Tree(0, challengeID, 1, k.nonce, 2, ends)), nil
	case requestAddKey:
		enrollment, err := credential.OwnEnrollment(owner, k.pin)
		if err != nil {
			return nil, err
		}
		transcript, err := enrollment.Transcript([32]byte(public), credential.EnrollmentChallenge{ID: challengeID, Nonce: k.nonce, ExpiresAtNS: uint64(ends)})
		if err != nil {
			return nil, err
		}
		if signature, _ := peer.Member(a.Members, 3).([]byte); peer.Member(a.Members, 1) != any(challengeID) || !ed25519.Verify(public, transcript, signature) {
			return peer.Refusal(faultAccessDenied), nil
		}
		k.asked = append(k.asked, "add for "+owner)
		if k.lost {
			return nil, errCut
		}
		return peer.Tree(replyKeyAdded, peer.Tree(0, k.view)), nil
	}
	return nil, fmt.Errorf("the server of the test does not know the request %d", a.Kind)
}

func keyView(id string, public []byte, label string, revoked any) any {
	return peer.Tree(0, id, 1, 0, 2, public, 3, "print", 4, label, 5, 1, 6, revoked, 7, 1)
}

func (k *keyring) wantAsked(t *testing.T, want ...string) {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	if !slices.Equal(k.asked, want) {
		t.Errorf("the server was asked for %q, want %q", k.asked, want)
	}
}

// startKeyring opens a client with a password at a server that takes login keys.
func startKeyring(t *testing.T, change func(k *keyring)) (*shamir.Client, *peer.Server, *keyring) {
	t.Helper()
	k := &keyring{nonce: slices.Repeat([]byte{7}, 32)}
	server, addr := serve(t, k.answer)
	k.pin = server.Pin()
	if change != nil {
		change(k)
	}
	return open(t, server, addr, shamir.Password(peer.Account, peer.Password)), server, k
}

// asSigner counts how often a key signs. wrong changes the signature.
type asSigner struct {
	shamir.Signer
	wrong bool
	mu    sync.Mutex
	times int
}

func (s *asSigner) Sign(ctx context.Context, message []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.times++
	signature, err := s.Signer.Sign(ctx, message)
	if s.wrong && err == nil {
		signature[0]++
	}
	return signature, err
}

// A key is enrolled and used at once.
func TestEnrollKey(t *testing.T) {
	client, server, keys := startKeyring(t, nil)
	key, err := client.EnrollKey(patient(t), server.Signer(), "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if key.ID != peer.KeyID || key.Account != peer.Account || key.Label != "laptop" || key.RevokedAt != nil {
		t.Errorf("the key is %v: %+v", key, key.AuthKey)
	}
	if err := client.SetCredentials(key.Credentials()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(patient(t), admin.LogoutRequest()); err != nil {
		t.Fatal(err)
	}
	mustPing(t, client)
	keys.wantAsked(t, "begin laptop for alice", "add for alice")
	wantEvents(t, server, "password", "logout", "key")
}

// An administrator enrolls a key of somebody else, whose name is signed as the server has it.
func TestEnrollKeyForAnother(t *testing.T) {
	client, server, keys := startKeyring(t, nil)
	key, err := client.EnrollKey(patient(t), server.Signer(), "", admin.ForUser("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if key.Account != "bob" {
		t.Errorf("the key opens %q", key.Account)
	}
	if text := fmt.Sprintf("%v %+v", key, *key); strings.Count(text, `shamir.LoginKey{account: "bob", id: "kid-1", label: ""}`) != 2 {
		t.Errorf("printed as %s", text)
	}
	keys.wantAsked(t, "begin  for bob", "add for bob")
}

// The connection breaks behind the enrollment. The list of keys tells that it is there.
func TestLostAnswerToAnEnrollment(t *testing.T) {
	client, server, keys := startKeyring(t, func(k *keyring) { k.lost = true })
	key, err := client.EnrollKey(patient(t), server.Signer(), "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if key.ID != peer.KeyID || key.Account != peer.Account {
		t.Errorf("the key is %v", key)
	}
	keys.wantAsked(t, "begin laptop for alice", "add for alice", "list of alice")
}

// The account has all the keys that it may have. Whoever asks once more for one of them gets
// it, and another one is refused.
func TestEnrollmentInAFullAccount(t *testing.T) {
	client, server, keys := startKeyring(t, nil)
	first, err := client.EnrollKey(patient(t), server.Signer(), "laptop")
	if err != nil {
		t.Fatal(err)
	}
	keys.mu.Lock()
	keys.full = true
	keys.mu.Unlock()
	if again, err := client.EnrollKey(patient(t), server.Signer(), "laptop"); err != nil || again.ID != first.ID || again.Account != first.Account {
		t.Errorf("the same key again is %v, %v, want %v", again, err, first)
	}
	other, _, err := shamir.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.EnrollKey(patient(t), other, "")
	if failure := wantFailure(t, "a key too many", err, shamir.ErrValidation, shamir.NotApplied); !strings.Contains(failure.Message, "has 8 of them") {
		t.Errorf("the error does not help: %v", failure)
	}
	keys.wantAsked(t, "begin laptop for alice", "add for alice", "begin laptop for alice", "list of alice", "begin  for alice", "list of alice")
}

func TestRefusedEnrollment(t *testing.T) {
	client, server, keys := startKeyring(t, nil)
	signer := &asSigner{Signer: server.Signer()}
	_, err := client.EnrollKey(patient(t), nil, "laptop")
	wantFailure(t, "no key", err, shamir.ErrInvalid, shamir.NotApplied)
	_, err = client.EnrollKey(patient(t), signer, "two\nlines")
	wantFailure(t, "a label that is refused", err, shamir.ErrInvalid, shamir.NotApplied)
	_, err = client.EnrollKey(patient(t), signer, strings.Repeat("a", 129))
	if failure := wantFailure(t, "a label that is too long", err, shamir.ErrInvalid, shamir.NotApplied); !strings.Contains(failure.Message, "more than 128 bytes") {
		t.Errorf("the refusal does not explain the limit: %v", failure)
	}
	_, err = client.EnrollKey(patient(t), signer, "", admin.ForUser(""))
	failure := wantFailure(t, "an empty other user", err, shamir.ErrInvalid, shamir.NotApplied)
	if failure.Place != "EnrollKey: ForUser" {
		t.Errorf("the mistake is at %q", failure.Place)
	}

	set := func(change func()) {
		keys.mu.Lock()
		defer keys.mu.Unlock()
		change()
	}
	set(func() { keys.refuse = faultPermissionDenied })
	_, err = client.EnrollKey(patient(t), signer, "laptop")
	if failure := wantFailure(t, "an old login", err, shamir.ErrPermissionDenied, shamir.NotApplied); !strings.Contains(failure.Message, "five minutes") {
		t.Errorf("the error does not help: %v", failure)
	}
	// No server chooses what the key signs.
	set(func() { keys.refuse, keys.nonce = 0, []byte("sign this") })
	_, err = client.EnrollKey(patient(t), signer, "laptop")
	wantFailure(t, "a challenge of another length", err, shamir.ErrProtocol, shamir.NotApplied)
	if signer.times != 0 {
		t.Errorf("the key has signed %d times", signer.times)
	}
	set(func() { keys.nonce = slices.Repeat([]byte{8}, 32) })
	signer.wrong = true
	_, err = client.EnrollKey(patient(t), signer, "laptop")
	wantFailure(t, "a key that signs something else", err, "signer_failed", shamir.NotApplied)
	keys.wantAsked(t, "begin laptop for alice", "begin laptop for alice")
}

// The seed of a new key makes the same key again.
func TestGenerateSigner(t *testing.T) {
	signer, seed, err := shamir.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	again, err := shamir.NewSigner(seed)
	if err != nil || again.PublicKey() != signer.PublicKey() {
		t.Errorf("the seed makes another key, %v", err)
	}
	other, _, err := shamir.GenerateSigner()
	if err != nil || other.PublicKey() == signer.PublicKey() {
		t.Errorf("two keys are the same, %v", err)
	}
}

// ended is the reply to a request that has ended sessions.
func ended(count int) any { return peer.Tree(replySessionsEnded, peer.Tree(0, count)) }

// A request that ends the session of the client leaves the connection, and the next one logs
// in again: the server would not read it any more.
func TestOwnSessionThatIsEnded(t *testing.T) {
	client, server := startWithKey(t, func(a *peer.Asked) (any, error) {
		switch a.Kind {
		case requestLogout:
			return nil, a.Last(ended(3))
		case requestKick:
			if peer.Member(a.Members, 1) == nil {
				return nil, a.Last(ended(2))
			}
			return ended(1), nil
		}
		return nil, fmt.Errorf("the server of the test does not know the request %d", a.Kind)
	})
	want := []string{"key"}
	for _, test := range []struct {
		name    string
		request admin.Request
		count   uint32
		events  []string
	}{
		{"a logout", admin.LogoutRequest(), 1, []string{"logout", "key"}},
		{"a logout everywhere", admin.LogoutEverywhereRequest(), 3, []string{"key"}},
		{"the end of all own sessions", admin.KickAllSessionsRequest("Alice").Confirm(), 2, []string{"key"}},
		{"the end of another session", admin.KickSessionRequest("alice", 7).Confirm(), 1, nil},
	} {
		reply, err := client.Do(patient(t), test.request)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if got, err := shamir.Decode[receipt.SessionsEnded](reply); err != nil || got.Count != test.count {
			t.Errorf("%s: %d sessions have ended, %v, want %d", test.name, got.Count, err, test.count)
		}
		mustPing(t, client)
		want = append(want, test.events...)
		wantEvents(t, server, want...)
	}
	// After the last one nothing is left to log out from.
	if _, err := client.Do(patient(t), admin.LogoutRequest()); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(patient(t)); err != nil {
		t.Error(err)
	}
	wantEvents(t, server, append(want, "logout")...)
}

// logins are the events without the tries to continue a session that is over.
func logins(server *peer.Server) []string {
	return slices.DeleteFunc(server.Events(), func(event string) bool { return event == "reconnect refused" })
}

// These requests end the session of the client or leave it, and the reply does not say which.
// The client finds out before anything else goes over the connection.
func TestSessionThatMayHaveEnded(t *testing.T) {
	values := func(values ...any) any { return peer.Batch(peer.Tree(recordValues, peer.Tree(0, values))) }
	do := func(request func(user string) shamir.Request) func(*shamir.Client, string) error {
		return func(client *shamir.Client, user string) error {
			_, err := client.Do(patient(t), request(user))
			return err
		}
	}
	run := func(operation func(user string) query.Operation) func(*shamir.Client, string) error {
		return func(client *shamir.Client, user string) error {
			_, err := client.Run(patient(t), "app", operation(user))
			return err
		}
	}
	for name, test := range map[string]struct {
		send  func(client *shamir.Client, user string) error
		reply any
	}{
		"a revoked key": {do(func(user string) shamir.Request { return admin.RevokeAuthKeyRequest(peer.KeyID, admin.ForUser(user)) }),
			peer.Tree(replyKeyRevoked, peer.Tree(0, peer.KeyID))},
		"a session by its number": {do(func(user string) shamir.Request { return admin.KickSessionRequest(user, 7).Confirm() }), ended(1)},
		"the right of a superuser": {do(func(user string) shamir.Request { return admin.GrantSuperuserRequest(user).Confirm() }),
			peer.Tree(replySuperuserSet, peer.Tree(0, "somebody", 1, true))},
		"the right of a replicator": {do(func(user string) shamir.Request { return admin.RevokeReplicatorRequest(user).Confirm() }),
			peer.Tree(replyReplicatorSet, peer.Tree(0, "somebody", 1, false))},
		"a role":         {run(func(user string) query.Operation { return admin.GrantRole("writer", user).Confirm() }), values("writer", "somebody")},
		"a role less":    {run(func(user string) query.Operation { return admin.RevokeRole("writer", user).Confirm() }), values("writer", "somebody")},
		"a dropped user": {run(func(user string) query.Operation { return admin.DropUser(user).Confirm() }), values("somebody", true)},
	} {
		for _, way := range []struct {
			name, user string
			ends       bool
			logins     []string
		}{
			{"the own session", "ALICE", true, []string{"key", "key"}},
			{"another session", "Alice", false, []string{"key"}},
			{"another user", "bob", false, []string{"key"}},
		} {
			t.Run(name+", "+way.name, func(t *testing.T) {
				t.Parallel()
				client, server := startWithKey(t, func(a *peer.Asked) (any, error) {
					if way.ends {
						return nil, a.Last(test.reply)
					}
					return test.reply, nil
				})
				if err := test.send(client, way.user); err != nil {
					t.Fatal(err)
				}
				mustPing(t, client)
				if got := logins(server); !slices.Equal(got, way.logins) {
					t.Errorf("the server saw %q, want %q", got, way.logins)
				}
			})
		}
	}
}

// While the client finds out, others wait, and go over the next session.
func TestRequestBesideAnUnsureSession(t *testing.T) {
	reached, release := make(chan struct{}, 1), make(chan struct{})
	client, server := startWithKey(t, func(a *peer.Asked) (any, error) {
		return nil, a.Last(peer.Tree(replyKeyRevoked, peer.Tree(0, peer.KeyID)), func() {
			// The ping is here, and nothing else.
			reached <- struct{}{}
			peer.Held(release)
		})
	})
	ends := make(chan error, 2)
	go func() {
		_, err := client.Do(patient(t), admin.RevokeAuthKeyRequest(peer.KeyID))
		ends <- err
	}()
	peer.Soon(t, "the ping", reached)
	go func() { ends <- client.Ping(patient(t)) }()
	gaveUp, leave := context.WithCancel(context.Background())
	leave()
	wantFailure(t, "a request that does not wait", client.Ping(gaveUp), shamir.ErrCanceled, shamir.NotApplied)
	close(release)
	for range 2 {
		if err := peer.Soon(t, "the end of a request", ends); err != nil {
			t.Error(err)
		}
	}
	if got, want := logins(server), []string{"key", "key"}; !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

// The server answers what it has taken before the end of the session.
func TestRequestAtWorkWhenTheSessionEnds(t *testing.T) {
	reached := make(chan struct{}, 1)
	var waiting *peer.Asked
	client, server := startWithKey(t, func(a *peer.Asked) (any, error) {
		if a.Kind != requestLogout {
			// Only the goroutine of the connection is here.
			waiting = a
			reached <- struct{}{}
			return nil, nil
		}
		if err := a.Answer(ended(1)); err != nil {
			return nil, err
		}
		return nil, waiting.Last(peer.Tree(replyCancelOutcome, peer.Tree(0, 0)))
	})
	type answer struct {
		got receipt.Cancelled
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		got, err := shamir.Fetch[receipt.Cancelled](patient(t), client, "app", admin.CancelRequest(5))
		answers <- answer{got, err}
	}()
	peer.Soon(t, "the first request at the server", reached)
	if _, err := client.Do(patient(t), admin.LogoutEverywhereRequest()); err != nil {
		t.Fatal(err)
	}
	if a := peer.Soon(t, "the answer to the first request", answers); a.err != nil || a.got.Outcome != "cancelled" {
		t.Errorf("the request at work got %+v, %v", a.got, a.err)
	}
	mustPing(t, client)
	wantEvents(t, server, "key", "key")
}
