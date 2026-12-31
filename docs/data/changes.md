# Following changes

A program can hear of what is written, by itself or by others. There are two ways, and they
work together:

| | Journal | Subscription |
|---|---|---|
| is | a list that the server keeps | a stream over the connection |
| gives | every change since a version, in order | every change while it happens |
| for | a copy of the data, an export, a search index: nothing may be missing | a screen, a cache, a signal: at once |
| after a pause | goes on from the version that the program has stored | begins from that version too, with `FromVersion` |
| is for | a superuser, of a whole repository | anybody who may read the table |

A **version** is the number of a commit in its repository. It grows with every commit, so it is
the place to go on from.

So a program with an ordinary user takes a subscription for everything. With `FromVersion` and
the version of the last change that it has worked on it reads the same journal, but only of the
tables that this user may read, and then it stays and hears of the next changes. The journal
itself is refused to him with `ErrPermissionDenied`.

## The journal

```go
var stored uint64 // the version that the program has come to; 0 is the beginning
journal := client.ChangesSince(db, stored)
for seen := 0; seen < 3; time.Sleep(100 * time.Millisecond) {
	for commit, err := range journal.Commits(ctx) {
		if err != nil {
			return err
		}
		for _, change := range commit.Changes {
			if change.Table != "notes" {
				continue
			}
			seen++
			if change.Kind == shamir.ChangeDelete {
				fmt.Println("a note is gone")
			} else {
				fmt.Println("a note is there:", change.Fields["text"])
			}
		}
		stored = commit.Version
	}
}
fmt.Println("the next start goes on from the same place:", stored == journal.Position())
```

After two notes were written and the first one was removed, this prints:

```text
a note is there: first
a note is there: second
a note is gone
the next start goes on from the same place: true
```

`Journal.Commits` ends at the present end of the journal, so a program asks again after a while.
A change of a record has all of its fields, not only those that were changed.

Store the version together with what the program makes of the changes, in one transaction if you
can: then an interruption neither loses a commit nor counts one twice. But when that is in the
same repository, it is a commit of this journal too, and the loop would go on for ever with its
own work. So pass over a commit whose changes are all of the program's own tables, and store a
version only with real work.

The journal does not reach back for ever. When changes after your version are gone already, the
loop gets `ErrJournalGap`: read the tables anew, and go on from `Gap.VisibleThrough`, which is in
`Error.Gap`. When it is nil, the server does not know it yet: ask once more, and before the
tables are read. How long the journal is kept is a setting of the repository,
`ddl.ChangelogMaxAge` and `ddl.ChangelogMaxBytes`.

## A subscription

```go
open := query.Watch("orders").Where(query.Field("state").Eq("open"))
orders, err := client.Subscribe(ctx, db, query.Subscribe(open).Initial())
if err != nil {
	return err
}
defer orders.Close(ctx)
for event, err := range orders.Events(ctx) {
	switch {
	case err != nil:
		return err
	case event.Err != nil:
		// This delivery failed, but the subscription remains open.
		log.Print("subscription event: ", event.Err)
	case event.Kind == shamir.EventReady:
		// All that was there is through. This order comes after it.
		_, err := client.Run(ctx, db, query.Insert("orders", map[string]any{
			"number": 5, "user": "Bo", "total": 15, "state": "open",
		}))
		if err != nil {
			return err
		}
	case event.Version == 0:
		fmt.Println("open is the order", event.Change.Fields["number"])
	default:
		fmt.Println("and now the order", event.Change.Fields["number"])
		return nil
	}
}
```

```text
open is the order 1
open is the order 3
and now the order 5
```

`Initial` gives the records that are there first, then one `EventReady`, then the changes. The
condition looks at the new state of a record. So this subscription does not hear that an order
was paid, because a paid order is not open any more; it hears of removed ones. Leave the
condition out where that matters.

