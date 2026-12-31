# Contributing

This repository is the Go client for ShamirDB. Its public API and wire support
are still under development; do not assume compatibility guarantees that are
not documented by the server.

## CI and checks

CI targets Linux and Windows with Go 1.26 and Go 1.27. It runs formatting,
`go vet`, `staticcheck`, `go test -race`, `go mod tidy -diff`, `govulncheck`,
and dependency-license review. License review follows only the server's
[`deny.toml`][deny] `[licenses].allow` list; do not add license exceptions.

The permitted local checks are:

```sh
gofmt -d .
go vet ./...
go mod tidy -diff
staticcheck ./...
python3 scripts/check_layout.py
```

All other checks, including tests and `govulncheck`, run in CI only. Do not
build or test locally. `gofmt -d .` reports formatting differences without
editing files.

## Tests against a server

`tests/live` and the examples of the guide run against a real `shamir-server`.
`SHAMIR_SERVER_BIN` names the program; `internal/transport/livetest` starts it
with a configuration and a data directory of its own, stops it in order or kills
it, and starts it again. Without the variable they do not run, which
`go test -v` says.

The CI job `live` builds the server on Linux and Windows from the commit that
`testdata/contract/manifest.json` records and keeps the program by that commit.
None of its tests can go missing in silence:

- The job sets `SHAMIR_LIVE_REQUIRED`, which turns every skip for want of a
  server into a failure. `TestNoneOfTheseGoesWithoutAServer` runs all tests of
  `tests/live` without a server, each new one too, and wants a failure of every
  one. It also refuses `t.Log` and `runtime.GOOS` in their sources: a test that
  finds that it can not run here, says so and returns would have passed.
- The job refuses a log with a skipped test or a skipped part of one.
- It compares the names of all tests and examples in the sources with the names
  of those that passed.

A manual run of the workflow takes another commit in `server_commit`: so a change
of the server is tried against this client before it is merged. The gate of such
a run fails, whatever its tests say, because it says nothing about the contract
of the commit.

A package of live tests has `livetest.Main` as its `TestMain`. `livetest.Shared`
is the server of all its tests, and `livetest.Own` one for a test that stops it.

On Windows the server hears only Ctrl+C, which goes to every program of a
console. `livetest` gives it a console of its own and presses the keys there, by
a helper: the test program itself, started once more. `Main` is prepared for
that; a `TestMain` of another kind calls `livetest.Helper` first, and
`Server.Interrupt` refuses to work without. In a console of its own the server
does not hear the Ctrl+C that ends the tests, so it is in a job of the test
program, with which Windows ends it.

## The guide

The pages are in `docs`, their examples in `docs/examples`, in a folder of the
same name. An example is a function `Example_…` with an `// Output:`; its body
runs by `guide.Run` in a database of its own with the shop that `docs/README.md`
describes. What needs no server stands in `docs/examples/named_test.go`. All of
them are in files of tests, so that nobody imports them.

No example of a page is only text:

- `TestPages` wants each block of Go word by word in one of the sources, each
  output from the example before it, and each example in a page. A line
  `// ...` in a block leaves out lines of the source; what is around it stands in
  one function, in the same order.
- `TestNames` wants each name in the text, such as `query.Field` or
  `Client.Run`, in its package, a name alone, such as `OrderBy`, in one of them,
  and each code among those of the server. `TestLinks` wants a file and a heading
  for each link.
- `TestDefaults` compares the defaults in `docs/program/limits.md` with the
  comments of `shamir.Limits`, and `TestShop` the shop in `docs/README.md` with
  the records of the examples.
- `TestFirstSteps` goes through `docs/first-steps.md` from top to bottom in the
  live job: with its configuration, its password and its two starts of the
  server. It makes the module of the reader, saves the two programs there and
  runs them, and compares what the page says that they print.
- The numbers in the tables of `docs/program/limits.md` and the digits in
  `docs/server/users.md` are tried on the server: so much goes, and one more does
  not. A new row needs a check.

What the text says beside these tables nobody checks.

So write the example first, then copy it into the page.

## Repository layout

