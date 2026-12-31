# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db), a document database with
transactions, indexes and live updates. Work in progress: the public API may still change.

```sh
go get github.com/shamir-db/shamir-db-go
```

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
| `admin` | builders of users, groups, rights, replication, backup, export, activity, login keys and sessions |
| `migration` | builders of the migrations of an application, with their checksums |
| `migrate` | what applies them at the start of a program, and compares a database with them |
| `receipt` | the answers of administrative operations as Go types |
| `value` | record ids, exact decimals and other values that Go has no type for |

The client reaches a server over TCP with TLS, native WebSocket, TCP without TLS on the same host,
a Unix socket or a Windows named pipe. QUIC comes as a module of its own, so that whoever does not
use it does not download it.

Licensed under either of [Apache License 2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