An error yielded as the second value of `Events` ends the current iteration and may mean later changes are
missing. Not every iteration error ends the subscription: after `ErrCanceled`, the context ending, or
a failure to read new field names, another loop can continue on the same subscription. `event.Err` is
different: it is an `error` for one delivered batch or changed-record read, attached to an event; the
subscription can continue. Handle these separately. If the delivery batch failed, the client does not
repeat it; decide how the application records or repairs that individual failure.

## What can be lost, and how to go on

A subscription lives on its connection. When that breaks, when the session ends, which is after
8 hours at the latest, or when the program reads too slowly, the loop ends with an error. The
client never begins it anew by itself, because something may be missing in between.
`Subscription.Position` says from where nothing is lost. This function goes on from there, also
when the server is away for an hour:

```go
// losses pass by themselves: the connection, the session or a part of the journal is lost, the
// server is away for longer than a request waits for it, or it has too much to do.
var losses = []shamir.Code{
	shamir.ErrConnection, shamir.ErrCanceled, shamir.ErrSessionExpired, "session_invalidated",
	shamir.ErrJournalGap, shamir.ErrServerBusy,
}

// follow gives every user to put and every removed one to remove, until ctx ends or something is
// wrong that another subscription does not help against. After a loss it goes on where it was;
// where that is not possible it calls forget, and all users come again.
//
// A session lasts for 8 hours at most, so a loss is nothing rare.
func follow(ctx context.Context, client *shamir.Client, db string,
	put func(user shamir.Change), remove func(id value.RecordID), forget func(),
) error {
	watch := query.Subscribe(query.Watch("users"))
	next := watch.Initial()
	for {
		users, err := client.Subscribe(ctx, db, next)
		if err == nil {
			err = read(ctx, users, put, remove)
		}
		isLoss := slices.ContainsFunc(losses, func(code shamir.Code) bool { return errors.Is(err, code) })
		if ctx.Err() != nil || !isLoss {
			return err
		}
		log.Print("the users are followed anew after: ", err)
		if users != nil {
			// Otherwise nothing has come, and next is right as it is.
			if position, known := users.Position(); known {
				next = watch.FromVersion(position)
			} else {
				forget()
				next = watch.Initial()
			}
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

// read takes the events of a subscription to its end, and gives the reason of that.
func read(ctx context.Context, users *shamir.Subscription,
	put func(user shamir.Change), remove func(id value.RecordID),
) error {
	defer users.Close(ctx)
	for event, err := range users.Events(ctx) {
		switch {
		case err != nil:
			return err
		case event.Err != nil:
			return event.Err
		case event.Kind != shamir.EventChange:
		case event.Change.Kind == shamir.ChangeDelete:
			remove(event.Change.ID)
		default:
			put(event.Change)
		}
	}
	return nil
}
```

The last changes before the loss come once more, so `put` and `remove` have to bear that. An
attempt to subscribe waits for the server no longer than any request, and then has an error too:
35 seconds, when `ctx` has no deadline. In the tests of this page the server is stopped and
started again in the middle of the loop, at once and after several attempts have failed.

Three things this function does not do:

- **A very large table.** What the loop has not taken yet waits in memory, 64 MiB at most, and
  beyond that the error is `ErrSlowReader`. For such a table subscribe without `Initial`, then
  read the table with a [cursor](large-tables.md), and then apply the events. The documentation
  of `Client.Subscribe` has that as an example.
- **A repository that was dropped and made again** begins with new versions, and a stored one
  means nothing there. A superuser compares the history that `ddl.DescribeRepo` names, as the
  example of `Client.ChangesSince` does. An ordinary user may not ask for that: he keeps a record
  of his own in the repository, and its id beside the version. When `query.GetRecordRequest` does
  not find it any more, it is another repository.
- **The end of the table.** After `ErrUnknownTable` it was dropped or renamed, and its last
  changes may be missing.

## Work in the server for each change

`DeliverBatch` runs a batch for each change, as the user of the subscription, and its results
come in the place of the change. `DeliverKeys` gives only the ids. Both are steps of
`query.SubscribeOp`.
