# Changelog

## [Unreleased]

### Added
- Initial Go module and package documentation, plus contributor and security
  policy guidance.
- Internal codec of the numeric wire, driven by tables that are generated from the
  server's wire dictionary.
- Internal lowering of named requests, from JSON text or Go values.
- `value.Object`, an object whose members have an order.
- `value.Reflected` and `value.Computed` for the two values of a document that only the
  server makes.
- `value.ToWire` writes a `big.Int` that fits into 64 bits as that integer.
- Login with a password and with a key, reconnect and signed requests, internal
  and without a network. First dependencies: `golang.org/x/crypto` for Argon2id
  and `golang.org/x/text` for the normal form of account names.
- Package `query`: builders of reads, filters, expressions, writes, calls, batches,
  cursors and subscriptions. A request is written as named JSON text or lowered to the
  numeric wire without text.
- Connections, internal: TCP with TLS 1.3, TCP without TLS on loopback, native
  WebSocket, Unix sockets and named pipes; requests and their replies by number,
  reconnect with growing pauses, and a file for the pins of known servers. New
  dependencies: `github.com/coder/websocket` and `github.com/Microsoft/go-winio`.
- Live tests against a real server on Linux and Windows.
- The client: `shamir.Open` with a password or a key and the pin of the server, `Execute`,
  `Run`, `Fetch`, `Do` and `DoNamed` for requests, `Close`. It learns the ids of field names
  by itself, puts the tags into confirmed operations, opens another connection when one
  breaks, and asks a silent server for a sign of life. `TrustNewServer` needs a store that
  keeps the pin, and `WithPin` beside a store fills an empty one. A proved pin stays remembered
  by the running client if its store entry is lost.
- Results with rows as Go maps, `Decode` into structs with the tag `shamir`, and package
  `receipt` with types for the answers of administrative operations. Members of a newer
  server are named in `Reply.Unread`.
- One type of error, `*shamir.Error`, with the code, the place in the request and whether
  the request was applied, not applied, or nobody knows.
- Packages `ddl`, `admin` and `migration`: builders of everything that `query` does not
  build. An operation that destroys something is refused by the server unless its step
  `Confirm` was called. The checksum of a migration is computed here and is the same as in
  the other clients.
- `query.GetRecordRequest`, one record by its id without a batch.
- Transactions of several requests: `Client.Begin` with `Tx.Execute`, `Run`, `Commit` and
  `Rollback`, and `shamir.Transact`, which can do all of it again after a proven conflict
  (`TxRepeats`). `Error.Restart` marks such a conflict.
- Results and copied rows keep the live transaction outcome through decoding, even after the
  transaction ends. A cut during password proof leaves the login outcome ambiguous, and a late
  proof can expire. Login errors distinguish refused, silent and full logins; plain connections
  require literal loopback IP addresses, and confirmed operations use the session of the link that
  sends them.
- `Client.Cursor` with an iterator over the rows, and `shamir.Rows` for rows of a type.
- `Client.ChangesSince`, an iterator over the commits in the journal of a repository, with the
  position to go on from. A journal that does not go back so far is `ErrJournalGap`, and
  versions that end before the position are `ErrRepositoryReplaced`. A repository that was made
  again and has come further does not show: its example compares `LineageID` and `HistoryEpoch`.
- `Client.Subscribe`: the records that are there, the changes after them, and the results of a
  batch or a call for each change, all with names. The end of a subscription is always an
  error that says why and how to go on. `Do` still refuses a subscription.
- `value.NewRecordID`, a new id for an operation on an index whose state is asked for later.
- `Client.ChangePassword`: the server gets neither of the two passwords, the client goes on with
  the new one, and after a lost answer it finds out whether the change is in effect.
  `ActiveKeys` says what becomes of the login keys.
- `Client.EnrollKey` and `shamir.GenerateSigner`: a login key for the own account, and for
  another user with `admin.ForUser`. `LoginKey.Credentials` log in with it.