Keep each checked directory to at most **7 direct entries** and each checked
source file to at most **1000 physical lines**. The layout checker uses tracked
files; directories named `generated` and `testdata` are excluded from checking
(their directory entry still counts in the parent). Run
`python3 scripts/check_layout.py` to inspect the limits.

## Wire tables

`internal/schema/data/tables.txt` lists every type of the numeric wire with its
members, numbers and defaults. `go generate ./...` makes it from the server's
`wire-dictionary.json` and from `corrections.txt` beside it, which says with a
reason where the codec of the server does something else. The generator writes a
`default_value`, the `as` of a `wire_shape` and the document values of `only_in`
by itself. It stops at everything else that changes the bytes, such as another
`wire_shape` or a `reserved` number, until a line of `corrections.txt` decides
about it. CI fails when the committed file is not the generated one; the artifact
`generated-wire-tables` has the right one. The numeric codec (`internal/wire`) and the named requests
(`internal/named`) read these tables, so neither has numbers of its own.

## The way of a request

`Client.Do` lowers a request (`internal/named`), finds the ids of its field names
(`internal/ids/dictionary`), puts the tags of the session where the word `confirm` stands
(`confirm.go`), sends it (`internal/transport/exchange`) and gives the reply its names
(`internal/ids/naming`). What a refusal proves is decided in `internal/ids/outcome`, whose
lists are those of the server's crate `shamir-query-named`: a code stands there only with
the place in the server that gives it before the first change. When in doubt a code is not
listed, and the outcome is unknown.

Transactions (`tx.go`), cursors and subscriptions belong to a link or a session, so they send
by `Client.runBy` with a carrier of their own, which refuses another link than theirs. A reply
that comes when nobody waits for it any more may have opened something on the server: the
carrier ends it then (`exchange.DoLate`, `Exchange.Subscribe`). The events of a subscription
are named by `naming.Pushes`, the plan of the request that has made it.

The change of the password (`account.go`) has secrets in its two requests, so the session
layer writes them for one link and `Client.tell` sends them there; neither of them becomes text
or passes `Client.Do`. A request that ends its own session, this one or a logout, goes by
`Exchange.DoEnding`: the server reads nothing after it, so the link takes no further request
once the reply has come. The requests of the list `aboutAccounts` may end it, and their reply
does not say so: they go by `Exchange.DoDoubting`, and the link holds everything else back until
a ping has told. A new request about accounts belongs into that list when the server calls
`fence_after_write` or `SessionCut::end` for it. `Exchange.Try` makes a login beside the session,
only to learn whether a password is in effect.

The server tells no client when a long job has ended; everything that waits for one goes through
`shamir.Wait` (`wait.go`). A wait must not trust that a job writes its end: when nothing is at
work any more, it says so. The runner of the migrations (`migrate/up.go`) waits in the same way;
it decides after each question to the journal what comes next, and trusts no answer to an
`Apply` alone. Package `migration` only builds, and a test there keeps the client out of all
packages that do.

`tests/wire/replies` compares the replies with the `reply` rows of `named_vectors.json`,
read from the contract copy when that has the file and from `testdata` until then. Another
answer of the server needs a row there, and a type in package `receipt` with a field for
each of its members. The tests of `tests/transport/client`, and those of the account, of the
waiting and of the migrations beside their code, run the client against a server within the
test (`tests/transport/peer`): `peer.Tree` reads a request and `peer.Numeric` writes a reply by
the names of the wire tables. What only a real server can show is in `tests/live`.

## Builders of requests

Package `query` makes requests, and `internal/named/form` turns the values of a caller
into parts of one; a package with more operations implements `query.Operation` and uses
both. In the place of a mistake a word with a capital letter is the call of that name, one
without is a parameter, and a name of the caller is quoted. `form.Speak` gives the words of
an operation, so that a refusal of `internal/named` is placed in them too. A public type of
request wraps `form.Request` and is made known to the client by `form.Register`. Neither a
refusal nor `%v` of a builder shows a value: refusals quote names only, and each type has a
`Format`. Package `fmt` does not ask it for a field without a capital letter, so a type that
may hold a secret has its values in a `form.Hidden`, as `form.Request`, `form.Entry` and
`draft.Object` do. It holds a function, so two equal builders are never `reflect.DeepEqual`:
tests compare the text of `Named`.

