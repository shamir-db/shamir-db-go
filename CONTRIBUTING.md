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

## The module quic

`quic/` is a module of its own with the dependency `github.com/quic-go/quic-go`, so that a
program which does not use it downloads and builds no QUIC library. The Go commands of one
module do not reach the other: run `go vet ./...` and `go mod tidy -diff` in both directories. In
CI the job `quic` has all checks of the main module for it, the job `test` fails when the main
module depends on `quic-go`, and `live` runs `tests/live` of both. The main module must never
import `quic`, its tests neither, so the rows of QUIC are in `quic/tests`; they use the server
within a test (`tests/transport/peer`) with the listener of `quic/tests/listen`, and the harness
of the live tests (`internal/transport/livetest`).

The code that others build uses the public API of the main module only: `shamir.WithQUIC`,
`QUICDialer` and `QUICConn`. Go would let it import `internal/` as well, but then a program with a
newer main module could fail to build: Go takes the newest version that anybody asks for, and
nothing promises that its `internal/` is still the same. The tests may import it, but only below
`quic/tests`: `go mod tidy` of a program reads the tests beside the packages that it imports.
`quic/tests/module` checks both rules. `QUICConn` gets no further methods; `config` or a new option
has to do.

The two are released one after the other. First the main module gets its tag `vX.Y.Z`. When
`quic` needs something of it, `quic/go.mod` names that version, and then `quic` gets a tag
of its own, `quic/vX.Y.Z`, with numbers that have nothing to do with the others. Until the main
module has its first release the version in `quic/go.mod` does not exist, and only the `replace`
there makes the module work, which holds in this repository and nowhere else: a program can not
use the module yet without a `replace` of its own. The `replace` stays afterwards, so that both
are always tested together. Before a tag `quic/vX.Y.Z` run the workflow `quic without replace` by
hand: it builds and tests the module with the version that `quic/go.mod` names, as a program gets
it. GitHub offers the workflow once it is on `master`.

Both modules have to agree on the libraries of the main one, which are indirect in `quic/go.mod`.
Dependabot has one group for both directories. When a pull request of it changes only one of them,
or somebody changes a library by hand, run `go mod tidy` in `quic` too and commit the result.

`quic/internal/native/tail.go` leans on the order in which the library writes its log and ends
its streams, because the library throws away at a close what nobody has read. That is tested with
v0.67.0; name the version there and in `quic/doc.go` when it changes. `TestNothingIsLostAtAClose`
watches over the order: look at it first when a new version of `quic-go` fails. The bounds in `limits.go` are those of `crates/net/shamir-transport-quic` and
`TRANSPORT_QUIC.md` of the server.

## Tests against a server

`tests/live` of both modules and the examples of the guide run against a real
`shamir-server`. `SHAMIR_SERVER_BIN` names the program;
`internal/transport/livetest` starts it for all of them with a configuration and
a data directory of its own, stops it in order or kills it, and starts it again.
The configuration `livetest.QUIC` has two listeners more, one for the module
`quic` and one for browsers. Without the variable the tests do not run, which
`go test -v` says.

The CI job `live` builds the server on Linux and Windows from the commit that
`testdata/contract/manifest.json` records and keeps the program by that commit.
None of its tests can go missing in silence:

- The job sets `SHAMIR_LIVE_REQUIRED`, which turns every skip for want of a
  server into a failure. `TestNoneOfTheseGoesWithoutAServer`, in `tests/live` of
  both modules, runs all tests of its package without a server, each new one too,
  and wants a failure of every one. It also refuses `t.Log` and `runtime.GOOS` in
  their sources: a test that finds that it can not run here, says so and returns
  would have passed.
- The job refuses a log with a skipped test or a skipped part of one.
- It compares, for each module, the names of all tests and examples in the
  sources, whatever their files are called, with the names of those that passed.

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
program, with which Windows ends it (`TestServerEndsWithItsTests`).

Two things may stay behind when a test program ends in the middle, by a panic,
its `-timeout` or a kill: on Linux the server, which nobody ends then, and on both
systems its directory `shamir-go…` in the one for temporary files.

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
  one function, in the same order. What a page shows of the module `quic` stands
  in `quic/tests/live`, because the main module must not import it.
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
- The digits in `docs/server/users.md` and the numbers in the tables of
  `docs/program/limits.md` are tried on the server: so much goes, and one more
  does not. A new row needs a check, or a reason in `numbers_test.go` why it has
  none.

