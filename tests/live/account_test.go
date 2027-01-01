package live_test

import (
	"context"
	"errors"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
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

func accountNumber(t *testing.T, owner *shamir.Client, name string) uint64 {
	t.Helper()
	users := fetch[receipt.Users](t, owner, "default", admin.ListUsers()).Users
	for _, user := range users {
		if user.Name == name {
			return user.ID
		}
	}
	t.Fatalf("the user %q is not in %v", name, users)
	return 0
}

func tableRights(t *testing.T, owner *shamir.Client, db, table string) receipt.AccessNode {
	t.Helper()
	access := fetch[receipt.AccessTree](t, owner, "default", admin.AccessTree().Database(db).Depth(3))
	for _, database := range access.Tree.Resources.Children {
		if database.Name != db {
			continue
		}
		for _, repo := range database.Children {
			if repo.Name != "main" {
				continue
			}
			for _, child := range repo.Children {
				if child.Name == table {
					return child
				}
			}
		}
	}
	t.Fatalf("table %s/main/%s is absent from access tree", db, table)
	return receipt.AccessNode{}
}

func TestGrantedRoleChangesOtherUsersRights(t *testing.T) {
	const name = "go_live_role"
	owner := openAdmin(t)
	newUser(t, owner, name)
	user := openUntilRightsChange(t, name, firstPassword)
	db := newDatabase(t, owner, "secrets")
	mustRun(t, owner, db, query.Insert("secrets", map[string]any{"value": "known"}))
	mustRun(t, owner, db, admin.Chmod(admin.Database(db), 0o755).Confirm())
	mustRun(t, owner, db, admin.Chmod(admin.Repo(db, "main"), 0o711).Confirm())
	_, err := user.Run(patient(t), db, query.From("secrets"))
	wantRefusal(t, "reading without table rights", err, shamir.ErrUnknownTable, shamir.NotApplied)

	granted := mustRun(t, owner, "default", admin.GrantRole("reader", name).Confirm())
	if got := granted.Receipt; len(got) != 2 || got["granted_role"] != "reader" || got["user"] != name {
		t.Errorf("GrantRole reply is %+v, want granted_role %q and user %q", got, "reader", name)
	}
	grantedUser := openUntilRightsChange(t, name, firstPassword)
	_, err = grantedUser.Run(patient(t), db, query.From("secrets"))
	wantRefusal(t, "a role label does not grant table rights", err, shamir.ErrUnknownTable, shamir.NotApplied)
	mustRun(t, owner, db, admin.Chown(admin.Table(db, "main", "secrets"), accountNumber(t, owner, name)).Confirm())
	ownerUser := openUntilRightsChange(t, name, firstPassword)
	if rows := mustRun(t, ownerUser, db, query.From("secrets")).Rows; len(rows) != 1 || rows[0].Fields["value"] != "known" {
		t.Errorf("the table owner reads %+v", rows)
	}
	revoked := mustRun(t, owner, "default", admin.RevokeRole("reader", name).Confirm())
	if got := revoked.Receipt; len(got) != 2 || got["revoked_role"] != "reader" || got["user"] != name {
		t.Errorf("RevokeRole reply is %+v, want revoked_role %q and user %q", got, "reader", name)
	}
	revokedUser := openClient(t, "tls", name, firstPassword)
	if rows := mustRun(t, revokedUser, db, query.From("secrets")).Rows; len(rows) != 1 || rows[0].Fields["value"] != "known" {
		t.Errorf("revoking a role label did not take away independent table rights: %+v", rows)
	}
}

func TestSuperuserRightIsSetAndRemoved(t *testing.T) {
	const name = "go_live_superuser"
	owner := openAdmin(t)
	newUser(t, owner, name)
	user := openUntilRightsChange(t, name, firstPassword)
	_, err := user.Do(patient(t), admin.StatusRequest())
	wantRefusal(t, "status without superuser", err, shamir.ErrPermissionDenied, shamir.NotApplied)
	_, err = user.Run(patient(t), "default", ddl.CreateDatabase("go_live_superuser_before"))
	wantRefusal(t, "database creation without superuser", err, shamir.ErrPermissionDenied, shamir.NotApplied)

	if _, err := owner.Do(patient(t), admin.GrantSuperuserRequest(name).Confirm()); err != nil {
		t.Fatal(err)
	}
	elevated := openUntilRightsChange(t, name, firstPassword)
	if _, err := elevated.Do(patient(t), admin.StatusRequest()); err != nil {
		t.Fatalf("status as granted superuser: %v", err)
	}
	if _, err := elevated.Run(patient(t), "default", ddl.CreateDatabase("go_live_superuser_after")); err != nil {
		t.Fatalf("database creation as superuser: %v", err)
	}
	if _, err := owner.Do(patient(t), admin.RevokeSuperuserRequest(name).Confirm()); err != nil {
		t.Fatal(err)
	}
	demoted := openClient(t, "tls", name, firstPassword)
	_, err = demoted.Do(patient(t), admin.StatusRequest())
	wantRefusal(t, "status after superuser is removed", err, shamir.ErrPermissionDenied, shamir.NotApplied)
	_, err = demoted.Run(patient(t), "default", ddl.CreateDatabase("go_live_superuser_after_revoke"))
	wantRefusal(t, "database creation after superuser is removed", err, shamir.ErrPermissionDenied, shamir.NotApplied)
	mustPingClient(t, owner)
}

func TestReplicatorRightIsSetAndRemoved(t *testing.T) {
	const name = "go_live_replicator"
	owner := openAdmin(t)
	newUser(t, owner, name)
	user := openUntilRightsChange(t, name, firstPassword)
	db := newDatabase(t, owner, "items")
	mustRun(t, owner, db, query.Insert("items", map[string]any{"value": "replicated"}))
	allowReplicationRead(t, owner, db, "items")
	refusedHello := func(client *shamir.Client) {
		t.Helper()
		reply, err := client.Do(patient(t), admin.ReplHelloRequest("go-live", "identity_fence"))
		if err != nil {
			t.Fatal(err)
		}
		repl, err := shamir.Decode[receipt.ReplResponse](reply)
		if err != nil {
			t.Fatal(err)
		}
		if repl.Variant != "error" || repl.FaultCode != int64(3) {
			t.Errorf("ReplHello refusal is %+v; want AccessDenied", repl)
		}
	}
	refusedHello(user)
	if _, err := owner.Do(patient(t), admin.GrantReplicatorRequest(name).Confirm()); err != nil {
		t.Fatal(err)
	}
	granted := openUntilRightsChange(t, name, firstPassword)
	reply, err := granted.Do(patient(t), admin.ReplHelloRequest("go-live", "identity_fence"))
	if err != nil {
		t.Fatal(err)
	}
	hello, err := shamir.Decode[receipt.ReplHello](reply)
	if err != nil {
		t.Fatal(err)
	}
	if hello.Variant != "hello" {
		t.Fatalf("ReplHello after granting replicator: %+v", hello)
	}
	found := false
	for _, repo := range hello.Repos {
		if repo.Database == db && repo.Repo == "main" && repo.CurrentVersion > 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("replicator hello does not advertise its granted database: %+v", hello.Repos)
	}
	if _, err := owner.Do(patient(t), admin.RevokeReplicatorRequest(name).Confirm()); err != nil {
		t.Fatal(err)
	}
	demoted := openClient(t, "tls", name, firstPassword)
	refusedHello(demoted)
	mustPingClient(t, owner)
}

func TestGroupChmodAndChownOnOneTable(t *testing.T) {
	const groupName = "go_live_group"
	owner := openAdmin(t)
	name := "go_live_group_user"
	newUser(t, owner, name)
	user := openClient(t, "tls", name, firstPassword)
	db := newDatabase(t, owner, "secrets")
	mustRun(t, owner, db, query.Insert("secrets", map[string]any{"value": "group-only"}))
	mustRun(t, owner, db, admin.Chmod(admin.Database(db), 0o755).Confirm())
	mustRun(t, owner, db, admin.Chmod(admin.Repo(db, "main"), 0o711).Confirm())
	created := fetch[receipt.Group](t, owner, db, admin.CreateGroup(groupName).Confirm())
	resource := admin.Table(db, "main", "secrets")
	mustRun(t, owner, db, admin.Chgrp(resource, created.ID).Confirm())
	mustRun(t, owner, db, admin.Chmod(resource, 0o740).Confirm())
	userID := accountNumber(t, owner, name)
	mustRun(t, owner, "default", admin.AddGroupMember(admin.GroupWithID(created.ID), userID).Confirm())
	if rows := mustRun(t, user, db, query.From("secrets")).Rows; len(rows) != 1 || rows[0].Fields["value"] != "group-only" {
		t.Errorf("group member reads %+v", rows)
	}
	mustRun(t, owner, "default", admin.RemoveGroupMember(admin.GroupWithID(created.ID), userID).Confirm())
	_, err := user.Run(patient(t), db, query.From("secrets"))
	wantRefusal(t, "reading after group membership is removed", err, shamir.ErrUnknownTable, shamir.NotApplied)

	mustRun(t, owner, db, admin.Chown(resource, userID).Confirm())
	mustRun(t, owner, db, admin.Chmod(resource, 0o700).Confirm())
	if rows := mustRun(t, user, db, query.From("secrets")).Rows; len(rows) != 1 {
		t.Errorf("new owner reads %+v", rows)
	}
	if rights := tableRights(t, owner, db, "secrets"); rights.Owner != userID || rights.Group == nil || *rights.Group != created.ID || rights.Mode != 0o700 {
		t.Errorf("the table rights are %+v", rights)
	}
}

func TestTxWaitVisible(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "items")
	done, err := client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
		_, err := tx.Run(ctx, query.Insert("items", map[string]any{"value": "visible"}))
		return err
	}, shamir.TxWaitVisible())
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "committed" || done.Pending || done.CommitVersion == 0 {
		t.Fatalf("visibility-wait commit is %+v", done)
	}
	other := openAdmin(t)
	if rows := mustRun(t, other, db, query.From("items")).Rows; len(rows) != 1 || rows[0].Fields["value"] != "visible" {
		t.Errorf("a new reader sees %+v", rows)
	}
}

