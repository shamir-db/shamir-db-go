package live_test

import (
	"errors"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/receipt"
)

const (
	firstPassword  = "the first long password"
	secondPassword = "the second long password"
)

// newUser makes a user that has no rights.
func newUser(t *testing.T, owner *shamir.Client, name string) {
	t.Helper()
	if _, err := owner.Do(patient(t), admin.CreateScramUserRequest(name, firstPassword).Confirm()); err != nil {
		t.Fatalf("the user %s: %v", name, err)
	}
}

// openWith opens a client that may be refused, or whose session somebody else ends: then
// nobody is there to confirm its logout.
func openWith(t *testing.T, transport string, with shamir.Credentials) (*shamir.Client, error) {
	t.Helper()
	client, err := shamir.Open(patient(t), theServer(t).Endpoints()[transport].String(), with,
		shamir.WithPins(&knownServers), shamir.TrustNewServer())
	if err == nil {
		t.Cleanup(func() { _ = client.Close(patient(t)) })
	}
	return client, err
}

// pingUntil asks until the answer is an error with this code, or none for an empty code. A
// session that somebody else has ended is noticed by the request that meets its end.
func pingUntil(t *testing.T, client *shamir.Client, code shamir.Code) {
	t.Helper()
	for end := time.Now().Add(patience); ; time.Sleep(10 * time.Millisecond) {
		err := client.Ping(patient(t))
		switch {
		case err == nil && code == "", err != nil && code != "" && errors.Is(err, code):
			return
		case time.Now().After(end):
			t.Fatalf("the last answer is %v, want %q", err, code)
		}
	}
}

func mustPingClient(t *testing.T, client *shamir.Client) {
	t.Helper()
	if err := client.Ping(patient(t)); err != nil {
		t.Errorf("a ping: %v", err)
	}
}

// The proof of the old password is bound to the connection, so each transport has its turn.
func TestChangeOfThePassword(t *testing.T) {
	owner := openAdmin(t)
	for transport := range theServer(t).Endpoints() {
		t.Run(transport, func(t *testing.T) {
			name := "go_changes_" + transport
			newUser(t, owner, name)
			client, other := openClient(t, transport, name, firstPassword), openClient(t, transport, name, firstPassword)

			err := client.ChangePassword(patient(t), "a wrong old password", secondPassword, shamir.KeepActiveKeys)
			wantRefusal(t, "a wrong old password", err, shamir.ErrAccessDenied, shamir.NotApplied)
			mustPingClient(t, client)

			if err := client.ChangePassword(patient(t), firstPassword, secondPassword, shamir.KeepActiveKeys); err != nil {
				t.Fatal(err)
			}
			// This client goes on, the other one has only the old password.
			mustPingClient(t, client)
			pingUntil(t, other, shamir.ErrLoginRefused)
			_, err = openWith(t, transport, shamir.Password(name, firstPassword))
			wantRefusal(t, "a login with the old password", err, shamir.ErrLoginRefused, shamir.NotApplied)
			another, err := openWith(t, transport, shamir.Password(name, secondPassword))
			if err != nil {
				t.Fatal(err)
			}
			mustPingClient(t, another)

			// The new one can be changed too, in the session that has begun with it.
			if err := client.ChangePassword(patient(t), secondPassword, firstPassword, shamir.RevokeActiveKeys); err != nil {
				t.Error(err)
			}
			mustPingClient(t, client)
		})
	}
}

// keysOf lists the login keys of an account that are in use.
func keysOf(t *testing.T, client *shamir.Client, options ...admin.KeyOption) (ids []string) {
	t.Helper()
	reply, err := client.Do(patient(t), admin.ListAuthKeysRequest(options...))
	if err != nil {
		t.Fatal(err)
	}
	list, err := shamir.Decode[receipt.AuthKeys](reply)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range list.Keys {
		if key.RevokedAt == nil {
			ids = append(ids, key.ID)
		}
	}
	return ids
}

