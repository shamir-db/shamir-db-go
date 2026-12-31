# Limits and deadlines

## How long the program waits

The context of a call bounds how long it waits:

```go
soon, cancel := context.WithTimeout(ctx, 0) // too short on purpose
defer cancel()
_, err := client.Run(soon, db, query.From("orders"))
fmt.Println(errors.Is(err, shamir.ErrCanceled), errors.Is(err, context.DeadlineExceeded))
```

```text
true true
```

The end of the context ends the waiting, not the work: what the server has begun it carries out.
So a write that is given up has `OutcomeUnknown`, see
[Errors and outcomes](errors.md#when-nobody-knows). A context without a deadline gets 35 seconds;
an operation that the server runs to its end whatever it takes, such as the build of an index or
a migration, gets none.

## The limits of a client

```go
robot, err := shamir.Open(ctx, address, shamir.Password("robot", password), shamir.WithPin(pin),
	shamir.WithLimits(shamir.Limits{
		Request: 5 * time.Second, // when the context has no deadline
		Retries: 5,               // of what certainly did not run and can succeed later
	}))
if err != nil {
	return err
}
defer robot.Close(ctx)
fmt.Println("the server answers:", robot.Ping(context.Background()) == nil)
```

```text
the server answers: true
```

| Field of `shamir.Limits` | Bounds | Without it |
|---|---|---|
| `Connect` | the opening of a connection | 10 seconds |
| `Login` | opening the connection and the exchange before writing the password proof | 30 seconds |
| `Request` | a request whose context has no deadline | 35 seconds |
| `Write` | the writing of one request | 30 seconds |
| `Quiet` | how long the server may say nothing before it is asked for a sign of life | a minute |
| `Answer` | how long that sign may take | 20 seconds |
| `Requests` | the requests at work at once, one of them for the client itself | 32 |
| `Retries` | the repetitions of what certainly did not run | 0 |

A separate 45-second deadline starts before writing the password proof and covers that write and
the server's response. This is not the `Answer` limit, which bounds replies to pings; the extra
time lets the server finish a delayed refusal without making the client send the password again.

The same holds while the server is away: a request ends with its context, or after 35 seconds,
see [When the connection breaks](goroutines.md#when-the-connection-breaks). A program that would
rather fail fast gives its calls short deadlines.

`Retries` does not count what the server refuses because the client sends more requests than it
takes in a second. The client waits then and sends them again, until their contexts end:
[Many at once](goroutines.md#many-at-once).

## The limits of a batch

The server stops a batch that takes too much. The batch may ask for other limits than the usual
ones:

```go
results, err := client.Execute(ctx, db, query.NewBatch().
	Limits(query.MaxExecutionTime(50*time.Second), query.MaxResultSize(15<<20)).
	Add("orders", query.From("orders")))
if err != nil {
	return err
}
fmt.Println(len(results.Get("orders").Rows), "orders")
```

```text
4 orders
```

| Limit | Usual | Most |
|---|---|---|
| operations in a batch, `query.MaxQueries` | 50 | 1,000 |
| turns of a loop, `query.MaxIterations` | 1,000 | 10,000 |
| time, `query.MaxExecutionTime` | 30 seconds | 1 hour |
| bytes of the results, `query.MaxResultSize` | 10 MiB | 100 MiB, of which 16 fit into an answer |
| batches inside of batches, `query.MaxNestingDepth` | 4 | 9 |

The administrator of a server can set lower ones, and as it is delivered it takes 100 operations,
60 seconds and 64 MiB. What asks for more is not refused: it gets the lower limit without a word.

**Let no more than 15 MiB come back.** An answer holds 16 MiB, whatever the batch asks for. The
server can not send a larger one and breaks the connection, and with it everything that this
client has at work: all of it gets `ErrConnection`. More than that is read by a
[cursor](../data/large-tables.md).

What is left of a batch that was stopped, `Error.Outcome` says. The operations of an ordinary batch
that were through stay in effect. A `Transactional` one has stored nothing, with one exception:
that the answer is too large shows only after the commit, so its outcome is unknown.

## The limits of a server

| What | How many |
|---|---|
| sessions of one user, which are clients | 16 |
| requests of one session in a second | 500 |
| open cursors of a session | 16 |
| open transactions of a session | 1 |
| subscriptions of a connection | 256 |
| age of a session, after which the client logs in again | 8 hours |
| one request or one answer | 16 MiB |

Requests beyond those of a second [wait a moment](goroutines.md#many-at-once) by themselves.

The login of a 17th session ends the one that has asked for nothing for the longest time, when
that is a minute or more: mostly one whose program has gone without `Client.Close`. A client that
lives asks for a sign of life every minute. When all 16 are in use, a password login gets retryable
`ErrLoginFull`; try again later without changing the password. A key login is refused with
`ErrLoginRefused`. `ErrLoginFull` mostly means session capacity, but shutdown or account changes can
also cause it.
