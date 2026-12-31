# Users and rights

A server begins with one user, the administrator `admin`, who may do everything. Give each
program a user of its own with the rights that it needs.

## A user who may only read one table

Rights work as in a Unix file system: a database, a repository and a table each have an owner, a
group, and three digits of what the owner, the group and everybody else may do. A new one is
`0o700`, for its owner alone.

| Digit | On a table | On a database or a repository |
|---|---|---|
| 4 | read | send requests to it, see what is in it |
| 2 | write; changing and removing also need 4 | – |
| 1 | – | pass through to what is in it |

What makes or removes a database, a repository, a table or an index is for a superuser, whatever
the digits say, and so are the rights themselves. The owner of a database may only let a
[migration](schema.md#migrations-at-the-start-of-a-program) make tables and indexes in it, and
change the rules of his tables.

Rights and groups name a user by his number, which this function finds:

```go
// numberOf is the number of a user, by which rights and groups name him.
func numberOf(ctx context.Context, client *shamir.Client, name string) (uint64, error) {
	list, err := shamir.Fetch[receipt.Users](ctx, client, "default", admin.ListUsers())
	if err != nil {
		return 0, err
	}
	for _, user := range list.Users {
		if user.Name == name {
			return user.ID, nil
		}
	}
	return 0, fmt.Errorf("there is no user %q", name)
}
```

```go
// A user for the program that prints the reports.
_, err := client.Do(ctx, admin.CreateScramUserRequest("reports", password).Confirm())
if err != nil {
	return err
}
number, err := numberOf(ctx, client, "reports")
if err != nil {
	return err
}
group, err := shamir.Fetch[receipt.Group](ctx, client, db, admin.CreateGroup("readers").Confirm())
if err != nil {
	return err
}

// The group may read the orders, and pass through what they are in.
orders := admin.Table(db, "main", "orders")
for _, op := range []query.Operation{
	admin.AddGroupMember(admin.GroupNamed("readers"), number).Confirm(),
	admin.Chgrp(admin.Database(db), group.ID).Confirm(),
	admin.Chmod(admin.Database(db), 0o750).Confirm(),
	admin.Chgrp(admin.Repo(db, "main"), group.ID).Confirm(),
	admin.Chmod(admin.Repo(db, "main"), 0o710).Confirm(),
	admin.Chgrp(orders, group.ID).Confirm(),
	admin.Chmod(orders, 0o740).Confirm(),
} {
	if _, err := client.Run(ctx, db, op); err != nil {
		return err
	}
}

reports, err := shamir.Open(ctx, address, shamir.Password("reports", password), shamir.WithPin(pin))
if err != nil {
	return err
}
defer reports.Close(ctx)
read, err := reports.Run(ctx, db, query.From("orders"))
if err != nil {
	return err
}
fmt.Println("orders for the report:", len(read.Rows))
_, err = reports.Run(ctx, db, query.Delete("orders", query.Field("state").Eq("paid")))
fmt.Println("may not remove them:", errors.Is(err, shamir.ErrAccessDenied))
```

```text
orders for the report: 4
may not remove them: true
```

`admin.CreateScramUserRequest` sends the password to the server, unlike a login and a change of
the password. So let the user change it, or let the program make
[a login key](#a-login-key-in-the-place-of-a-password): then nobody but him knows what he logs in
with.

A program that manages its own tables gets the whole database instead: `admin.Chown` makes its
user the owner of the database and of the repository, as in the [first steps](../first-steps.md).
`admin.GrantSuperuserRequest` makes another superuser.

## Change the password

A user changes his own. Here `clerk` is a client that he has opened, `former` his password until
now, and `next` the new one:

```go
// The program has stored next already, beside former.
if err = clerk.ChangePassword(ctx, former, next, shamir.KeepActiveKeys); err != nil {
	return err
}
// This client goes on. Every other program of the account needs the new password.
fmt.Println("still here:", clerk.Ping(ctx) == nil)
_, err = shamir.Open(ctx, address, shamir.Password("clerk", former), shamir.WithPin(pin))
fmt.Println("the old one is refused:", errors.Is(err, shamir.ErrLoginRefused))
```

```text
still here: true
the old one is refused: true
```

**Store the new password before the call, and keep the former one until you know.** Without an error
the new one is in effect, and with `NotApplied` still the former one. With `OutcomeUnknown` nobody
knows, not even the client, which keeps the former one: log in with the new one, and when that
works, it is in effect. When it does not, make the same call again. Whoever throws one of the two
away too early may have locked himself out, until an administrator gives him a login key.

A password has 12 characters at least. The server gets neither of the two and ends every session
of the account. `shamir.RevokeActiveKeys` takes the login keys away too, for the case that
somebody else may have had access. A program that runs with the former password gets the new one
by `Client.SetCredentials`: see
[When the login is refused](../program/goroutines.md#when-the-login-is-refused).

An administrator can not set the password of another user, and neither can he see it. He helps
somebody who has lost his with a login key: `Client.EnrollKey` with `admin.ForUser`.

## A login key in the place of a password

A program should not keep a password. It makes a key, lets the server know it once, and logs in
with it from then on. Only the program ever has the key itself, and a change of the password does
not stop the program, unless the keys are taken away with it. Here `worker` is a client that has
logged in with the password for the last time:

```go
signer, seed, err := shamir.GenerateSigner()
if err != nil {
	return err
}
// Here the program stores seed, where nobody else can read it.
key, err := worker.EnrollKey(ctx, signer, "worker 7")
if err != nil {
	return err
}
// And here key.Account and key.ID.

// The next start of the program needs no password.
signer, err = shamir.NewSigner(seed)
if err != nil {
	return err
}
again, err := shamir.Open(ctx, address, shamir.Key(key.Account, key.ID, signer), shamir.WithPin(pin))
if err != nil {
	return err
}
defer again.Close(ctx)
fmt.Println("logged in as", again.Session().Account)
```

```text
logged in as worker
```

The seed is stored before the server hears of the key: when the answer is lost, the server may have
the key already, and without the seed nobody could ever use it. The call may be repeated with the
same signer, and gives the same key.

The server takes requests about login keys only in the first five minutes after a login, so a
program that has run for longer opens another client for that. An account has 8 keys at most;
`admin.ListAuthKeysRequest` lists them and `admin.RevokeAuthKeyRequest` ends one, with all
sessions that it has opened. A key in an agent or in a hardware module is a type of yours with
the two methods of `shamir.Signer`.

## Who is there, and how to end it

```go
list, err := shamir.Fetch[receipt.Activities](ctx, client, db, admin.ListActivity(admin.Everybody, admin.Sessions))
if err != nil {
	return err
}
for _, session := range list.Page.Rows {
	if session.User != "visitor" || session.Session == nil {
		continue
	}
	_, err := client.Do(ctx, admin.KickSessionRequest(session.User, *session.Session).Confirm())
	if err != nil {
		return err
	}
	fmt.Println("a session of", session.User, "has ended")
}
```

```text
a session of visitor has ended
```

[Administrative receipt times](../data/values.md#administrative-receipt-times).

A program that still has the right password or key logs in again. To keep it out, an administrator
revokes the key, by `admin.RevokeAuthKeyRequest` with `admin.ForUser`, or removes the user, by
`admin.DropUser`. A user who owns something, such as the database of the first steps, stays until
`admin.Chown` has given all of it to somebody else: before that the error is `ErrValidation`. The
password only the user himself changes.

## The pin of the server

The pin is SHA-256 of the public key of the server. At every login the server proves possession of
that key, and the password itself is never sent. A certificate is not looked at, unless
`shamir.WithRoots` asks for it. A pin proves identity but does not encrypt `plain=1`: a live relay
can read or change traffic. On a shared host use TLS, or a local socket in a directory only the
server's user can write.

A DNS name may end in a dot, for example `db.example.com.`; the client removes that final dot.
A running client remembers a key it has proved even if its pin-store entry is lost.

| Give the pin by | When |
|---|---|
| `?pin=` in the address, or `shamir.WithPin` | the program has it in its configuration |
| `shamir.WithPinFile` | several programs of a host share a file; `shamir.WithPin` beside it fills it the first time |
| `shamir.WithPins` | your own store of secrets keeps it |
| `shamir.TrustNewServer`, beside `shamir.WithPinFile` or `shamir.WithPins` | nobody can tell it: the first server that answers is believed and remembered. Nothing protects this first connection against somebody in its place |

Without any of these a login is refused with `ErrUnknownServer`, and the error has the pin that
was shown, in `Error.ServerPin`: ask the administrator whether it is the right one.

| Later the error is | Because |
|---|---|
| `ErrPinRotated` | the server has another key, and its former one has signed the change: mostly the administrator has changed it. `Error.ServerPin` is the new pin: ask him, and put it in the place of the former one. The error does not carry the signed transition deadline; to see it, retry with `shamir.TrustRotation` and inspect `Client.Session().Change.Until`. With `shamir.TrustRotation` the client follows such a change by itself |
| `ErrPinMismatch` | it is another server, or somebody in its place; or the key was changed without the former one, or longer ago than the change is told. The administrator has the right pin |