- Package `migrate`: a `Set` of migrations whose method `Up` applies what a database lacks, at
  every start of a program and from several programs at once, and takes up what was interrupted;
  `Status` and `Plan` compare a database with the program. A migration that was edited is
  `ErrChanged`, missing numbers are `ErrGap`, a program older than the database gets `ErrAhead`,
  and a read replica answers with `ErrReadReplica`.
- `Migration.ID` and `Migration.Ordinal`.
- `Client.Session`: the account, the end of the session, the version of the query language, the
  pin of the server, and a change of its key that is under way.
- Waiting for what the server does on its own, bounded by the context: `Client.WaitBackup`,
  `WaitExport`, `WaitIndex`, `WaitIndexChange`, `WaitReplica` and `WaitVisible`, and
  `shamir.Wait` for a question of the program. `WaitEvery` sets the pause, a second by default.
- What a server tells a superuser about itself: `admin.ReadLog` with the lines of its log,
  `admin.ReadAudit` with the records of its audit log, whose details have their names, and
  `admin.ServerMetrics`. `Client.FollowLog` makes a follower with `Pages(ctx)` and `Position()`;
  it tracks empty filtered progress, reports gaps and may repeat lines after making a new follower.
  It immediately repolls new lines up to 1024 before pausing, and pauses on idle pages. `Until` is
  refused. The database name only serves the request; the ring holds at most 1024 lines across all
  levels, and `Limit` is bounded by the ring and reply. `Lost` includes lines excluded by filters.
  Check `FileChange` before `Continuation`: `rotated` means restart without passing a continuation,
  and `unavailable` means wait and retry, even for an empty page or unchanged continuation. Log
  messages may contain user data, and causes can repeat request data. Each of the three operations
  is alone in its batch, and all nine standalone controls are documented below.
- The codes `ErrInvalidPassword`, `ErrJobFailed` and `ErrResyncRequired`.
- A guide in `docs`, from the start of a server to a program with migrations, subscriptions and
  login keys. Its examples run against a real server, and a test compares the pages with them.
- Comments for all codes of the server that have a constant, and for what an operation answers.
- QUIC, for addresses of the form `shamir+quic://db.example.com:7331`, with the option
  `quic.Transport()` of the new module `github.com/shamir-db/shamir-db-go/quic`. It is a module
  of its own, so that `github.com/quic-go/quic-go` comes only to those who use it.
  `shamir.WithQUIC` is what it registers its connections with: the client makes the TLS
  configuration, takes the value that binds the login out of the TLS state itself, and refuses a
  connection that asks less of the server.
- `query.Insert`, `Update` and `Upsert` take structs with the tag `shamir`, pointers to them and,
  for an insert, a slice of them, by the same rules as `Decode`. Structs stand in a map of a record
  too. The option `omitzero` leaves out the zero value of a field, and `nullzero` writes it as null.
  The `_id` that a record has from reading is left out of a change, and refused in a new record.
  The key of an upsert is no struct.
- `receipt.Rule.HasDefault` distinguishes an absent default from an explicit null default.
- `ListActivity`, `CancelRequest`, `CancelTx`, `CancelCursor`, `ListShapeStats`,
  `ResetShapeStats`, `ReadLog`, `ReadAudit` and `ServerMetrics` are standalone controls: each must
  be the only top-level operation, outside a transaction and not nested. Only `ListActivity` and
  `ListShapeStats` allow execution conditions.
- The changes of an update can be a row of another operation, `query.Result("a").First()`.

### Changed
- In a read, names that nobody has written yet get ids by name order as in the Rust named-form
  crate; that ordering is not a claim about all clients.
- `null` is a value as the default of a rule, `ddl.FieldRule.Default(nil)`, and as what an aggregate
  counts, `query.Count(query.Literal(nil))`. It was refused, or taken for nothing given. In a
  migration the default null is still refused.
