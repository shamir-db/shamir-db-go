# Guide to the Go client of ShamirDB

[ShamirDB](https://github.com/shamir-db/shamir-db) is a document database: one server program
that keeps records with any fields, with transactions, indexes and live updates. There is no
SQL. A program builds its queries from Go values and sends them over one connection.

This guide is for readers who know Go and SQL and have not seen ShamirDB. Begin with
[First steps](first-steps.md); it takes you from nothing to a program that writes and reads.
After that each page stands alone.

| I want to | Page |
|---|---|
| start a server and write the first program | [First steps](first-steps.md) |
| write, read, change and remove records | [Reading and writing](data/read-and-write.md) |
| use structs as records, and keep numbers exact | [Values and types](data/values.md) |
| do several things in one request, or join two tables | [Batches and references](data/batches.md) |
| change several records together | [Transactions and conflicts](data/transactions.md) |
| read a table that is too large for one answer | [Large tables](data/large-tables.md) |
| be told when data changes | [Following changes](data/changes.md) |
| know what to do with an error | [Errors and outcomes](program/errors.md) |
| bound how long a request may take | [Limits and deadlines](program/limits.md) |
| use the client in a server program | [One client for many goroutines](program/goroutines.md) |
| write a request as JSON for another tool | [Requests as JSON](program/named-form.md) |
| make tables, indexes and rules, and ship them with a program | [Tables, indexes and migrations](server/schema.md) |
| make users, give rights, use login keys | [Users and rights](server/users.md) |
| wait for a backup or for an index | [Long jobs](server/jobs.md) |
| read the log of the server, or who has done what | [Log, audit log and metrics](server/observe.md) |

Every type and function is described in the documentation of the packages, which
[pkg.go.dev](https://pkg.go.dev/github.com/shamir-db/shamir-db-go) shows, and `go doc` too.

## How ShamirDB is built up

A server has databases, a database has repositories, a repository has tables, and a table has
records. The repository has no counterpart in SQL: it is the part of a database that has its own
transactions and its own journal of changes. Most databases have a single one, `main`, and
whatever names no repository means that one.

| SQL | ShamirDB |
|---|---|
| table with columns | table; each record may have other fields |
| row | record, a document: values, lists and objects in objects |
| primary key | the record id, which the server gives; for a key of your own make a unique index |
| `SELECT`, `INSERT`, `UPDATE`, `DELETE` | `query.From`, `query.Insert`, `query.Update`, `query.Delete` |
| `INSERT … ON CONFLICT` | `query.Upsert`, `query.InsertOp.OnConflictSelect` |
| `JOIN` | two reads in one batch, the second one with the result of the first |
| `CHECK`, `NOT NULL`, `REFERENCES` | rules of the table, `ddl.Rule` |

## How a server is reached

The address that `shamir.Open` takes says the way too:

| Address | Way |
|---|---|
| `shamir+tcp://db.example.com:7331` | TCP with TLS |
| `shamir+ws://db.example.com:7332` | WebSocket with TLS |
| `shamir+quic://db.example.com:7331` | QUIC, over UDP; needs the option `quic.Transport()` |
| `shamir+tcp://127.0.0.1:7334?plain=1` | TCP without TLS, only on literal loopback IP addresses |
| `/run/shamir.sock` or `\\.\pipe\shamir` | a Unix socket, or a named pipe on Windows |

`plain=1` has no encryption: a live relay can read or change traffic. On a shared host, use TLS or a local socket in a directory only the server's user can write.

An account may stand in it, `shamir+tcp://alice@db.example.com:7331`, and so may the
[pin of the server](server/users.md#the-pin-of-the-server). All ways can do the same.

QUIC is a module of its own, `github.com/shamir-db/shamir-db-go/quic`, so that a program without it
has no QUIC library; the [README](../README.md) of the repository shows how it is used. It can not
be fetched yet: that needs a first version of this client.

## The shop of the examples

In the examples `client` is an open `*shamir.Client` of an administrator, `ctx` a
`context.Context`, and `db` the name of a database. `address` and `pin` are those of the server,
and `password` is what a program gets from outside, for example from its environment, and never
has in its source. The database is a small shop:

| Table | Records |
|---|---|
| `users` | Ada, 37, ada@example.com; Bo, 40, bo@example.com; Kim, 12, kim@example.com |
| `orders` | 1 of Ada, 30, open; 2 of Kim, 20, paid; 3 of Bo, 50, open; 4 of Ada, 45, paid |
| `products`, `notes` | none |

The field `email` has a unique index. Two types read the records:

```go
type User struct {
	ID    value.RecordID `shamir:"_id"`
	Name  string         `shamir:"name"`
	Email string         `shamir:"email"`
	Age   int            `shamir:"age"`
}

type Order struct {
	Number int    `shamir:"number"`
	User   string `shamir:"user"`
	Total  int    `shamir:"total"`
	State  string `shamir:"state"`
}
```

Each example is the body of a function that returns an error. Every one of them runs against a
real server before a change of this repository is merged, and what a page says that it prints
is what it has printed there. The sources are in [examples](examples).