// A key is enrolled, used by another program that only has its seed, and revoked.
func TestLoginKeyOfAUser(t *testing.T) {
	const name = "go_keys"
	owner := openAdmin(t)
	newUser(t, owner, name)
	client := openClient(t, "tls", "Go_Keys", firstPassword)
	signer, seed, err := shamir.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	key, err := client.EnrollKey(patient(t), signer, "go live test")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := client.EnrollKey(patient(t), signer, "the same once more"); err != nil || again.ID != key.ID {
		t.Errorf("a second enrollment gives %v, %v, want %v", again, err, key)
	}
	if ids := keysOf(t, client); len(ids) != 1 || ids[0] != key.ID || key.Account != name {
		t.Errorf("the keys of the user are %q, want %v", ids, key)
	}
	again, err := shamir.NewSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	byKey, err := openWith(t, "websocket", shamir.Key(name, key.ID, again))
	if err != nil {
		t.Fatal(err)
	}
	mustPingClient(t, byKey)

	// A program with a key keeps it when the password changes.
	if err := byKey.ChangePassword(patient(t), firstPassword, secondPassword, shamir.KeepActiveKeys); err != nil {
		t.Fatal(err)
	}
	mustPingClient(t, byKey)
	if err := client.SetCredentials(key.Credentials()); err != nil {
		t.Fatal(err)
	}
	pingUntil(t, client, "")

	byPassword := openClient(t, "tls", name, secondPassword)
	if _, err := byPassword.Do(patient(t), admin.RevokeAuthKeyRequest(key.ID)); err != nil {
		t.Fatal(err)
	}
	// It ends the sessions that the key has opened, and no others.
	pingUntil(t, byKey, shamir.ErrLoginRefused)
	pingUntil(t, client, shamir.ErrLoginRefused)
	_, err = openWith(t, "tls", key.Credentials())
	wantRefusal(t, "a login with the revoked key", err, shamir.ErrLoginRefused, shamir.NotApplied)
	mustPingClient(t, byPassword)
	if ids := keysOf(t, byPassword); len(ids) != 0 {
		t.Errorf("the keys of the user are %q", ids)
	}

	// A session that revokes its own key ends with it. The next request does not go over the
	// dead connection.
	if signer, _, err = shamir.GenerateSigner(); err != nil {
		t.Fatal(err)
	}
	if key, err = byPassword.EnrollKey(patient(t), signer, "for its own end"); err != nil {
		t.Fatal(err)
	}
	last, err := openWith(t, "tls", key.Credentials())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := last.Do(patient(t), admin.RevokeAuthKeyRequest(key.ID)); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "a request after the end of the own key", last.Ping(patient(t)), shamir.ErrLoginRefused, shamir.NotApplied)
}

// An administrator gives a key to a user who has lost his password. A user gives none to
// others.
func TestLoginKeyForAnotherUser(t *testing.T) {
	const name = "go_lost"
	owner := openAdmin(t)
	newUser(t, owner, name)
	signer, _, err := shamir.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	client := openClient(t, "tls", name, firstPassword)
	_, err = client.EnrollKey(patient(t), signer, "", admin.ForUser(superuser))
	wantRefusal(t, "a key for the administrator", err, shamir.ErrPermissionDenied, shamir.NotApplied)

	key, err := owner.EnrollKey(patient(t), signer, "by the administrator", admin.ForUser(name))
	if err != nil {
		t.Fatal(err)
	}
	if ids := keysOf(t, owner, admin.ForUser(name)); len(ids) != 1 || ids[0] != key.ID {
		t.Errorf("the keys of the user are %q, want %v", ids, key)
	}
	byKey, err := openWith(t, "tls", key.Credentials())
	if err != nil {
		t.Fatal(err)
	}
	mustPingClient(t, byKey)
}

func endedBy(t *testing.T, client *shamir.Client, request admin.Request) uint32 {
	t.Helper()
	reply, err := client.Do(patient(t), request)
	if err != nil {
		t.Fatalf("%v: %v", request, err)
	}
	ended, err := shamir.Decode[receipt.SessionsEnded](reply)
	if err != nil {
		t.Fatal(err)
	}
	return ended.Count
}

func TestSessionsThatAreEnded(t *testing.T) {
	const name = "go_sessions"
	owner := openAdmin(t)
	newUser(t, owner, name)
	first, second := openClient(t, "tls", name, firstPassword), openClient(t, "plain", name, firstPassword)

	// A client that ends its own session goes on at once with another one.
	if count := endedBy(t, first, admin.LogoutRequest()); count != 1 {
		t.Errorf("the logout has ended %d sessions", count)
	}
	mustPingClient(t, first)
	if count := endedBy(t, first, admin.LogoutEverywhereRequest()); count != 2 {
		t.Errorf("the logout everywhere has ended %d sessions, want 2", count)
	}
	mustPingClient(t, first)
	pingUntil(t, second, "")

	// A user sees his own sessions, and the administrator ends one of them by its number.
	own := fetch[receipt.Activities](t, first, "default", admin.ListActivity(admin.Own, admin.Sessions)).Page.Rows
	if len(own) != 2 || own[0].User != name || own[0].Session == nil {
		t.Fatalf("the sessions of the user are %+v", own)
	}
	if count := endedBy(t, owner, admin.KickSessionRequest(name, *own[0].Session).Confirm()); count != 1 {
		t.Errorf("%d sessions have ended", count)
	}
	pingUntil(t, first, "")
	pingUntil(t, second, "")
	if count := endedBy(t, owner, admin.KickAllSessionsRequest(name).Confirm()); count != 2 {
		t.Errorf("%d sessions have ended, want 2", count)
	}
	pingUntil(t, first, "")
	pingUntil(t, second, "")
	_, err := first.Do(patient(t), admin.KickAllSessionsRequest(superuser).Confirm())
	wantRefusal(t, "the end of the sessions of the administrator", err, shamir.ErrPermissionDenied, shamir.NotApplied)
	mustPingClient(t, owner)
}