func TestAdminCancelTxOwnerError(t *testing.T) {
	const ownerName = "go_live_cancel_tx_owner"
	adminClient := openAdmin(t)
	newUser(t, adminClient, ownerName)
	owner := openClient(t, "tls", ownerName, firstPassword)
	db := newDatabase(t, adminClient, "items")
	for _, resource := range []admin.Resource{admin.Database(db), admin.Repo(db, "main"), admin.Table(db, "main", "items")} {
		mustRun(t, adminClient, db, admin.Chmod(resource, 0o777).Confirm())
	}
	tx, err := owner.Begin(patient(t), db)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(patient(t))
	if _, err := tx.Run(patient(t), query.Insert("items", map[string]any{"value": ownerName})); err != nil {
		t.Fatal(err)
	}
	if got := fetch[receipt.Cancelled](t, adminClient, db, admin.CancelTx(tx.ID())); got.Outcome != "cancelled" {
		t.Fatalf("admin CancelTx outcome is %q, want cancelled", got.Outcome)
	}
	_, err = tx.Commit(patient(t))
	wantRefusal(t, "the owner's commit after admin CancelTx", err, shamir.ErrTransactionNotFound, shamir.NotApplied)
	if rows := mustRun(t, owner, db, query.From("items")).Rows; len(rows) != 0 {
		t.Errorf("the canceled transaction left %+v", rows)
	}
}

