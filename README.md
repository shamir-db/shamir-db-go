# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db). Work in progress: requests,
transactions, cursors, the journal and subscriptions work; the change of a password and the
enrolment of login keys have no methods yet.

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

| Package | Has |
|---|---|
| `shamir` | the client: login, requests, results, transactions, cursors, subscriptions, the journal, errors |
| `query` | builders of reads, filters, expressions, writes, calls, batches, cursors and subscriptions |
| `ddl` | builders of databases, repositories, tables, indexes, schema rules, history, functions and validators |
| `admin` | builders of users, groups, rights, replication, backup, export, activity, login keys and sessions |
| `migration` | builders of the migrations of an application, with their checksums |
| `receipt` | the answers of administrative operations as Go types |
| `value` | record ids, exact decimals and other values that Go has no type for |

The first login needs the pin of the server, SHA-256 of its public key: ask its
administrator, and give it with `shamir.WithPin` beside `WithPinFile`: the file keeps it once
the login has proven it. `shamir.TrustNewServer()` accepts the first server that answers
instead, and also needs a place where the pin is kept, `WithPinFile` or `WithPins`.

Every error is a `*shamir.Error` and says whether the request is in effect: applied, not
applied, or unknown. The client repeats nothing that may have run.

Licensed under either of [Apache License 2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