Packages `ddl`, `admin` and `migration` build operations with many members of which most
may be left out. Each of them is a `draft.Object` of `internal/named/draft`: the constructor
names all members in the order of the wire, a step sets one of them. An operation that the
server does only with a tag has the step `Confirm`, which writes the word `confirm`; the
client puts the tag there. What the server refuses always, or takes and does not do, is not
offered. The two operations on the dictionary of a repository are in `draft`, because only
the client sends them. `internal/named/canonical` makes the bytes that a checksum is
computed of, and belongs together with `canonical/` and `security/hmac.rs` of the server;
`schema_migration_canonical_vectors.json` in the contract copy has the bytes of the shared
migrations.

A case of `tests/query` and of `tests/ddl` has the name that the same request has in
`named_vectors.json` of the server, or begins with `go:`. A test walks the wire tables and
names every operation, variant and member of the package's scope that no case uses. A
case that only shows a form which the server refuses is marked with the reason. `notBuilt`
has the rows of `named_vectors.json` that the builders cannot make, with the reason.

## Compared with the TypeScript client

Every public method of `ShamirClient` in `shamir-client-ts`, and what a Go program does. A method
of its own has only what does something itself: it holds secrets, takes several steps, waits, or
clears up an unknown outcome. Everything else is a request for `Client.Do`, or an operation for
`Run` and `Fetch`.

| TypeScript | Go |
|---|---|
| `connect`, `connectLocal`, `connectWithKey` | `Open` with `Password` or `Key` |
| `ping`, `setKeepalive` | `Ping`, `Limits.Quiet` |
| `execute`, `executeWithTouch`, `executeWithReceipts`, `Db.run`, `Db.rows` | `Execute`, `Run`, `Fetch`; the commit is `Result.Transaction` |
| `Db.query`, `Db.withRepo`, `Db.batch`, `Db.drop*` | packages `query` and `ddl` |
| `txBegin`, `txExecute`, `txCommit`, `txRollback`, `Db.tx` | `Begin`, `Tx`, `Transact` |
| `waitForVisibility` | `WaitVisible` |
| `changesSince` | `ChangesSince` |
| `streamCursor`, `probeCursorOp`, `Db.cursor` | `Cursor`, `Rows` |
| `subscriptions`, `pushNamer`, `Db.runLive` | `Subscribe` |
| `getRecord` | `Do(query.GetRecordRequest(...))` |
| `operatorStatus`, `repl` | `Do(admin.StatusRequest())`, `Do(admin.ReplHelloRequest(...))`, `Do(admin.ReplPullRequest(...))` |
| `listActivity`, `listShapeStats`, `resetShapeStats` | `admin.ListActivity`, `ListShapeStats`, `ResetShapeStats` |
| `cancelRequest`, `cancelTx`, `cancelCursorAdmin` | `admin.CancelRequest`, `CancelTx`, `CancelCursor` |
| `listJournalHolds`, `cancelJournalHold` | `admin.ListJournalHolds`, `CancelJournalHold` |
| `startBackup`, `backupStatus`, `cancelBackup` | `admin.StartBackup`, `BackupStatus`, `CancelBackup`, and `WaitBackup` |
| `startExport`, `exportStatus`, `cancelExport` | `admin.StartExport`, `ExportStatus`, `CancelExport`, and `WaitExport` |
| `getDdlOpStatus` | `Do(admin.DDLOpStatusRequest(...))`, and `WaitIndexChange`, `WaitIndex` |
| `createScramUser`, `setSuperuser`, `setReplicator` | `Do(admin.CreateScramUserRequest(...).Confirm())`, `GrantSuperuserRequest` and its like |
| `resolvePrincipal` | `Fetch[receipt.Users](..., admin.ListUsers())` |
| `listAuthKeys`, `revokeAuthKey` | `Do(admin.ListAuthKeysRequest())`, `Do(admin.RevokeAuthKeyRequest(id))` |
| `beginAuthKeyEnrollment`, `authKeyEnrollmentTranscript`, `addAuthKey` | `EnrollKey` |
| `Ed25519Keypair`, `createEd25519HolderSigner` | `GenerateSigner`, `NewSigner` |
| `changePassword` | `ChangePassword` |
| `logout`, `close`, `disconnect` | `Close`, `Do(admin.LogoutRequest())`, `Do(admin.LogoutEverywhereRequest())` |
| `kickSessions` | `Do(admin.KickSessionRequest(...).Confirm())`, `KickAllSessionsRequest` |
| `serverPubKeyPin`, `rotationInProgress`, `serverQueryVersion`, `expiresAtNs` | `Session` |
| `ApplicationMigrationClient` with `status`, `plan`, `applyNext`, `resolveUnknownApply` | `migrate.Set` with `Status`, `Plan`, `Up` |

