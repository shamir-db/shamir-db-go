# Long jobs

A backup, an export or the build of an index takes longer than a request should. The server does
such a job by itself and tells nobody when it is done, so the client asks it, once a second or as
`shamir.WaitEvery` says. All functions of this page end in the same way:

| The end | Means |
|---|---|
| no error | the job is done |
| `ErrJobFailed` | it has ended, and not well; the state beside the error says why |
| `ErrCanceled` | the context has ended. **The job goes on**, and the same call waits for it again |
| `ErrNotFound` | the server does not know the job: it was started again, or another one has begun |

They bear that the server is away for a moment. Only the context bounds them, so give it a
deadline. Backups and exports are for a superuser.

## A backup

```go
started, err := shamir.Fetch[receipt.BackupStarted](ctx, client, db, admin.StartBackup(directory))
if err != nil {
	return err
}

hour, cancel := context.WithTimeout(ctx, time.Hour)
defer cancel()
backup, err := client.WaitBackup(hour, db, started.Payload.ID)
switch {
case err == nil:
	fmt.Println("the backup is complete")
case errors.Is(err, shamir.ErrJobFailed):
	fmt.Println("there is no backup:", backup.LastError)
case errors.Is(err, shamir.ErrCanceled):
	fmt.Println("nobody waits any more, and the backup goes on")
default:
	return err
}
```

```text
the backup is complete
```

For receipt timestamp and duration conversion, see
[Values and types](../data/values.md#administrative-receipt-times).

`directory` is one of the host of the server. The backup is of all databases, while the server
goes on working, and `db` only says where the question stands. `admin.CancelBackup` ends it.
Restoring needs a stopped server and its own command, `shamir-server restore`.

## An export

An export has the data of one database, one repository or one table in a form that another
version of the server reads:

```go
orders := admin.OneTable(db, "main", "orders")
started, err := shamir.Fetch[receipt.ExportStarted](ctx, client, db, admin.StartExport(orders))
if err != nil {
	return err
}
export, err := client.WaitExport(ctx, db, started.ID)
if err != nil {
	return err
}
fmt.Println(export.Phase, export.Artifact != "")
```

```text
done true
```

`Artifact` is the name of what was made, below the directory `security.export_root` of the
configuration of the server; without that setting the server makes no exports. An export belongs
to its session, and the server ends it when the connection breaks.

**It is no backup.** The server exports only plain records, and fails when there is more, with
`ErrJobFailed` and the reason in `receipt.Export.Failure`, mostly `unsupported_content`:

- The tables of the export have no index of any kind, no rules, and no group that has rights on
  them. The shop has `by_email` on its users, so the whole of it can not be exported.
- Their repository keeps its records on the disk, and has no durability of its own.
- On the whole server there is no group, no function and no validator, and no migration was ever
  applied, in whatever database that is.

So an export is for moving the records of simple tables. For everything else there is the backup.

## An index

`ddl.CreateIndex` answers when the index is ready, however long that takes. When the connection
breaks meanwhile, the server goes on building, and the program waits like this:

```go
// createIndex makes an index and waits for it, also when the answer is lost on the way.
func createIndex(ctx context.Context, client *shamir.Client, db string) error {
	_, err := client.Run(ctx, db, ddl.CreateIndex("orders", "by_total", ddl.Sorted(query.Field("total"))))
	var failure *shamir.Error
	if errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown {
		return client.WaitIndex(ctx, db, "main", "orders", "by_total")
	}
	return err
}
```

A migration does this by itself. For dropping and renaming an index there is
`Client.WaitIndexChange`, with an id that the program gives the operation before it sends it.
`admin.DDLOpStatusRequest` decodes to `receipt.IndexWork`: `Status` is a `*receipt.IndexOperation`
with an `ID` of `value.RecordID`, a `Kind` of `receipt.IndexWorkKind` and a `State` of
`receipt.IndexWorkState`. `receipt.IndexWorkState.CompletedAt` is a `*time.Time` for either successful state,
including `succeeded_via_crash_recovery`; the index result's `shamir.Result.CompletedAt` is a `*time.Time`.

## Anything else

`shamir.Wait` asks a question of your own again and again. The function gives the state, whether
it is the last one, and an error when nobody could be asked:

```go
isOpen := query.Field("state").Eq("open")
// ...
_, err := shamir.Wait(ctx, func(ctx context.Context) (left int, done bool, err error) {
	open, err := client.Run(ctx, db, query.From("orders").Where(isOpen))
	if err != nil {
		return 0, false, err
	}
	return len(open.Rows), len(open.Rows) == 0, nil
}, shamir.WaitEvery(5*time.Second))
if err != nil {
	return err
}
fmt.Println("everything is paid")
```

```text
everything is paid
```

For data of your own a [subscription](../data/changes.md) is mostly the better way: it asks
nobody and hears of the change at once.

| Waits for | Function |
|---|---|
| a backup, an export | `Client.WaitBackup`, `Client.WaitExport` |
| an index that is built, or dropped or renamed | `Client.WaitIndex`, `Client.WaitIndexChange` |
| a write that new readers do not see yet | `Client.WaitVisible` |
| a replica that has a write of its leader | `Client.WaitReplica` |
| the migrations of a program | `migrate.Set.Up` |