Not tried on the server are, in `limits.md`, the time that a batch may take, and
in the column "Most" the operations and the bytes, because a server as it is
delivered allows less; of that only the 100 operations are tried, not the 60
seconds and the 64 MiB. That a request has 16 MiB at most is compared with a
constant of the client, an answer of that size is tried. The defaults of a client
are compared with the comments of `shamir.Limits`, not with the constants behind
them. And nobody checks what the text says beside these tables.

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

One refusal never comes so far: `rate_limited`, with which the server answers a request unread
because the session has sent too many in a second. The link holds its requests back then and
sends the refused ones again (`internal/transport/link/pace.go`), so whatever goes over a link has
that, a logout too, and no carrier needs anything for it. A body that was sent is kept for that
until its reply comes. The link gives no other request a second time, and none whose caller has
gone: whoever hears an answer late gets the refusal then, this one and every other, and gives back
what was waiting for the answer.

What the server is certain to refuse, but only in the middle of a batch, the client refuses before
(`after.go`). Such a rule needs the place in the server, and must hold wherever the operation
stands: one that may be left out, by a `When`, a loop without a turn or a reference to such a one, is
sent. `TestPagesOfAServer` of `tests/live` asks a real server about the same shapes.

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

`tests/wire/replies` compares the replies with the `reply` rows of `named_vectors.json` in the
contract copy. Another answer of the server needs a row there, and a type in package `receipt`
with a field for each of its members. An administrative reply that is only a list of values gets
its names from `adminReplies` in `internal/ids/naming/words.go`, which is compared with
`admin_reply_members.json`. The tests of `tests/transport/client`, and those of the account, of the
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

The tags of a struct are read in one place, `internal/ids/layout`, for `shamir.Decode` and for
`internal/ids/layout/writing`, which makes the trees of records. It has a plan for each type and
refuses one that `Decode` does not read: what one of the two learns, the other one learns too, and
the round trips of `tests/transport/client` and `tests/live` get a field of that type.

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
`named_vectors.json` of the server, or begins with `go:`. `TestRowsOfTheSharedVectors` in both
compares the bytes of each case with those of its row, by `tests/wire/vectors`, and wants a case
for every row that is not in `notBuilt`, which has the rows that the builders cannot make, with
the reason. Another test walks the wire tables and names every operation, variant and member of
the package's scope that no case uses. A case that only shows a form which the server refuses is
marked with the reason.

## Compared with the TypeScript client

Every public method of `ShamirClient` in `shamir-client-ts`, and what a Go program does. A method
of its own has only what does something itself: it holds secrets, takes several steps, waits, or
clears up an unknown outcome. Everything else is a request for `Client.Do`, or an operation for
`Run` and `Fetch`.

