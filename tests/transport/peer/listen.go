// Package peer is a server within a test: it listens on every transport, takes
// logins and requests, and can stop at any byte. Its WebSocket and its frames are
// written here, not with the code under test.
package peer

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

// Kinds are all transports that this module brings, by the names of their tests.
var Kinds = map[string]address.Kind{
	"tls": address.TLS, "plain": address.Plain, "websocket": address.WebSocket, "local": address.Local,
}

// Listener takes the connections of one transport.
type Listener struct {
	Endpoint address.Endpoint
	inner    net.Listener
}

// certificate signs itself. It is for the loopback addresses.
var certificate = sync.OnceValues(func() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "peer"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, err
})

// Certificate is that of every listener.
func Certificate(t testing.TB) tls.Certificate {
	t.Helper()
	own, err := certificate()
	if err != nil {
		t.Fatal(err)
	}
	return own
}

// Roots has the certificate of every listener.
func Roots(t testing.TB) *x509.CertPool {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(Certificate(t).Leaf)
	return roots
}

// Secured is a connection with TLS within it, as QUIC has it.
type Secured interface {
	net.Conn
	ConnectionState() tls.ConnectionState
	// Cut ends the connection without a word of the server. Close is the word.
	Cut()
}

type cutter struct{ Secured }

func (c cutter) Close() error {
	c.Cut()
	return nil
}

// On takes the connections of a listener that another module brings, all of them Secured. It
// is closed with the test.
func On(t testing.TB, endpoint address.Endpoint, inner net.Listener) *Listener {
	t.Helper()
	t.Cleanup(func() { _ = inner.Close() })
	return &Listener{Endpoint: endpoint, inner: inner}
}

// Listen opens a listener that is closed with the test. The one of the kind QUIC is no QUIC,
// which this module does not have: it has its TLS over TCP, to test what a client does with
// the connections of a dialer.
func Listen(t testing.TB, kind address.Kind) *Listener {
	t.Helper()
	var inner net.Listener
	var endpoint address.Endpoint
	var err error
	if kind == address.Local {
		path := ""
		inner, path = ListenLocal(t)
		endpoint, err = address.NewLocal(path)
	} else if inner, err = net.Listen("tcp", "127.0.0.1:0"); err == nil {
		endpoint, err = address.New(kind, "127.0.0.1", uint16(inner.Addr().(*net.TCPAddr).Port))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	return &Listener{Endpoint: endpoint, inner: inner}
}

// ListenLocal opens a local listener that is closed with the test.
func ListenLocal(t testing.TB) (net.Listener, string) {
	t.Helper()
	path := localPath(t)
	inner, err := listenLocal(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	return inner, path
}

// Close stops listening.
func (l *Listener) Close() { _ = l.inner.Close() }

// AcceptRaw takes a connection as it is: no TLS and no upgrade.
func (l *Listener) AcceptRaw() (net.Conn, error) { return l.inner.Accept() }

// Accept takes a connection and finishes TLS and the WebSocket upgrade.
func (l *Listener) Accept() (*Conn, error) {
	raw, err := l.inner.Accept()
	if err != nil {
		return nil, err
	}
	c, err := l.finish(raw)
	if err != nil {
		_ = raw.Close()
	}
	return c, err
}

func (l *Listener) finish(raw net.Conn) (*Conn, error) {
	if own, isSecured := raw.(Secured); isSecured {
		binding, err := identity.QUICTLS(own.ConnectionState())
		return newConn(own, cutter{own}, binding), err
	}
	switch l.Endpoint.Kind() {
	case address.Local:
		return newConn(raw, raw, identity.LocalSocket()), nil
	case address.Plain:
		binding, err := identity.PlainTCP(raw.RemoteAddr().(*net.TCPAddr).AddrPort().Addr())
		return newConn(raw, raw, binding), err
	}
	c, err := l.secure(raw)
	if err != nil || l.Endpoint.Kind() != address.WebSocket {
		return c, err
	}
	request, err := c.ReadUpgrade()
	if err != nil {
		return nil, err
	}
	return c, c.Agree(request)
}

// AcceptTLS takes a connection and finishes TLS only.
func (l *Listener) AcceptTLS() (*Conn, error) {
	raw, err := l.inner.Accept()
	if err != nil {
		return nil, err
	}
	return l.secure(raw)
}

func (l *Listener) secure(raw net.Conn) (*Conn, error) {
	own, err := certificate()
	if err != nil {
		return nil, err
	}
	// A client that says nothing must not hold the end of the test.
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = raw.SetDeadline(time.Time{}) }()
	config, bind := &tls.Config{Certificates: []tls.Certificate{own}, MinVersion: tls.VersionTLS13}, identity.TLS
	switch l.Endpoint.Kind() {
	case address.WebSocket:
		bind = identity.WebSocketTLS
	case address.QUIC:
		config.NextProtos, bind = []string{"shamir/1"}, identity.QUICTLS
	}
	// The same for every connection, or no client could continue a session of TLS.
	config.SetSessionTicketKeys([][32]byte{{1}})
	stream := tls.Server(raw, config)
	if err := stream.Handshake(); err != nil {
		return nil, fmt.Errorf("the TLS handshake: %w", err)
	}
	binding, err := bind(stream.ConnectionState())
	return newConn(stream, raw, binding), err
}
