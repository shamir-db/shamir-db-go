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
// when that has no answer for 30 seconds, so after 40 seconds of silence at the latest. The
// server ties a connection to the address of the client: when that changes, for example in
// another network, the connection is lost and the next request opens another one.
//
// The package leans on the order in which github.com/quic-go/quic-go ends a connection, which
// the API of that library does not promise. It is tested with v0.67.0. With a version that does
// it in another order the last replies of a server that closes may be lost; the client then
// reports a broken connection, not an end that the server has meant.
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
