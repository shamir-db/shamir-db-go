# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db): requests, transactions,
cursors, subscriptions, the journal, accounts with login keys, migrations and the waiting for
long jobs. Work in progress: the public API may still change.

```go
client, err := shamir.Open(ctx, "shamir+tcp://db.example.com:7331",
	shamir.Password("alice", password), shamir.WithPinFile("pins.json"))
if err != nil {
	return err
}
defer client.Close(ctx)

type User struct {
	ID   value.RecordID `shamir:"_id"`
	Name string         `shamir:"name"`
	Age  int            `shamir:"age"`
}

adults, err := shamir.Fetch[[]User](ctx, client, "app",
	query.From("users").Where(query.Field("age").Gte(18)))
```

Several requests in one transaction, repeated after a conflict with another one:

```go
_, err = shamir.Transact(ctx, client, "app", func(ctx context.Context, tx *shamir.Tx) error {
	result, err := tx.Run(ctx, query.From("accounts").Where(query.Field("name").Eq("Ada")))
	if err != nil {
		return err
	}
	account, err := shamir.Decode[Account](result)
	if err != nil {
		return err
	}
	_, err = tx.Run(ctx, query.Update("accounts",
		map[string]any{"left": account.Left - 30}, query.Field("name").Eq("Ada")))
	return err
}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
```

Loops over many rows, over the changes of a table, and over what the journal has since a
version:

```go
cursor, err := client.Cursor(ctx, "app", query.From("users"), shamir.PageSize(1000))
if err != nil {
	return err
}
for user, err := range shamir.Rows[User](ctx, cursor) { ... }

users, err := client.Subscribe(ctx, "app", query.Subscribe(query.Watch("users")).Initial())
if err != nil {
	return err
}
defer users.Close(ctx)
for event, err := range users.Events(ctx) { ... }

for commit, err := range client.ChangesSince("app", position).Commits(ctx) { ... }
```

A subscription and a cursor end with an error when something of them may be missing, for
example after a lost connection. The client does not begin them anew by itself; the error and
`Position` say how a program goes on. The examples of `Client.Subscribe` show it, also for a
table that is too large for `Initial` and for a batch that runs for each change. A version that
a program stores means nothing in a repository that was dropped and made again: the example of
`Client.ChangesSince` shows how it notices that. A restart of the server changes nothing of it.

The tables and indexes of a program are numbered migrations. `Up` stands at its start, in every
copy of it: one of them applies what the database lacks, the others wait, and a migration that
was interrupted is taken up again.

```go
var schema = migrate.NewSet(
	migration.New("users", 1, "the accounts",
		ddl.CreateTable("users"),
		ddl.CreateIndex("users", "by_email", ddl.Unique(query.Field("email")))),
	migration.New("orders", 2, "", ddl.CreateTable("orders")),
)

if _, err := schema.Up(ctx, client, "app"); err != nil {
	return err
}
```

A new password, and a login key for a program that keeps no password:

```go
err = client.ChangePassword(ctx, old, fresh, shamir.KeepActiveKeys)

signer, seed, err := shamir.GenerateSigner()
if err != nil {
	return err
}
key, err := client.EnrollKey(ctx, signer, "worker 7")
if err != nil {
	return err
}
// Keep seed, key.Account and key.ID. At the next start:
signer, err = shamir.NewSigner(seed)
client, err = shamir.Open(ctx, address, shamir.Key(account, id, signer), shamir.WithPinFile("pins.json"))
```

A job that takes the server longer than a request:

```go
started, err := shamir.Fetch[receipt.BackupStarted](ctx, client, "app", admin.StartBackup("/var/backups"))
if err != nil {
	return err
}
backup, err := client.WaitBackup(ctx, "app", started.Payload.ID)
```

| Package | Has |
|---|---|
| `shamir` | the client: login, requests, results, transactions, cursors, subscriptions, the journal, password and login keys, waiting for long jobs, errors |
| `query` | builders of reads, filters, expressions, writes, calls, batches, cursors and subscriptions |
| `ddl` | builders of databases, repositories, tables, indexes, schema rules, history, functions and validators |
| `admin` | builders of users, groups, rights, replication, backup, export, activity, login keys and sessions |
| `migration` | builders of the migrations of an application, with their checksums |
| `migrate` | what applies them at the start of a program, and compares a database with them |
| `receipt` | the answers of administrative operations as Go types |
| `value` | record ids, exact decimals and other values that Go has no type for |
| `quic` | the way to a server over QUIC, a module of its own |

The address says how the server is reached:

| Address | Way |
|---|---|
| `shamir+tcp://db.example.com:7331` | TCP with TLS 1.3 |
| `shamir+ws://db.example.com:7332` | WebSocket with TLS 1.3 |
| `shamir+quic://db.example.com:7331` | QUIC, over a port of UDP; needs `quic.Transport()` |
| `shamir+tcp://127.0.0.1:7334?plain=1` | TCP without TLS, on loopback only |
| `/run/shamir.sock`, `\\.\pipe\shamir` | a Unix socket, or a named pipe on Windows |

QUIC is the module `github.com/shamir-db/shamir-db-go/quic`: a program without it downloads and
builds no QUIC library.

```go
client, err := shamir.Open(ctx, "shamir+quic://db.example.com:7331",
	shamir.Password("alice", password), shamir.WithPinFile("pins.json"), quic.Transport())
```

There is no way back to TCP by itself when UDP is blocked on the way. On Linux the library
writes one line to the log of the program when the system gives a UDP socket less memory than it
would like: raise `net.core.rmem_max` and `net.core.wmem_max`, or set
`QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING=true`. The module can be used from outside of this
repository once the main module has a release.

The first login needs the pin of the server, SHA-256 of its public key: ask its
administrator, and give it with `shamir.WithPin` beside `WithPinFile`: the file keeps it once
the login has proven it. `shamir.TrustNewServer()` accepts the first server that answers
instead, and also needs a place where the pin is kept, `WithPinFile` or `WithPins`.

Every error is a `*shamir.Error` and says whether the request is in effect: applied, not
applied, or unknown. The client repeats nothing that may have run.

Licensed under either of [Apache License 2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
