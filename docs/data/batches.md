# Batches and references

A batch is a list of operations that travel in one request. Each has a name of its own, its
alias, under which its result comes back:

```go
results, err := client.Execute(ctx, db, query.NewBatch().
	Add("users", query.From("users")).
	Add("open", query.From("orders").Where(query.Field("state").Eq("open"))))
if err != nil {
	return err
}
fmt.Println(len(results.Get("users").Rows), "users")
fmt.Println(len(results.Get("open").Rows), "open orders")
```

```text
3 users
2 open orders
```

`shamir.Decode` makes a Go value of a result, as `shamir.Fetch` does for a single operation.

## Use one result in another operation

`query.Result` stands for the result of another operation of the batch. Here it does what a
`JOIN` does in SQL: the orders of all adults, in one round trip.

```go
names := query.Result("adults").Column(query.Field("name"))
results, err := client.Execute(ctx, db, query.NewBatch().
	Add("adults", query.From("users").Where(query.Field("age").Gte(18))).
	Add("orders", query.From("orders").
		Where(query.Field("user").In(names)).
		OrderBy(query.Field("number").Asc())))
if err != nil {
	return err
}
orders, err := shamir.Decode[[]Order](results.Get("orders"))
if err != nil {
	return err
}
for _, order := range orders {
	fmt.Println(order.Number, order.User)
}
```

```text
1 Ada
3 Bo
4 Ada
```

| Reference | Is |
|---|---|
| `query.Result("adults").Column(field)` | one field of all records, for `In` |
| `query.Result("user").First().Field(field)` | one field of the first record |
| `query.Result("user").Count()` | the number of records |

The server runs one operation after the other, each after those that it refers to. Nobody promises
another order: where it matters and nothing is referred to, `query.DependsOn("adults")` stands
behind the operation in `Add`. The record id is `query.Identity()` in the place of a field.

In one thing this is not a `JOIN`: each of the two reads sees what is there at its own moment, so
what somebody writes between them can be in the second one and not in the first. With
`Transactional`, the next section, both see the same moment, but use
[no index](transactions.md#what-to-know).

## All or nothing

Each operation of a batch is stored by itself: when the third one fails, the first two stay, and
the error says `OutcomeUnknown`. `Transactional` makes one transaction of them.

```go
_, err := client.Execute(ctx, db, query.NewBatch().Transactional().
	Add("order", query.Insert("orders", map[string]any{
		"number": 5, "user": "Eve", "total": 10, "state": "open",
	})).
	// The address is that of Ada, and by_email is a unique index.
	Add("user", query.Insert("users", map[string]any{
		"name": "Eve", "email": "ada@example.com",
	})))
fmt.Println("refused:", errors.Is(err, shamir.ErrUniqueViolation))

orders, err := shamir.Fetch[[]Order](ctx, client, db, query.From("orders"))
if err != nil {
	return err
}
fmt.Println(len(orders), "orders, as before")
```

```text
refused: true
4 orders, as before
```

All tables of a transaction are in one repository. When Go code has to decide something between
two steps, a batch is not enough: see [Transactions and conflicts](transactions.md).

## Run an operation only if

`query.When` lets an operation run only when a condition on earlier results holds. Otherwise its
result is `Skipped`, which is no error.

```go
second := query.Field("number").Eq(2)
isOpen := query.Result("order").First().Field(query.Field("state")).Eq("open")
results, err := client.Execute(ctx, db, query.NewBatch().Transactional().
	Add("order", query.From("orders").Where(second)).
	Add("cancel", query.Delete("orders", second), query.When(isOpen)))
if err != nil {
	return err
}
if results.Get("cancel").Skipped {
	fmt.Println("the order is paid already")
}
```

```text
the order is paid already
```

With `query.AbortOnSkip` beside it, a skipped operation undoes the whole transaction, and the
error has the code `skip_aborted`.

`ListActivity`, `CancelRequest`, `CancelTx`, `CancelCursor`, `ListShapeStats` and
`ResetShapeStats` are standalone control operations: each must be the only top-level operation,
outside a transaction, and cannot be nested in a batch, loop or subscription. `ListActivity` and
`ListShapeStats` may use `When` when used alone; no preceding operation exists for `DependsOn` to
name. The same standalone rule applies to `ReadLog`, `ReadAudit` and `ServerMetrics`; those
server-observation operations do not take `When` or `DependsOn`. The other control operations do
not support execution conditions or dependencies.

## Once for each

`query.ForEach` runs a batch for each item of a list. Inside of it `query.Param` is the item.

```go
numbers := query.Result("open").Column(query.Field("number"))
remind := query.NewBatch().Add("note", query.Insert("notes", map[string]any{
	"order": query.Param("number"),
	"text":  "please pay",
}))
results, err := client.Execute(ctx, db, query.NewBatch().
	Add("open", query.From("orders").Where(query.Field("state").Eq("open"))).
	Add("notes", query.ForEach(numbers, "number", remind)))
if err != nil {
	return err
}
fmt.Println(len(results.Get("notes").Turns), "customers are reminded")
```

```text
2 customers are reminded
```

A batch has 50 operations and a loop 1000 turns at most, unless `query.Batch.Limits` asks for
more; [Limits and deadlines](../program/limits.md) has the numbers. Many new records need no
loop: `query.Insert` takes them all at once.
