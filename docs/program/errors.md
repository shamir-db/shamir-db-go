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
| `ErrInvalid` | the program built a wrong request, or a session exchange step was used out of order; nothing was sent |
| `ErrClosed` | this program has closed the client |
| `ErrCanceled` | the context has ended; `errors.Is` finds the error of the context too, and `ErrRateLimited` when the request was waiting because the program sends [more than 500 in a second](goroutines.md#many-at-once) |
| `ErrConnection` | the server can not be reached, or the connection has broken; low-level closes, I/O failures and incomplete frames use this code too |
| `ErrProtocol` | the server sent a protocol message the client does not understand, including an invalid wire layout, KDF parameters, session binding or request sequence |
| `ErrDecode` | a result does not fit the Go type it is decoded into |
| `ErrLoginRefused` | the password proof was judged wrong, or a key proof was refused (for example, an unknown or revoked key, or no session place). Further password calls stay refused until [the client gets another one](goroutines.md#when-the-login-is-refused) |
| `ErrLoginSilent` | the connection ended before credentials were judged; retryable, but may also mean a permanent authority, version or binding mismatch, or a locked account |
| `ErrLoginFull` | credentials were accepted but admission failed; mostly session capacity, though shutdown or account changes can also cause it; retryable without changing credentials |
| `ErrServerBusy` | the server has too much to do at once; the same succeeds later |
| `ErrInvalidPassword` | a new password does not meet the client's password rules |
| `ErrInvalidUsername` | the account name is invalid before login |
| `ErrEnvironment` | the local clock or pin store failed; on Unix the pin file must not be group/other-writable and must be owned by this user or root; its parent directory must be so owned and not group/other-writable unless sticky. On Windows, access lists are not checked: put the file where only its user can write |
| `ErrSigner` | the local login-key signer failed |
| `ErrFrameTooLarge` | a request of this program is larger than a frame; a server that sends such a frame is `ErrProtocol` |
| `ErrChallengeExpired` | a signed short-lived challenge expired; retryable when the proof was late. Else the clock of this computer is wrong: set it right |
| `ErrQueryVersionIncompatible` | client and server have no compatible query version |
| `ErrPrimaryLoginRequired`, `ErrReconnectRefused` | a session ended or continuation was refused; reconnect refusal is retryable later |
| `ErrIdentitySignature` | the server identity signature is invalid; treat this or `ErrPinMismatch` as a possible attack and investigate before trusting the server. `Error.ServerPin` is nil if no key was proved, but a later invalid receipt can retain an earlier proved pin |
| `ErrServerAuthentication` | the server did not prove knowledge of the account authentication key; its identity pin is shown only when its separate identity signature was valid |
| `ErrPinChanged` | another writer changed the saved pin before this client's update |
| `ErrUnknownServer` | there is no pin of the server yet |
| `ErrPinRotated` | the server has another key than that of the pin, which has signed the change; `TrustRotation` follows it |
| `ErrPinMismatch` | a proved server key is not the configured pin or its signed rotation is not acceptable, or the store has another pin than `WithPin`; treat it or `ErrIdentitySignature` as a possible attack and investigate before trusting the server |
| `ErrCertificate` | the TLS certificate of the server is not one of `WithRoots` |
| `ErrValidation`, and codes such as `out_of_range` | a rule of the table refuses the record |
| `ErrUniqueViolation` | another record has this value |
| `ErrAccessDenied`, `ErrPermissionDenied` | the user has no right to it |
| `ErrUnknownTable` | there is no such table, or the user may not know of it |
| `ErrTransactionConflict`, `ErrVersionConflict` | somebody else was faster |

A silent close before judgment is `ErrLoginSilent`; it is retryable, but it can also stand for a permanent
authority, version or binding mismatch, or a locked account. A close after accepted credentials is
`ErrLoginFull`, mostly because session capacity is full but possibly because of shutdown or an account
change; it is retryable. A proof rejection is judged and remains `ErrLoginRefused`; a key proof
rejection may be because all session places are full. Passwords refused after a proof stay blocked
until credentials are replaced; key failures are not rate counted. A late proof can return retryable
`ErrChallengeExpired`.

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

A `timeout` from a batch is different from a client-side read deadline: an ordinary batch may already have committed earlier operations, so its outcome can be unknown; a timed-out read changed nothing and is safe to ask again.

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

Next: [Limits and deadlines](limits.md), which says when an answer is given up.
