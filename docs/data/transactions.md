# Transactions and conflicts

A batch can be a transaction by itself, see [All or nothing](batches.md#all-or-nothing). This
page is for the case that your own code decides between two steps.

## The usual case

`shamir.Transact` begins a transaction, runs a function in it, and commits when the function
gives no error. Otherwise it rolls back and gives the error of the function.

```go
first := query.Field("number").Eq(1)
done, err := shamir.Transact(ctx, client, db, func(ctx context.Context, tx *shamir.Tx) error {
	result, err := tx.Run(ctx, query.From("orders").Where(first))
	if err != nil {
		return err
	}
	order, err := shamir.Decode[Order](result)
	if err != nil {
		return err
	}
	if order.State != "open" {
		return errors.New("the order is paid already")
	}
	_, err = tx.Execute(ctx, query.NewBatch().
		Add("order", query.Update("orders", map[string]any{"state": "paid"}, first)).
		Add("note", query.Insert("notes", map[string]any{"order": 1, "text": "thank you"})))
	return err
})
if err != nil {
	return err
}
fmt.Println(done.Status)
```

```text
committed
```

The requests of the transaction go through `tx`. What goes through `client` meanwhile is not a
part of it, does not see it, and is not undone with it.

## Two at the same time

What happens when somebody else changes what the transaction has read depends on its isolation,
which `shamir.TxIsolation` chooses:

| Isolation | The transaction | When another one was faster |
|---|---|---|
| `query.Snapshot`, the default | sees one moment | the last writer wins: a value that was calculated from an old one overwrites the change of the other |
| `query.Serializable` | the same | the commit fails, when a record that it has read was changed, or when another transaction of this kind has written where it has looked |
| `query.Pessimistic` | locks the records that it touches | others of its kind wait; what anybody else has changed before the transaction writes the record is overwritten, and a change after that fails the commit |

So whatever writes a value that it has calculated from one that it has read takes
`query.Serializable`. Two things belong to it:

- **Where a transaction has looked** is the range of its condition only when a `ddl.Sorted` index
  has the field, and the condition compares it with a value: `Eq`, `Gt`, `Lt`, `Between` and
  their like, also several of them together. Otherwise it is the whole table. Then any two
  transactions of this kind that write into the table are in each other's way, whichever records
  they are about. So make such an index for the fields of the conditions.
- **New records** are noticed only when a `query.Serializable` transaction has added them. One of
  another kind and a request outside of a transaction do not count, unless they change a record
  that was read. So a rule about many records, such as one booking for an hour, holds only when
  everything that writes there is of this kind; or a unique index keeps it, which is simpler.

A conflict is no mistake. The way on is to do all of it again, with the new values, and
`shamir.TxRepeats` says how often:

```go
first := query.Field("number").Eq(1)
tries := 0
_, err := shamir.Transact(ctx, client, db, func(ctx context.Context, tx *shamir.Tx) error {
	tries++
	result, err := tx.Run(ctx, query.From("orders").Where(first))
	if err != nil {
		return err
	}
	order, err := shamir.Decode[Order](result)
	if err != nil {
		return err
	}
	if tries == 1 {
		// Somebody else is faster this time.
		_, err := client.Run(ctx, db, query.Update("orders", map[string]any{"total": 100}, first))
		if err != nil {
			return err
		}
	}
	_, err = tx.Run(ctx, query.Update("orders", map[string]any{"total": order.Total + 5}, first))
	return err
}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
if err != nil {
	return err
}
// ...
fmt.Println("tries:", tries, "total:", order.Total)
```

```text
tries: 2 total: 105
```

Without `shamir.TxRepeats` nothing is repeated, and the error is `ErrTransactionConflict` with
`Error.Restart` set. On a busy table five times can be too few, and the error is the same then.
The function may run several times, so it does nothing that can not be done twice, such as
sending a mail: that belongs behind the commit.

## Without a transaction: only what I have seen

One record needs no transaction. Read it with its version, and let the write demand the same:

```go
first := query.Field("number").Eq(1)
seen, err := client.Run(ctx, db, query.From("orders").Where(first).WithVersion())
if err != nil {
	return err
}
if len(seen.Versions) != 1 {
	return errors.New("there is no such order")
}
version := seen.Versions[0]
change := func(total int) error {
	changed, err := client.Run(ctx, db, query.Update("orders", map[string]any{"total": total}, first).
		ExpectedVersion(version).Returning(query.ReturnAll, query.Field("number")))
	if err != nil {
		return err
	}
	if len(changed.Rows) == 0 {
		return errors.New("somebody has removed the order")
	}
	return nil
}
fmt.Println("the first change:", change(31))
fmt.Println("the second one is refused:", errors.Is(change(32), shamir.ErrVersionConflict))
// ...
fmt.Println("after its end:", change(33))
```

```text
the first change: <nil>
the second one is refused: true
after its end: somebody has removed the order
```

An update that finds no record is no error, with a version neither. So the function asks for the
records that it has found: without that the change of a removed order would be lost in silence.

This is also the way for a person who edits a record for minutes, because the version may wait
as long as it likes. A transaction may not: the server ends it after 30 seconds without a
request, and after 5 minutes in any case.

## By hand

`Client.Begin` gives the transaction itself, for a program where one function is not enough:

```go
tx, err := client.Begin(ctx, db)
if err != nil {
	return err
}
defer tx.Rollback(ctx) // does nothing after Commit

if _, err := tx.Run(ctx, query.Delete("orders", query.Field("state").Eq("paid"))); err != nil {
	return err
}
inside, err := tx.Run(ctx, query.From("orders"))
if err != nil {
	return err
}
fmt.Println(len(inside.Rows), "orders for the transaction")

if err := tx.Rollback(ctx); err != nil {
	return err
}
after, err := client.Run(ctx, db, query.From("orders"))
if err != nil {
	return err
}
fmt.Println(len(after.Rows), "orders after the rollback")
```

```text
2 orders for the transaction
4 orders after the rollback
```

## Errors from a transaction

A `Decode` error from a transaction's `Result` or a copied `Row` reads the transaction's outcome
when `Decode` runs; it is not frozen when the result or row is made. While the transaction is open
or broken, and after a rollback or known abort, it is `NotApplied`. While commit is in progress, or
after an indeterminate commit, it is `OutcomeUnknown`. After a known successful commit it is
`Applied`. An administrative result takes effect immediately, so its decode errors are `Applied`
regardless of the transaction. A missing result or alias has no transaction provenance and decodes
as `OutcomeUnknown`.

When a failed request mixes immediate administrative effects with transactional writes, its outcome
can be `OutcomeUnknown`: the administrative effect may have happened even when the transaction's
writes did not. A successful commit establishes `Applied` for the transaction's ordinary results.

`Transact` rolls back when its callback returns an error, but returns that callback error unchanged;
it does not copy an `Applied` error and mark it `NotApplied`. Errors that are not client errors are
also left untouched. `Error.Restart` is actionable only for the exact proven conflict still owned
by that transaction. If the callback returns a stale restart-marked error, `Transact` returns it
with its wrapping kept and `Restart` cleared; it repeats only for a current conflict.

A transaction that is driven by `Client.Do` has no `Tx` to follow it: what its batches write
decodes as `OutcomeUnknown`, also after its commit.

For `Client.Begin`, the result or row can be decoded after an explicit rollback. A conflict is
checked before rollback and remains the only reason `TxRepeats` starts the callback again.

## What to know

- A read in a transaction uses no index: `query.Snapshot` and `query.Serializable` look at every
  record of the table, and so does a batch with `Transactional`. Only what `Update` and `Delete`
  work on is found by an index. So read from a large table before the transaction what need not
  be of the same moment.
- A client has one transaction at a time. Another `Client.Begin` waits until it has ended, so
  never begin one inside of another. For transactions side by side open several clients, see
  [One client for many goroutines](../program/goroutines.md#transactions-side-by-side).
- A transaction lives on its connection. When that breaks, every call of the transaction says
  so, and nothing of it is in effect.
- When the answer to a commit is lost, nobody knows whether it is in effect. The error has
  `OutcomeUnknown`, and the client does not repeat it. Let the transaction write a record with a
  key that you have made before: then it can be done again without harm, see
  [When nobody knows](../program/errors.md#when-nobody-knows).
- The operations of the packages `ddl` and `admin` take effect at once and are not undone.
  Stored functions can not be called in a transaction.
- A commit may say `Transaction.Pending`: it is in effect, and new readers see it a moment later.
  `Client.WaitVisible` waits for that.
