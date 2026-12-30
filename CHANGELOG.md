# Changelog

## [Unreleased]

### Added
- Initial Go module and package documentation, plus contributor and security
  policy guidance.
- Internal codec of the numeric wire, driven by tables that are generated from the
  server's wire dictionary.
- Internal lowering of named requests, from JSON text or Go values.
- `value.Object`, an object whose members have an order.
