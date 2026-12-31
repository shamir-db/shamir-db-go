# Log, audit log and metrics

A server tells a superuser about itself, so that a program needs neither its disk nor its page
`/metrics` for that:

| Operation | Gives |
|---|---|
| `admin.ReadLog` | the lines of its log, as a `receipt.Log` |
| `admin.ReadAudit` | who has logged in, and who has done what an administrator can do, as a `receipt.Audit` |
| `admin.ServerMetrics` | what it counts and measures, as a `receipt.Metrics` |

All three only read. Administrative receipt and root-reply timestamp fields decode to UTC `time.Time`.
Unix-nanosecond fields retain nanoseconds; `applied_at_unix_micros` is Unix microseconds. Duration
fields decode to `time.Duration` in the units named by their wire members. Ordinary record fields
and function values are not converted by member name. The database name is only part of the request: the answer is about the
server that the client is connected to, and a replica tells about itself. Such an operation is
alone in its batch, so send it by `shamir.Fetch` or `Client.Run`. For everybody who is no
superuser the error is `ErrPermissionDenied`.

`admin.ListActivity`, `admin.ListShapeStats`, `admin.ResetShapeStats`, `admin.ReadLog`,
`admin.ReadAudit` and `admin.ServerMetrics` are standalone observation or shape-statistics
operations: each must be the only top-level operation, outside a transaction, and cannot be nested
in a batch, loop or subscription. `admin.ListActivity` and `admin.ListShapeStats` may use `When`
when used alone; no preceding operation exists for `DependsOn` to name. `ReadLog`, `ReadAudit` and
`ServerMetrics` do not take `When` or `DependsOn`. `ResetShapeStats` does not support execution
conditions or dependencies.

`admin.CancelRequest`, `admin.CancelTx` and `admin.CancelCursor` are standalone cancellation
controls, not observations. Each must be alone at the top level and outside a transaction; they
cannot be nested and do not support execution conditions or dependencies. `query.CancelCursorRequest`
closes a cursor of the current session; administrative `admin.CancelCursor` can close a cursor of
any session using its id from `admin.ListActivity`. `admin.KickSessionRequest` ends a session and
requires confirmation.

## The newest lines of the log

Each request that the server refuses leaves a line, and the line has the reason, which the error of
the client often does not have. Here a program has asked for the table `order` in the place of
`orders`, a moment after `began`:

```go
refused := admin.ReadLog().MinLevel(admin.LogWarn).Containing("request refused").Since(began)
log, err := shamir.Fetch[receipt.Log](ctx, client, db, refused)
if err != nil {
	return err
}
for _, line := range log.Lines {
	fmt.Println(line.Level, "because of an unknown table:", strings.Contains(line.Message, "unknown_table"))
}
```

```text
warn because of an unknown table: true
```

The newest line is the first one. The server keeps at most 1024 lines in memory from its start,
across all levels, and of a long one the first 4096 bytes. An answer has 100 lines by default; the
requested `Limit` is bounded by both the ring and the size of one reply. `Truncated` tells that more
matching lines are there but no continuation leads to them: ask for more at once, or for fewer
kinds of them. `After` does not lead back to them.

**Every user can push older lines of every level out of this memory**, with requests that are
refused. To find out later what has happened, let the server write a file, by `logging.file` in its
settings, and read that with `Source(admin.LogFile)`. The lines come from the end of the file to its
beginning, and `After` leads to the older ones. Without such a file the error is `ErrNotFound`.

## Follow the log

`FollowLog` makes a follower for the server's in-memory log. Its database argument is only part
of the request and does not affect which log is read. `Pages(ctx)` gives the newest lines and then
follows new ones. A request for the table `order` instead of `orders` by `mistype` leaves a warning; the follower
  sees it, then sees another from each repeated request:

```go
base := admin.ReadLog().MinLevel(admin.LogWarn).Containing("request refused").Since(time.Now())
if err := mistype(ctx, client, db); err != nil {
	return err
}
number := 0
follower := client.FollowLog(db, base)
for {
	retry := false
	for page, err := range follower.Pages(ctx) {
		if err != nil {
			if ctx.Err() != nil || !errors.Is(err, shamir.ErrCanceled) {
				return err
			}
			// Reuse this follower after the iterator ends: its position and deduplication
			// history survive the retry.
			retry = true
			break
		}
		if page.Lost > 0 || page.Restarted {
			fmt.Println("some lines are gone")
		}
		for _, line := range page.Lines {
			number++
			fmt.Println(number, line.Level)
		}
		if number >= 2 {
			return nil
		}
		if err := mistype(ctx, client, db); err != nil {
			return err
		}
	}
	if !retry {
		return nil
	}
}
```

`FollowLog` accepts an initial position in the `admin.ReadLogOp` passed to it. If making a new
follower from a saved non-empty continuation, pass `admin.ReadLog().After(position)` (preserving
the desired filters); `After("")` is refused. Prefer retrying `Pages(ctx)` on the same follower
when possible: it retains both position and duplicate history. Use only one active `Pages(ctx)`
iteration per follower; overlapping calls are refused with `ErrInvalid`.

