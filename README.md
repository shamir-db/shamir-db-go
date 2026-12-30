# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db). Work in progress: requests
and their results work; transactions of several requests and cursors have no types of their
own yet, and subscriptions are refused.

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

| Package | Has |
|---|---|
| `shamir` | the client: login, requests, results, errors |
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
