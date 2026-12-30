// Package quic lets the client of ShamirDB reach a server over QUIC, that is over UDP:
//
//	client, err := shamir.Open(ctx, "shamir+quic://db.example.com:7331",
//		shamir.Password("alice", password), shamir.WithPinFile("pins.json"), quic.Transport())
//
// The server needs a listener for it, `kind: quic` with `profile: tls_exporter`, whose port is
// one of UDP: a firewall or a container that lets TCP through does not let it through by that.
// Without a port in the address it is 7331.
//
// Everything else is as over TCP with TLS: the login is bound to the TLS session of the
// connection, the pin proves the server, WithRoots and WithServerName look at the certificate,
// and a session goes on over a new connection when one was lost. There is one stream, no early
// data, and no way back to TCP by itself: where UDP is blocked, Open ends with ErrConnection
// when Limits.Connect has passed.
//
// Both sides ask every 10 seconds whether the other one is there, and give the connection up
// after 30 seconds of silence. The server ties a connection to the address of the client: when
// that changes, for example in another network, the connection is lost and the next request
// opens another one.
//
// It is a module of its own, so that a program which does not use it downloads and builds no
// QUIC library.
package quic

import (
	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
)

// Transport lets shamir.Open connect to addresses of the form shamir+quic://host:port. It changes
// nothing for the others.
func Transport() shamir.Option { return shamir.WithQUIC(native.Limits{}.Dial) }