A new follower may repeat lines because it has no history; retrying `Pages(ctx)` on the same follower after its iterator ends preserves its position and duplicate tracking. The example uses the latter: a timeout or other retryable `ErrCanceled` breaks out of one `Pages` iteration and starts another on that same follower. `Position()` remains available after an error, including a page that was empty because filters excluded every line.

The client repolls immediately when a page has new lines, including a short page, until 1024 new lines have arrived since the last pause. It then pauses; an idle page also pauses. The pause is one second by default, or as `shamir.WaitEvery` says. The threshold prevents a request that writes its own log line from causing immediate polls forever.

`Lost` counts all lines pushed out of the ring before they were read, including lines excluded
by filters. `Restarted` says the server started again: all earlier lines are gone with its memory.
`Until` is refused because a bounded time range cannot be followed. A request timeout may also be
`ErrCanceled`; `ctx.Err() == nil` indicates that the request timed out, while a non-nil `ctx.Err()`
says the context ended. Log messages may contain user data, and a cause can repeat request data;
treat both as sensitive.

When reading the log file, check `receipt.Log.FileChange` before interpreting `Continuation`. If it
is `"rotated"`, restart without `After`; if it is `"unavailable"`, wait and retry, even when the page
is empty or the continuation is unchanged.

## Who has done what

The audit log is on the disk of the server and goes back as far as its files do. An answer is a
page of it, the newest record first, and `After` leads to the next page:

```go
// auditOf gives all records of a kind, the newest one first.
func auditOf(ctx context.Context, client *shamir.Client, db string, kind admin.ReadAuditOp) ([]receipt.AuditRecord, error) {
	var records []receipt.AuditRecord
	for {
		page, err := shamir.Fetch[receipt.Audit](ctx, client, db, kind)
		if err != nil {
			return nil, err
		}
		records = append(records, page.Records...)
		if page.Continuation == "" {
			return records, nil
		}
		kind = kind.After(page.Continuation)
	}
}
```

Log and audit receipt timestamps decode to UTC `time.Time`. `receipt.LogLine.Time` is a
`*time.Time`, nil when a line has no timestamp; `receipt.AuditRecord.Time` is a `time.Time`. Their
`time_ns` values are Unix nanoseconds. `receipt.MigrationResult.AppliedAt` is a `*time.Time` in UTC,
converted from Unix microseconds in `applied_at_unix_micros`, and is nil when absent.

With `since`, a time, it tells who has tried to log in, and who has looked at that:

```go
failures, err := auditOf(ctx, client, db, admin.ReadAudit().Event("auth_failed").Since(since))
if err != nil {
	return err
}
fmt.Println("logins that have failed:", len(failures))

// Whoever reads the audit log leaves a record too.
reads, err := auditOf(ctx, client, db, admin.ReadAudit().Event("read_audit").Since(since))
if err != nil {
	return err
}
for _, read := range reads {
	details, _ := read.Details.(map[string]any)
	fmt.Println(read.User, "has read", details["event"], "with the result", read.Result)
}
```

```text
logins that have failed: 0
admin has read auth_failed with the result ok
```

A record is in the file within five seconds, so a login of a moment ago may still be missing.
`Details` is what the event says beyond the other members, most often a `map[string]any`. The server
reads the records as they are: whether somebody has changed the file, it finds when it is started.
`Damaged` and `UnreadableFiles` say what it could not read.

## Pages of a file

For the audit log and for the file of the log:

- For the audit log, an empty `Continuation` is the end. For the log file, check `FileChange` first:
  `"rotated"` means restart without `After`, while `"unavailable"` means wait and retry. This takes
  precedence even on an empty page or when the continuation is unchanged. Otherwise a page may have
  no line or record and still lead on, because the server reads only a part of the file at once.
- For the audit log, `ErrCursorExpired` says that the file has given its name to a new one between
  pages. Begin again without `After`.
- The filters belong to the program: give them again with each page. The continuation of another
  source is `ErrInvalidRequest`.
- `ErrServerBusy` says that the server reads for too many others at the moment.

## Metrics

They are those of the page `/metrics`, also when the settings of the server turn it off:

```go
metrics, err := shamir.Fetch[receipt.Metrics](ctx, client, db, admin.ServerMetrics().NamePrefix("shamir_active_"))
if err != nil {
	return err
}
for _, metric := range metrics.Samples {
	if metric.Name == "shamir_active_sessions" && metric.Value != nil && metric.Value.Gauge != nil {
		fmt.Println("somebody is here:", *metric.Value.Gauge >= 1)
	}
}
fmt.Println(metrics.Total, "metrics, all of them:", !metrics.Truncated)
```

```text
somebody is here: true
4 metrics, all of them: true
```

A counter and a gauge have a `Value`, a histogram has `Buckets` and a summary `Quantiles`; both of
these have `Sum` and `Count`. An answer has 1000 metrics, or as many as `Limit` says, and there are no
further pages: take a longer `NamePrefix` when it is `Truncated`.
