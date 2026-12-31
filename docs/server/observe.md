# Log, audit log and metrics

A server tells a superuser about itself, so that a program needs neither its disk nor its page
`/metrics` for that:

| Operation | Gives |
|---|---|
| `admin.ReadLog` | the lines of its log, as a `receipt.Log` |
| `admin.ReadAudit` | who has logged in, and who has done what an administrator can do, as a `receipt.Audit` |
| `admin.ServerMetrics` | what it counts and measures, as a `receipt.Metrics` |

All three only read. The database has to be there and says nothing else: the answer is about the
server that the client is connected to, and a replica tells about itself. Such an operation is
alone in its batch, so send it by `shamir.Fetch` or `Client.Run`. For everybody who is no
superuser the error is `ErrPermissionDenied`.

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

The newest line is the first one. The lines come from the memory of the server, which keeps the
last 1024 from its start on, and of a long one the first 4096 bytes. An answer has 100 of them, or
as many as `Limit` says. `Truncated` tells that more lines of the kind are there: ask for more at
once, or for fewer kinds of them. `After` does not lead back to them.

**Every user can push the older lines out of this memory**, with requests that are refused. To find
out later what has happened, let the server write a file, by `logging.file` in its settings, and
read that with `Source(admin.LogFile)`. The lines come from the end of the file to its beginning,
and `After` leads to the older ones. Without such a file the error is `ErrNotFound`.

## Follow the log

`Client.FollowLog` begins with the same lines and goes on with those that are written, in their
order and each of them once:

```go
for page, err := range client.FollowLog(ctx, db, refused) {
	if err != nil {
		return err
	}
	if page.Lost > 0 || page.Restarted {
		fmt.Println("some lines are gone")
	}
	for _, line := range page.Lines {
		number++
		fmt.Println(number, line.Level)
	}
	// ...
}
```

```text
1 warn
2 warn
```

The client asks once a second, or as `shamir.WaitEvery` says. `Lost` is how many lines were pushed
out before the program has read them, and `Restarted` says that the server was started again: the
lines from before that are gone with its memory. The loop ends with an error, among them
`ErrCanceled` when the context ends. A program that wants to go on later keeps the `Continuation`
of the last page and gives it to `After`; the filters are not in it.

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

- Only an empty `Continuation` is the end. A page may have no line and no record and lead on all the
  same, because the server reads only a part of the file at once.
- `ErrCursorExpired` says that the file has given its name to a new one between two pages. Begin
  again without `After`.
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
