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
- Packages `ddl`, `admin` and `migration`: builders of everything that `query` does not
  build. An operation that destroys something is refused by the server unless its step
  `Confirm` was called. The checksum of a migration is computed here and is the same as in
  the other clients.
- `query.GetRecordRequest`, one record by its id without a batch.
- `value.NewRecordID`, a new id for an operation on an index whose state is asked for later.
