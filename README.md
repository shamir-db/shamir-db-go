# ShamirDB client for Go

Go client for [ShamirDB](https://github.com/shamir-db/shamir-db). Work in progress: these
packages build requests and write them in their named JSON form; there is nothing yet that
sends them.

| Package | Builds |
|---|---|
| `query` | reads, filters, expressions, writes, calls, batches, cursors, subscriptions |
| `ddl` | databases, repositories, tables, indexes, schema rules, history, functions, validators |
| `admin` | users, groups, rights, replication, backup, export, activity, login keys, sessions |
| `migration` | migrations of an application, with their checksums |

Licensed under either of [Apache License 2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
