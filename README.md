# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db). Work in progress: requests
and their results work; transactions of several requests, cursors and subscriptions have no
types of their own yet.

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
| `query` | builders of reads, filters, expressions, writes, calls and batches |
| `receipt` | the answers of administrative operations as Go types |
| `value` | record ids, exact decimals and other values that Go has no type for |

The first login needs the pin of the server, SHA-256 of its public key: ask its
administrator, or accept the first server that answers with `shamir.TrustNewServer()`.

Every error is a `*shamir.Error` and says whether the request is in effect: applied, not
applied, or unknown. The client repeats nothing that may have run.

Licensed under either of [Apache License 2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
