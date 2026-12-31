# Requests as JSON

The builders of this module do not need a client. Every request has a method `Named` that gives
it as JSON, in the form that all clients and tools of ShamirDB read: with the names of the
fields, and without a connection.

One use of that is mcp-jack, a listener of the server for programs that speak its protocol,
agents above all. It takes exactly this JSON as the arguments of its single tool, `request`, and
answers in the same form. So a Go program can build the requests for it with types that the
compiler checks. **The listener is experimental and off by default**: the setting
`security.jack_listener.enabled` of the server turns it on, and needs an `addr` and an `audience`
beside it.

## Build a request

```go
adults := query.From("users").Where(query.Field("age").Gte(18))
request := query.ExecuteRequest("shop", query.NewBatch().Add("adults", adults))

text, err := request.Named()
if err != nil {
	fmt.Println(err)
	return
}
fmt.Println(string(text))
```

```json
{"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"adults":{"from":"users","where":{"op":"gte","field":["age"],"value":18}}}}}
```

`query.ExecuteRequest` takes a batch, also of a single operation. The public `query.Request` builders also include `BeginRequest`, `ExecuteInRequest`, `CommitRequest`, `RollbackRequest`, `WaitVisibleRequest`, `PingRequest`, `GetRecordRequest`, `CreateCursorRequest`, `FetchNextRequest` and `CancelCursorRequest`. Each gives its named JSON with `Named`; `shamir.NamedJSON` can also carry request text into `Client.Do`.

A mistake is found here, and not on the server. The error says where it is, in the words of the
builders:

```go
late := query.From("orders").Where(query.Field("paid_at").Lt(time.Now()))
_, err := query.ExecuteRequest("shop", query.NewBatch().Add("late", late)).Named()
fmt.Println(err)
```

```text
query: operation "late": Where: field "paid_at": Lt: a value of the Go type time.Time has no form in a request
```

## Confirm

An operation that destroys something or gives rights needs `Confirm`, as it does with a client.
In the JSON it is the word `confirm`, and the server takes that for the confirmation when the
request comes through mcp-jack:

```go
text, err := query.ExecuteRequest("shop", query.NewBatch().
	Add("drafts", ddl.DropTable("drafts").Confirm())).Named()
```

```json
{"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"drafts":{"drop_table":"drafts","repo":"main","hmac":"confirm"}}}}
```

An agent that writes its requests itself has to write that word itself. So a person who looks at
the request sees what is meant to be destroyed.

## Read the answer

The answer is JSON too. Parse it with the same request that was sent: its aliases and transaction
rules let the parser check the answer. Decode a result into the Go type you need:

```go
request := query.ExecuteRequest(db, query.NewBatch().
	Add("open", query.From("orders").
		Where(query.Field("state").Eq("open")).
		OrderBy(query.Field("number").Asc())))
text, err := request.Named()
if err != nil {
	return err
}
answer, err := client.DoNamed(ctx, text)
if err != nil {
	return err
}
reply, err := shamir.ParseNamedReply(answer, request)
if err != nil {
	return err
}
orders, err := shamir.Decode[[]Order](reply.Results.Get("open"))
if err != nil {
	return err
}
fmt.Println(reply.Kind)
for _, order := range orders {
	fmt.Println(order.Number, order.User)
}
```

For the open orders of the shop, where `Order` has `shamir` tags, this prints:

```text
batch
1 Ada
3 Bo
```

A refusal of kind `error` is returned as `*shamir.Error`; its code and outcome are described in
[Errors and outcomes](errors.md). If the text is truncated or otherwise unreadable, parsing fails
with `ErrProtocol` and `OutcomeUnknown` for every request, including reads: the reply cannot prove
what happened. Such errors are not retryable. A readable refusal is also `OutcomeUnknown` unless it
explicitly gives `outcome`; retryability is true only when it explicitly says both `"outcome": "not_applied"` and
`"retryable": true`. Transaction statuses that contradict that outcome make it unknown. A success
reply is accepted only with committed transactions and receipts, including those in nested batches
and loop turns. When an ordinary `tx_execute` result cannot be decoded, its outcome is unknown: it
is not evidence that the transaction did not apply.

JSON has no word for some values, so they are objects with one member that begins with `$`. A
builder writes them by itself; `ParseNamedReply` restores the Go values, and `Decode` makes the
requested type:

| Value | In JSON |
|---|---|
| an integer beyond 53 bits | `{"$i64": "9007199254740993"}`, `{"$u64": "18446744073709551615"}` |
| a float without a fraction | `{"$f64": "5"}` |
| bytes | `{"$bin": "AP8"}`, base64url without padding |
| an object of the user that looks like one of these | `{"$map": {"$bin": "a text"}}` |

`ParseNamedReply(answer, request)` checks the named answer against the original request and returns a `*shamir.Reply` or `*shamir.Error`.

The decoded reply retains result metadata: `shamir.Results` has batch `ID`, execution `Plan`, `EdgeProvenance`, `Duration` and transaction; `shamir.Result` has `Page`, `Versions`, `Stats`, `Explain`, index `OperationID` and `State`, plus `CompletedAt` (`*time.Time`) when present. `shamir.PageInfo` holds optional page counts and next/previous flags. `shamir.Decode` makes a Go value from record rows.

`NamedJSON` and `DoNamed` accept named requests, not a safe subset of the protocol. They can do
anything the logged-in user can do. In particular, `"hmac": "confirm"` is honored: the client
supplies the session's confirmation tag, so a request can drop data or grant rights. Treat named
request text as executable, privileged input; never pass it through from an untrusted source.

`Client.DoNamed` sends such a text over an ordinary connection and gives the answer as text, for a
program that passes both on. `shamir.NamedJSON` is a request that was written as text, for
`Client.Do`, whose answer has Go types.
