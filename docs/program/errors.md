# Errors and outcomes

Every error of the client is a `*shamir.Error`. It answers two questions: what is wrong, by its
code, and what is in effect now, by its outcome.

## What is wrong

The code is found by `errors.Is`:

```go
_, err := client.Run(ctx, db, query.Insert("users",
	map[string]any{"name": "Eve", "email": "ada@example.com"}))
switch {
case errors.Is(err, shamir.ErrUniqueViolation):
	fmt.Println("this address is taken")
case err != nil:
	return err
}
```

```text
this address is taken
```

The constants of the package are the codes that programs ask for most. The server has more of
them, and each works in the same way: `errors.Is(err, shamir.Code("out_of_range"))`.

`Error.Place` says where in the request something is wrong, with the alias of the operation and
the name of the field, and the text of the error has both. No error shows a value of the request,
so it may go into a log.

| Code | Mostly means |
|---|---|
| `ErrInvalid` | the program has built a wrong request; nothing was sent |
| `ErrValidation`, and codes such as `out_of_range` | a rule of the table refuses the record |
| `ErrUniqueViolation` | another record has this value |
| `ErrAccessDenied`, `ErrPermissionDenied` | the user has no right to it |
| `ErrUnknownTable` | there is no such table, or the user may not know of it |
| `ErrTransactionConflict`, `ErrVersionConflict` | somebody else was faster |
| `ErrConnection` | the server can not be reached, or the connection has broken |
| `ErrCanceled` | the context has ended; `errors.Is` finds the error of the context too, and `ErrRateLimited` when the request was waiting because the program sends [more than 500 in a second](goroutines.md#many-at-once) |
| `ErrLoginRefused` | the password or the key is wrong, or the account is locked; with a password every further call says so too, until [the client gets another one](goroutines.md#when-the-login-is-refused) |
| `ErrServerBusy` | the server has too much to do at once; the same succeeds later |

## What is in effect

This decides what a program does next. After a request that was to change something there are
three cases:

| `Error.Outcome` | Is in effect | What to do |
|---|---|---|
| `NotApplied` | nothing, and that is proven | correct what the code names, and send it again. When `Error.Retryable` is set, the same can succeed later without that |
| `Applied` | everything; only a later step has failed, such as reading the answer | go on, and do not send it again |
| `OutcomeUnknown` | everything, a part, or nothing: nobody knows | what is there is in effect; what is missing may still come. See [below](#when-nobody-knows) |

```go
// advice says what a program does after a request that was to change something.
func advice(err error) string {
	var failure *shamir.Error
	switch {
	case err == nil:
		return "go on"
	case !errors.As(err, &failure):
		return "this error is not one of the client"
	case failure.Outcome == shamir.Applied:
		return "go on: it is in effect, and only something after it has failed"
	case failure.Outcome == shamir.OutcomeUnknown:
		return "what is there is in effect, and what is missing may still come"
	case failure.Retryable:
		return "send the same again"
	default:
		return "nothing has changed, and first something else has to: " + string(failure.Code)
	}
}
```

For a user that is added twice it says:

```text
go on
nothing has changed, and first something else has to: unique_violation
```

A request that only reads is always `NotApplied` when it fails before its answer: just ask
again.

The client sends nothing a second time that may have run. What certainly did not run, and can
succeed later, it repeats as often as `Limits.Retries` allows, which is never unless you say
so. One thing it repeats by itself, until the context ends: what the server did not take because
there were too many requests in that second.

## When nobody knows

`OutcomeUnknown` comes when a write was sent and the connection broke, or the context ended,
before the answer. That is rare, and it happens to every program that runs long enough. To send
an insert again blindly may store it twice. To look first does not help: the server may still be
at work on the first one, so a record that is missing now can be there a moment later.

The way out is a key that the program makes before the first attempt, and a unique index on it.
Then the same request can be sent as often as one likes:

```go
// place stores an order once, however often it is called with the same key. The caller has made
// the key before the first call, and the table has a unique index on the field `key`. It gives up
// after a minute; then the caller may call it again.
func place(ctx context.Context, client *shamir.Client, db, key string, total int) (value.RecordID, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	insert := query.Insert("purchases", map[string]any{"key": key, "total": total}).
		OnConflictSelect(query.Field("key"))
	for {
		result, err := client.Run(ctx, db, insert)
		if err == nil {
			// The new record, or the one that is there already.
			return result.Rows[0].ID, nil
		}
		var failure *shamir.Error
		if !errors.As(err, &failure) || failure.Outcome == shamir.NotApplied && !failure.Retryable {
			return value.RecordID{}, err
		}
		// Maybe it is stored, maybe not: the same again is right in both cases.
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return value.RecordID{}, err
		}
	}
}
```

Twice with one key, `value.NewRecordID().String()` for example, it gives the same record:

```text
the same order: true
```

The same holds for a transaction: let it write a record with such a key before anything else. When
the commit has no answer, do all of it again with the same key: if the first one is in effect, or
comes to be so meanwhile, the second one ends with `ErrUniqueViolation`, and everything is as it
should be. An update that sets a fixed value may be sent again without anything of this. One that
adds something to a value may not.

`Event.Err` is an `error` for one delivered batch or changed-record read,
reported on an event while the subscription continues. The batch is not repeated. Handle this
individual failure separately from an iteration error, which ends the current loop. Some iteration
errors are resumable on the same subscription: after `ErrCanceled`, the context ending, or a failure
to read new field names, start another loop; the subscription continues. Other iteration errors end
the subscription, and later changes may be missing.

Next: [Limits and deadlines](limits.md), which says when an answer is given up.