func TestAdminCancelCursorOwnerError(t *testing.T) {
	const ownerName = "go_live_cancel_cursor_owner"
	adminClient := openAdmin(t)
	newUser(t, adminClient, ownerName)
	owner := openClient(t, "tls", ownerName, firstPassword)
	db := newDatabase(t, adminClient, "items")
	for _, resource := range []admin.Resource{admin.Database(db), admin.Repo(db, "main"), admin.Table(db, "main", "items")} {
		mustRun(t, adminClient, db, admin.Chmod(resource, 0o777).Confirm())
	}
	mustRun(t, adminClient, db, query.Insert("items", map[string]any{"value": ownerName}, map[string]any{"value": "another"}))
	cursor, err := owner.Cursor(patient(t), db, query.From("items").OrderBy(query.Field("value").Asc()), shamir.PageSize(1))
	if err != nil {
		t.Fatal(err)
	}
	activities := fetch[receipt.Activities](t, owner, db, admin.ListActivity(admin.Own, admin.Cursors)).Page.Rows
	var cursorID uint64
	for _, activity := range activities {
		if activity.Table == "items" && activity.Cursor != 0 {
			cursorID = activity.Cursor
		}
	}
	if cursorID == 0 {
		t.Fatalf("the open cursor is absent from activity: %+v", activities)
	}
	if got := fetch[receipt.Cancelled](t, adminClient, db, admin.CancelCursor(cursorID)); got.Outcome != "cancelled" {
		t.Fatalf("admin CancelCursor outcome is %q, want cancelled", got.Outcome)
	}
	rows := make([]shamir.Row, 0, 1)
	var rowsErr error
	for row, err := range cursor.Rows(patient(t)) {
		if err != nil {
			rowsErr = err
			break
		}
		rows = append(rows, row)
	}
	if len(rows) != 1 || !errors.Is(rowsErr, shamir.ErrCursorNotFound) {
		t.Errorf("the canceled cursor returned %d rows and error %v, want its first row then cursor_not_found", len(rows), rowsErr)
	}
}
