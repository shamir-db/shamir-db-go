# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db), a document database with
transactions, indexes and live updates. Work in progress: the public API may still change.

```sh
go get github.com/shamir-db/shamir-db-go
```

CI tests the Go modules on Linux and Windows with Go 1.26 and Go 1.27. It does not run
benchmarks; the small request-path benchmarks (named-form building and wire encoding) are
available with `go test ./tests/query -run='^$' -bench='^BenchmarkSmallRequest$'`.

**[The guide](docs/README.md)** begins with [First steps](docs/first-steps.md): from nothing to a
server on your computer and a program that writes and reads. After that there is a page for each
thing that a program does, from [transactions](docs/data/transactions.md) and
[following changes](docs/data/changes.md) to [migrations at its start](docs/server/schema.md) and
[errors](docs/program/errors.md).

A read is a value that the compiler checks, and its answer a Go type:

```go
adults, err := shamir.Fetch[[]User](ctx, client, db, query.From("users").
	Where(query.Field("age").Gte(18)).
	OrderBy(query.Field("name").Asc()).
	Limit(10))
if err != nil {
	return err
}
```

One client is for the whole program and all of its goroutines. Every error is a `*shamir.Error` and
says whether the request is in effect: applied, not applied, or unknown. The client repeats
nothing that may have run.

| Package | Has |
|---|---|
| `shamir` | the client: login, requests, results, transactions, cursors, subscriptions, the journal, password and login keys, waiting for long jobs, errors |
| `query` | builders of reads, filters, expressions, writes, calls, batches, cursors and subscriptions |
| `ddl` | builders of databases, repositories, tables, indexes, schema rules, history, functions and validators |
| `admin` | builders of users, groups, rights, replication, backup, export, activity, login keys, sessions, logs and metrics |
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
| `shamir+tcp://127.0.0.1:7334?plain=1` | TCP without TLS, only on literal loopback IP addresses |
| `/run/shamir.sock`, `\\.\pipe\shamir` | a Unix socket, or a named pipe on Windows |

`plain=1` has no encryption: a live relay can read or change traffic. On a shared host, use TLS or a local socket in a directory only the server's user can write.

QUIC is the module `github.com/shamir-db/shamir-db-go/quic`: a program without it downloads and
builds no QUIC library. The address has its scheme, and the client its option:

```go
client, err := shamir.Open(ctx, address,
	shamir.Password("admin", password), shamir.WithPin(pin), quic.Transport())
if err != nil {
	return err
}
```

There is no way back to TCP by itself when UDP is blocked on the way. On Linux the library
writes one line to the log of the program when the system gives a UDP socket less memory than it
would like: raise `net.core.rmem_max` and `net.core.wmem_max`, or set
`QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING=true`. The module can be used from outside of this
repository once the main module has a release.

Licensed under either of [Apache License 2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