What Go does not have, and why:

| TypeScript | Reason |
|---|---|
| `reconnect`, `reconnectLocal`, `reconnectState`, `sessionHandle`, `holderSigner`, `generation` | the client continues its session by itself, and the secrets of a session stay inside |
| `sessionId`, `hmacTagHex`, `signOp` | the step `Confirm` of a request says that it is meant, and the client makes the tag |
| `dictionaries`, `onUnroutedFrame` | nobody sees the numbers of field names, and a frame that belongs to nothing ends the connection with an error |
| `trustedPin` | the store of the program has it, and after a login it is `Session().Pin` |
| `kdfUpgradeRequired` | it asks for a change of the password when the administrator has raised `kdf_defaults`, but such a change keeps the parameters of the account, so it would not help |
| `openRestSession` | a Go program has the connection itself; the REST session is for what has only HTTP |
| `readLog`, `readAudit`, `serverMetrics` | the contract copy of this repository is older than these operations: they come with the next one |

The server has no request with which an administrator gives an account another password, and
none that makes a user without sending the password (`AUTH_PROTOCOL.md` 1.2 and 12.1).

## Server contract drift

The server repository at `https://github.com/shamir-db/shamir-db` is the source
of truth for protocol and client-facing contracts.

- Update from the sibling server checkout with
  `python3 -B scripts/contract.py update --repo ../.. --commit SHA`. Local
  updates use committed Git blobs only and are read-only with respect to Git;
  the requested commit must be reachable from at least one local
  `refs/remotes/origin/*` tracking ref. The command does not fetch and refuses
  when no usable origin tracking ref exists or the commit is not reachable.
- Without `--repo`, update reads from the canonical upstream repository
  `https://github.com/shamir-db/shamir-db`; other GitHub repositories are
  rejected. `--commit SHA` selects the requested upstream commit.
- `python3 -B scripts/contract.py check --repo ../..` checks the snapshot
  against the commit recorded in its manifest using committed blobs only;
  `check` also accepts `--commit SHA`, but refuses if it differs from that
  recorded commit.
- `python3 -B scripts/contract.py drift` compares contract content with the
  latest upstream `master`; the weekly drift job is content-only, so unrelated
  server commit movement does not count as contract drift.

The CLI returns 0 for a successful update/check, 1 when check or drift finds
content differences, and 2 for an invalid request or source/access error. Local
update refusal messages begin `contract.py: error:` and distinguish a missing
origin tracking ref (`local update refused: no origin remote-tracking refs are
available`) from a commit outside those refs (`local update refused: commit
<sha> is not reachable from origin remote-tracking refs`). If `--commit` is
omitted, local update selects `HEAD` and applies the same reachability check.
No fetch, worktree source, or non-origin remote is used.

The source-list configuration is `scripts/contract-sources.json`. The snapshot
manifest at `testdata/contract/manifest.json` records the server commit and
SHA-256 hashes of the copied contract files; it does not record the source-list
path. Update and review the source list and snapshot together so the selected
sources and recorded revision describe the same contract snapshot.

[deny]: https://github.com/shamir-db/shamir-db/blob/master/deny.toml
