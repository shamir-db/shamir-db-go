# Changelog

## [Unreleased]

### Added
- Initial Go module and package documentation, plus contributor and security
  policy guidance.
- Internal codec of the numeric wire, driven by tables that are generated from the
  server's wire dictionary.
- Internal lowering of named requests, from JSON text or Go values.
- `value.Object`, an object whose members have an order.
- Login with a password and with a key, reconnect and signed requests, internal
  and without a network. First dependencies: `golang.org/x/crypto` for Argon2id
  and `golang.org/x/text` for the normal form of account names.
