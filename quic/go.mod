module github.com/shamir-db/shamir-db-go/quic

go 1.26.0

require (
	github.com/quic-go/quic-go v0.67.0
	github.com/shamir-db/shamir-db-go v0.0.0-00010101000000-000000000000
)

require (
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/coder/websocket v1.8.17 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

// The main module has no release yet, so the version above does not exist. Whoever imports this
// module needs the same line with a path of their own until then, see CONTRIBUTING.md.
replace github.com/shamir-db/shamir-db-go => ../