| TypeScript | Go |
|---|---|
| `connect`, `connectLocal`, `connectWithKey`, `connectLocalWithKey` | `shamir.Open` with `shamir.Password` or `shamir.Key`; address selects transport, and `shamir.Option`s configure pinning, trust and timeouts |
| `ping`, `setKeepalive` | `(*shamir.Client).Ping`, `shamir.Limits.Quiet` |
| `execute`, `executeWithTouch`, `executeWithReceipts`, `Db.run`, `Db.rows` | `(*shamir.Client).Execute`, `(*shamir.Client).Run`; `shamir.Fetch` decodes one operation; Go has no `executeWithReceipts` helper. `Results` exposes batch `ID`, execution `Plan`, `EdgeProvenance`, `Duration` and transaction metadata; each `Result` exposes page, query `Stats`/`Explain`, versions, operation state and completion time where present |
| `Db.query`, `Db.withRepo`, `Db.batch`, `Db.drop*` | builders in `query` and `ddl` (Go has no `Db` handle) |
| `txBegin`, `txExecute`, `txCommit`, `txRollback`, `Db.tx` | `(*shamir.Client).Begin`, `(*shamir.Tx).Execute` / `Commit` / `Rollback`; `shamir.Transact` can retry its callback only after a proven conflict |
| `waitForVisibility` | `(*shamir.Client).WaitVisible`; transactions can request the same wait with `shamir.TxWaitVisible` or `shamir.TxWaitVisibleFor` |
| `changesSince` | `(*shamir.Client).ChangesSince` returns a `*shamir.Journal`; iterate `Journal.Commits(ctx)` |
| `getRecord` | Go `(*shamir.Client).Do(query.GetRecordRequest(...))`; the reply's `Page` holds its record |
| `ParseNamedReply`, `DoNamed` | `shamir.ParseNamedReply(answer, request)` checks a named answer against its original request and returns `*shamir.Reply` or `*shamir.Error`; `(*shamir.Client).DoNamed` sends named JSON and returns named JSON |
| `streamCursor`, `probeCursorOp`, `Db.cursor` | Go has no separate probe operation: `(*shamir.Client).Cursor` opens and fetches the first page; `(*shamir.Cursor).Rows` streams rows, and `SetPageSize` changes later fetches (zero refused) |
| `Db.runLive`, `subscriptions`, `pushNamer` | Go `(*shamir.Client).Subscribe` is a separate managed request. `send.go` refuses a subscription inside `Run`/`Execute`: nobody there would read the stream the server sends |
| `operatorStatus`, `repl` | `(*shamir.Client).Do(admin.StatusRequest())`, `(*shamir.Client).Do(admin.ReplHelloRequest(...))`, `(*shamir.Client).Do(admin.ReplPullRequest(...))` |
| `listActivity` | `admin.ListActivity` builds an operation for a batch; decode with `shamir.Fetch[receipt.Activities](..., op)`, including `Page.Rows` and `Page.Continuation` |
| `Query.where`, `andWhere`, `orWhere` | `query.Query.Where`, `query.Query.OrWhere`; TS `where` replaces, Go `Where` calls and arguments combine with AND |
| `listShapeStats`, `resetShapeStats` | TS has client methods; Go `admin.ListShapeStats` / `admin.ResetShapeStats` build batch operations |
| `cancelRequest`, `cancelTx`, `cancelCursorAdmin` | `admin.CancelRequest`, `admin.CancelTx`, `admin.CancelCursor` build standalone operations; `Client.Execute` expects batch results, so send with `client.Do(ctx, query.ExecuteRequest(db, query.NewBatch().Add("cancel", admin.CancelTx(handle))))` (use the corresponding builder) |
| `readLog`, `readAudit`, `serverMetrics` | `admin.ReadLog`, `admin.ReadAudit`, `admin.ServerMetrics` build batch operations for `client.Run`; `(*shamir.Client).FollowLog` polls the log |
| `listJournalHolds`, `cancelJournalHold` | `admin.ListJournalHolds`, `admin.CancelJournalHold` build batch operations; send via `client.Run` or `client.Execute` |
| `startBackup`, `backupStatus`, `cancelBackup` | `admin.StartBackup`, `admin.BackupStatus`, `admin.CancelBackup` each build a `query.Operation`; `(*shamir.Client).WaitBackup` waits |
| `startExport`, `exportStatus`, `cancelExport` | `admin.StartExport`, `admin.ExportStatus`, `admin.CancelExport` each build a `query.Operation`; `(*shamir.Client).WaitExport` waits |
| `getDdlOpStatus` | TypeScript polls status; Go offers `admin.DDLOpStatusRequest` and wait helpers `WaitIndexChange` / `WaitIndex` |
| `createScramUser`, `setSuperuser`, `setReplicator` | `admin.CreateScramUserRequest(...).Confirm()` and confirmed `admin.GrantSuperuserRequest` / `admin.GrantReplicatorRequest` via `Client.Do` |
| `resolvePrincipal` | TypeScript method returns server-assigned `principal64` or errors for unknown username; Go requires listing users and matching name to `User.ID` |
| `listAuthKeys`, `revokeAuthKey` | `admin.ListAuthKeysRequest` / `admin.RevokeAuthKeyRequest` via `Client.Do`; `admin.ForUser(name)` targets another user's keys for a superuser |
| `beginAuthKeyEnrollment`, `authKeyEnrollmentTranscript`, `addAuthKey` | `(*shamir.Client).EnrollKey`; pass `admin.ForUser(name)` to enroll for another user as a superuser. `receipt.AuthKeyEnrollmentChallenge.ExpiresAt` is a `time.Time` |
| `Ed25519Keypair`, `createEd25519HolderSigner` | `shamir.GenerateSigner`, `shamir.NewSigner` |
| `changePassword` | `(*shamir.Client).ChangePassword` with `KeepActiveKeys` or `RevokeActiveKeys` |
| `logout`, `close`, `disconnect` | `Client.Close` closes the client; `admin.LogoutRequest` ends the current session, and `admin.LogoutEverywhereRequest` ends all sessions |
| `kickSessions` | `admin.KickSessionRequest` / `admin.KickAllSessionsRequest` via `Client.Do` |
| `serverPubKeyPin`, `rotationInProgress`, `serverQueryVersion`, `expiresAtNs` | `Client.Session()` exposes `Pin`, `Change`, `QueryVersion` and `Ends`; a signed rotation's deadline is `Session().Change.Until` |
| `ApplicationMigrationClient` (`status`, `plan`, `applyNext`, `resolveUnknownApply`) | `migrate.Set` with `Status`, `Plan`, and `Up` |