- `query.Record` is a constraint that every type meets, because Go has none for a struct with tags.
  `query.Update`, `UpdateAll` and `Upsert` have no type parameters any more and take any value, so
  `query.Change` is gone. What is no record is refused with the request, no longer by the compiler.
- A place in a request that repeats itself without end, such as that of a map in itself, is cut.
- A value, an expression or a filter that is reached in several ways counts as often as it is
  written, so a few pointers can not keep the program at work or fill its memory: more than the
  2,097,152 values or the 16 MiB of a request are refused while the request is made.
- `Client.WaitExport` gives `ErrNotFound`, as the other functions that wait do, when the session
  has no export, for example because the client has logged in again meanwhile. It gave the code
  `online_export_not_found`.
- The client waits for room when the server has got more requests of its session than it takes in a
  second. It is quiet for a tenth of a second, and for up to a second as long as no answer shows
  that the server takes some, then it sends the refused requests again, before all others and as
  often as their contexts allow. `Limits.Retries` does not count that. So a call that failed at
  once with `ErrRateLimited` waits now: at most until its context ends, or for the 35 seconds of
  `Limits.Request` when that has no deadline, and for as long as it takes when `Limits.Request` is
  negative.
- `ErrRateLimited` is no more the `Code` of an error: `errors.Is` finds it beside `ErrCanceled` when
  the context has ended before there was room. The outcome is `NotApplied` then and
  `Error.Retryable` is set, which it never was with `ErrCanceled` before.
- `query.Query.After` is a mistake of the request without `OrderBy`, with another number of values
  than `OrderBy` has fields, with `GroupBy`, `Distinct`, aggregates or `History`, and with a
  `Where` beside `AsOf`. In a batch without a transaction the client refuses it with a `Where`,
  several fields, the record id as the order, `CountTotal` or without a `Limit`, where the server
  is certain to do so. The error is `ErrInvalid` in the place of `ErrValidation`, and nothing of
  the batch has run.

### Fixed
- `WithPin` stays bound to the expected key across links; a changed pin store is an identity mismatch, not an environment error or retry. Pins do not stop a live relay on plain connections.
- When the server refuses the opening of a transaction, its commit or its rollback after the caller
  has gone, or fails over it, the next `Client.Begin` goes on. It waited in vain for the end of a
  transaction that nobody had, after an opening until the connection ended.
- After `admin.LogoutRequest`, `LogoutEverywhereRequest` or a `KickAllSessionsRequest` for the
  own account the next request opens another session. It could go over the connection that the
  server no longer reads, and fail. After any other request that may have ended the own session,
  such as a revoked login key or a new role, the client asks the server first whether it is
  still there.
- `Client.SetCredentials` takes the same account in other letters, `Alice` and `alice`.
- A former password is cleared as soon as no login uses it, not only by `Close`.
- `query.Insert` refuses field names such as `$ref` and `$fn`, which the server takes in no
  new record.
- The refusal of a filter on the record id says what to use in its place.
- The kinds of the operations of a schema migration were read one number too low.
- The comment of `query.SubscribeOp.FromVersion`: the changes begin with that version, not
  after it.
- The example of `Client.Subscribe` also goes on when the session has come to its end, which is
  after 8 hours at the latest, and when the server is away for longer than an attempt waits for it.
- The comments of `Client.ChangesSince`, `ddl.ChangesSince` and `ddl.DescribeRepo`: they are for a
  superuser, and others have a subscription with `FromVersion`.
- The comment of `query.Query.After` says when the server takes it: outside of a transaction only
  with a sorted index of the one field of `OrderBy`, a `Limit` and no condition.
- The comment of `admin.StartExport` says what the server does not export.
- The comment of `Cursor`: a page costs the whole query only with an order that no index has, with
  groups or with sums. Those of `PageSize` and `query.MaxResultSize`: an answer above 16 MiB breaks
  the connection.
- The comment of `query.Batch`: its operations run one after the other.
- `OutcomeUnknown` advises no more to send what is missing: it may still come.
- `Decode` of bytes into an array whose items have a type based on `uint8` panicked.
