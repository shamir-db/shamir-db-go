# Changelog

## Initial

- Public Go modules and packages: `shamir`, `query`, `ddl`, `admin`, `migration`, `migrate`, `receipt`, `value`, and the separate `quic` module.
- Client login, pinned server identity, sessions, reconnect, request limits, and TCP, WebSocket, Unix socket, named pipe, and QUIC transports.
- Typed query, DDL, administration, migration, and named-JSON request builders; `Client.Do`, `DoNamed`, `Run`, `Execute`, and generic `Fetch`.
- `NamedJSON` and `DoNamed` are not a reduced or read-only protocol. They accept all operations available to the logged-in user, including explicit `"hmac": "confirm"` for destructive or rights-granting operations; the client supplies the session's tag.
- Typed replies, record decoding, exact values, record ids, timestamps, subscriptions and `Event.Err` for event-level failures, cursors, transactions and `Client.Transact` with typed `FetchTx`, retries after proven conflicts, and journal/change following.
- Subscription events carry individual delivery/read failures in `Event.Err`, distinct from an iteration error that ends the current loop; `ErrCanceled`, the context ending, and failures to read new field names can be resumed with another loop on the same subscription.
- `receipt.Rule.HasDefault` distinguishes an absent default from an explicit null; when decoding a record, its id takes precedence over any stored `_id` field.
- `time.Time` in a struct is encoded as text; known timestamp fields on administrative receipts and root replies decode to UTC `time.Time`, and duration fields to `time.Duration` in their wire units.
- `FollowLog` polls pages from the server's in-memory log. Retrying pages with the same follower retains its position and duplicate tracking; a new follower can repeat lines around a retry.
- Activity, cancellation, shape-statistics, log, audit-log, and metrics controls are standalone operations, not ordinary batch members.
- Schema round-trip guidance preserves nullable and default-presence information and notes that the shown example is not a complete schema clone.
- Typed index status, capped settings, and checked API declarations.
- Guide code blocks and outputs are checked by `TestPages`; inline code names are checked by `TestNames`.
- The outcome of an error follows the transaction it came from, also after its end: `Applied` and `NotApplied` only where that is proven, `OutcomeUnknown` everywhere else. After an administrative operation, which takes effect at once, `Client.Transact` never runs its function again.
- `ErrLoginSilent` and `ErrLoginFull` tell a login that nobody has judged, or that found no place, from a refused one; a proof that would come too late is not sent.
- A client remembers the server key it has proved. A store that another client or an administrator has brought up to date is followed; with `WithPin` only over a change that the pinned key has signed, and only with `TrustRotation`. Without TLS only literal loopback addresses are taken.