What Go does not have, and why:

| TypeScript | Go |
|---|---|
| `reconnect`, `reconnectLocal`, `reconnectState`, `sessionHandle`, `holderSigner`, `generation` | Go resumes sessions internally; no reconnect-state, handle or holder-signer API is exposed |
| `sessionId`, `hmacTagHex`, `signOp` | Go marks gated requests with `Confirm` and calculates the HMAC internally |
| `dictionaries`, `onUnroutedFrame` | field-name ids stay internal; an unrouted frame ends the connection with an error |
| `trustedPin` | TS connect options can require a pin; Go reports authenticated `Session().Pin` and configures expected pins with `shamir.WithPin` or a pin store |
| `kdfUpgradeRequired` | TS login advises upgrading password KDF parameters when needed; Go has no such advisory, and `ChangePassword` keeps the account's existing KDF parameters, so it would not perform that upgrade |
| `openRestSession` | Go has the connection itself; the REST session is for what has only HTTP |
| `permission`, `scopeGlobal`, `scopeDatabase`, `scopeRepo`, `scopeTable` | TS has builders for permission data, but no client operation sends it; Go has no permission operation |
| `audience` | TS login has an audience option (default `shamir-db`); Go uses the server's fixed `shamir-db` audience, which is not configurable by the client |
| `clientAction` on `ShamirDbError` | Go `*shamir.Error` exposes `Code`, `Message`, `Outcome` and `Retryable`; the next action depends on whether nothing was applied, it was applied, or its effect is unknown, so one `clientAction` label would hide the outcome distinction |
| `unknownOutcome`, `outcome`, `retryable` on `ShamirDbError` | Go `*shamir.Error` has `Outcome` and `Retryable`; `Outcome` carries uncertainty not derivable from code alone |

### Entry points and convenience exports

| TypeScript | Go |
|---|---|
| TypeScript's `ShamirClient` connection methods (`connect`, `connectLocal`, key login, reconnect) | Go `shamir.Open`; the address selects transport, and `shamir.Option`s configure trust/pinning and timeouts |
| TypeScript exported factories and public core types | TS exposes these at package entry points; Go uses `shamir.Open` and packages, with no `Db`/`CursorIterator` wrapper |
| TypeScript options exports | Go uses typed options beside the relevant API, including `shamir.Option`, `shamir.CursorOption`, `shamir.WaitOption`, `shamir.TxOption`, `shamir.ChangesOption`, and `admin.KeyOption` |
| TypeScript call signal/deadline options | Go calls take `context.Context`; `shamir.Limits` configures connection, login, request, write, quiet, answer, concurrency and retry settings |
| `listAllActivity(client, db, request, maxPages)` | TS async generator from the activity barrel accepts an optional starting continuation, pages up to its 1–1000 cap, and stops at cap or end continuation; Go pages with `admin.ListActivity(...).After(...)` batch operations |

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
- After an update change the line `git checkout` in `docs/first-steps.md` to the
  same commit: `TestFirstSteps` compares it with the manifest, so that the page
  builds the server that is tested.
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
