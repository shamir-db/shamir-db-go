# Large tables

An answer has to fit into memory, here and in the server, and the server gives 10 MiB for a
batch that asks for nothing else. There are two ways to read more than that.

## All of it: a cursor

A cursor gives the records of a query page by page, and the loop asks for the next page by
itself:

```go
cursor, err := client.Cursor(ctx, db, query.From("orders"), shamir.PageSize(1000))
if err != nil {
	return err
}
sum := 0
for order, err := range shamir.Rows[Order](ctx, cursor) {
	if err != nil {
		return err
	}
	sum += order.Total
}
fmt.Println("all orders together:", sum)
```

```text
all orders together: 145
```

- All records are those of the moment in which the cursor was opened, whatever is written
  meanwhile.
- The end of the loop closes the cursor, also a `break` or a `return`.
- An error is the last thing of the loop: when a page is lost, the loop says so and never leaves
  records out in silence.
- The server ends a cursor that nobody has asked for a page for a minute, and each one after 10
  minutes. So do not wait for a person inside of the loop.
- The query has neither `Limit` nor `Offset`: a cursor gives everything that matches.

`Cursor` fetches its first page when it opens. `PageSize` sets that first request; `cursor.SetPageSize(n)` changes the requested size for the next and later pages only, and refuses zero. It cannot change the first page or a page already received. The server takes at most 10,000 records per page, and a page still has to fit in one answer.

| The query of the cursor | For each page the server reads |
|---|---|
| has no `OrderBy`, `GroupBy`, `Distinct`, `CountTotal`, sums or counts, like the one above | what comes behind the last record, until the page is full |
| has `OrderBy` with one field, a `ddl.Sorted` index of that field, and no `Where` | the page alone, until somebody writes what changes the index; then the whole table |
| is any other | the whole table |

So leave out the order where you do not need it. Where you do, large pages make fewer of them: up
to 10,000 records. But a page has to fit into an answer, which holds 16 MiB, and a larger one
breaks the connection: with records of 10 KiB take 1,000.

When the connection breaks for good, open another cursor and begin again. A program that has to go
on where it was takes no cursor, but the pages of the next section, by a unique field with a sorted
index: each of them costs no more than itself, and the program remembers only the last record that
it has finished with. But they are not all of the same moment.

## One page after the other: a list for people

A cursor lives for minutes, a person who turns pages takes longer. `After` goes on behind a
record by its value of `OrderBy`, and needs nothing on the server between two pages. The server
finds the place in a sorted index of that field, and reads no more than the page:

```go
_, err := client.Run(ctx, db, ddl.CreateIndex("orders", "by_total", ddl.Sorted(query.Field("total"))))
if err != nil {
	return err
}
```

```go
// page gives the two orders behind the last one of the page before, the most expensive first.
func page(ctx context.Context, client *shamir.Client, db string, last *shamir.Row) ([]shamir.Row, error) {
	orders := query.From("orders").OrderBy(query.Field("total").Desc()).Limit(2)
	if last != nil {
		orders = orders.After(last.Fields["total"]).AfterID(last.ID)
	}
	result, err := client.Run(ctx, db, orders)
	if err != nil {
		return nil, err
	}
	return result.Rows, nil
}
```

```go
var last *shamir.Row
for {
	rows, err := page(ctx, client, db, last)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	var totals []any
	for _, row := range rows {
		totals = append(totals, row.Fields["total"])
	}
	fmt.Println(totals...)
	last = &rows[len(rows)-1]
}
```

```text
50 45
30 20
```

`AfterID` keeps records with the same total from being lost or shown twice. In a web page the
value and the id of the last record stand in the link to the next page.

Outside of a transaction `After` works only like this:

- `OrderBy` has one field, and the table has a `ddl.Sorted` index of it that is ready;
- the query has a `Limit`;
- it has no `Where` and no `CountTotal`, and never `Distinct`, `GroupBy`, sums or counts.

What does not fit the client mostly refuses before it sends it, with `ErrInvalid`. Where the server
may leave the query out, as with `When`, `DependsOn`, a `Result` in it, or in a loop, the client sends
it, and the server refuses it with `ErrValidation`. It does the same when the index is missing, which
only the server knows.

In a transaction, which a batch with `Transactional` is too, it needs no index, and may have a
`Where` and several fields in `OrderBy`, with a value for each of them in `After`:

```go
paid := query.From("orders").Where(query.Field("state").Eq("paid")).
	OrderBy(query.Field("total").Desc()).Limit(1)
first, err := client.Run(ctx, db, paid)
if err != nil {
	return err
}
for _, last := range first.Rows {
	results, err := client.Execute(ctx, db, query.NewBatch().Transactional().
		Add("next", paid.After(last.Fields["total"]).AfterID(last.ID)))
	if err != nil {
		return err
	}
	for _, next := range results.Get("next").Rows {
		fmt.Println("after the order", last.Fields["number"], "comes", next.Fields["number"])
	}
}
```

```text
after the order 4 comes 2
```

But then the server reads and sorts the whole table for every page. The isolation
`query.Pessimistic` is no help here: with it the rules are those outside of a transaction. A query
with `AsOf` needs no index either, and has no `Where` beside `After`. `Offset` works everywhere, and
costs all that it leaves out.

A list with a condition does without `After` when its order is that of a unique field, such as
the number: `Where(query.Field("number").Gt(last))` stands beside the condition then. An index can
find the records for both, but the server reads all of them for each page.

## Write many records

One `query.Insert` takes many records and stores all of them or none. Cut a long list into parts
of about a thousand, and let only the ids come back:

```go
for part := range slices.Chunk(records, 1000) {
	_, err := client.Run(ctx, db, query.Insert("notes", part...).Returning(query.Identity()))
	if err != nil {
		return err
	}
}
count, err := shamir.Fetch[struct {
	Notes int `shamir:"notes"`
}](ctx, client, db, query.From("notes").Select(query.CountAll().As("notes")))
if err != nil {
	return err
}
fmt.Println(count.Notes, "notes")
```

```text
2500 notes
```

A program that may be interrupted here gives each record a key of its own, so that it can send
the same part again: [When nobody knows](../program/errors.md#when-nobody-knows).
