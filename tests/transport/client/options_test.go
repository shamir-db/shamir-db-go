package client_test

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// opens wants one more login to succeed, and ends it.
func opens(t *testing.T, what, addr string, credentials shamir.Credentials, options ...shamir.Option) {
	t.Helper()
	client, err := shamir.Open(patient(t), addr, credentials, options...)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if err := client.Close(patient(t)); err != nil {
		t.Errorf("%s: closing: %v", what, err)
	}
}

func TestPinFile(t *testing.T) {
	server, addr := serve(t, newDatabase())
	password := shamir.Password(peer.Account, peer.Password)
	dir := t.TempDir()
	// The umask of some systems lets the group write there.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := shamir.WithPinFile(filepath.Join(dir, "pins.json"))

	_, err := shamir.Open(patient(t), addr, password, file)
	wantError(t, "a server that is not in the file", err, shamir.ErrUnknownServer, shamir.NotApplied)
	opens(t, "a server that is trusted at first sight", addr, password, file, shamir.TrustNewServer())
	opens(t, "a server of the file", addr, password, file)

	// A new key that the old one has signed is followed only where that is allowed.
	server.Rotate(t)
	_, err = shamir.Open(patient(t), addr, password, file)
	if failure := wantError(t, "a new key", err, shamir.ErrPinRotated, shamir.NotApplied); failure.ServerPin == nil || *failure.ServerPin != shamir.Pin(server.Pin()) {
		t.Errorf("the error shows the pin %v", failure.ServerPin)
	}
	if errors.Is(err, shamir.ErrPinMismatch) {
		t.Error("a signed change looks like another server")
	}
	opens(t, "a new key that is followed", addr, password, file, shamir.TrustRotation())
	server.ReplaceKey(t)
	_, err = shamir.Open(patient(t), addr, password, file, shamir.TrustRotation(), shamir.TrustNewServer())
	wantError(t, "a key that the last one has not signed", err, shamir.ErrPinMismatch, shamir.NotApplied)

	_, err = shamir.Open(patient(t), addr, password, shamir.WithPinFile(""))
	wantError(t, "no path", err, shamir.ErrInvalid, shamir.NotApplied)
}

// memory is a store of the caller.
type memory struct {
	mu   sync.Mutex
	pins map[string]shamir.Pin
}

func (m *memory) Pin(_ context.Context, server string) (*shamir.Pin, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pin, known := m.pins[server]; known {
		return &pin, nil
	}
	return nil, nil
}

func (m *memory) Save(_ context.Context, server string, previous *shamir.Pin, pin shamir.Pin) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stored, known := m.pins[server]; known != (previous != nil) || known && stored != *previous {
		return shamir.ErrPinChanged
	}
	m.pins[server] = pin
	return nil
}

func TestPinsOfTheCaller(t *testing.T) {
	server := peer.NewServer(t)
	server.Handle = newDatabase().Handle
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	addr, password := l.Endpoint.String(), shamir.Password(peer.Account, peer.Password)
	store := &memory{pins: map[string]shamir.Pin{}}
	_, err := shamir.Open(patient(t), addr, password, shamir.WithPins(store))
	wantError(t, "a server that is not in the store", err, shamir.ErrUnknownServer, shamir.NotApplied)
	opens(t, "a server that is trusted at first sight", addr, password, shamir.WithPins(store), shamir.TrustNewServer())
	if pin := store.pins[l.Endpoint.Authority()]; pin != shamir.Pin(server.Pin()) {
		t.Errorf("the store has %v", store.pins)
	}
	opens(t, "a server of the store", addr, password, shamir.WithPins(store))
	unknown := func(context.Context, string) (*shamir.Pin, error) { return nil, nil }
	_, err = shamir.Open(patient(t), addr, password, shamir.WithPinFunc(unknown))
	wantError(t, "a server that the function does not know", err, shamir.ErrUnknownServer, shamir.NotApplied)
	for name, option := range map[string]shamir.Option{"no store": shamir.WithPins(nil), "no function": shamir.WithPinFunc(nil)} {
		_, err := shamir.Open(patient(t), addr, password, option)
		wantError(t, name, err, shamir.ErrInvalid, shamir.NotApplied)
	}
}

// A pin beside a store is that of the first login, which the store keeps when it was proven.
func TestAPinForAStore(t *testing.T) {
	server := peer.NewServer(t)
	server.Handle = newDatabase().Handle
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	addr, password := l.Endpoint.String(), shamir.Password(peer.Account, peer.Password)
	name := l.Endpoint.Authority()
	store := &memory{pins: map[string]shamir.Pin{}}
	known := shamir.WithPins(store)
	pin := shamir.Pin(server.Pin())
	wrong := pin
	wrong[0]++

	_, err := shamir.Open(patient(t), addr, password, known, shamir.WithPin(wrong))
	wantError(t, "a wrong pin for an empty store", err, shamir.ErrPinMismatch, shamir.NotApplied)
	if len(store.pins) != 0 {
		t.Errorf("a pin that nobody has proven is kept: %v", store.pins)
	}
	opens(t, "the right pin", addr, password, known, shamir.WithPin(pin))
	if store.pins[name] != pin {
		t.Errorf("the store has %v", store.pins)
	}
	opens(t, "the store alone", addr, password, known)
	opens(t, "the same pin beside the store", addr+"&pin="+pin.String(), password, known)

	before := len(server.Events())
	_, err = shamir.Open(patient(t), addr, password, known, shamir.WithPin(wrong))
	if failure := wantError(t, "another pin than the stored one", err, shamir.ErrPinMismatch, shamir.NotApplied); !strings.Contains(failure.Message, pin.String()) {
		t.Errorf("the error does not name the stored pin: %q", failure.Message)
	}
	if store.pins[name] != pin || len(server.Events()) != before {
		t.Errorf("the store has %v, and the server saw %q", store.pins, server.Events())
	}

	// The server has changed its key before the first login of this store.
	server.Rotate(t)
	clear(store.pins)
	opens(t, "a change of the key that is followed", addr, password, known, shamir.WithPin(pin), shamir.TrustRotation())
	if store.pins[name] != shamir.Pin(server.Pin()) {
		t.Errorf("the store has %v", store.pins)
	}
}

// Without roots the certificate is not looked at, because the login proves the pin.
func TestCertificateOfTheServer(t *testing.T) {
	server := peer.NewServer(t)
	server.Handle = newDatabase().Handle
	l := peer.Listen(t, peer.Kinds["tls"])
	server.Serve(t, l)
	addr, key := l.Endpoint.String(), shamir.Key(peer.Account, peer.KeyID, server.Signer())
	pin := shamir.WithPin(shamir.Pin(server.Pin()))
	opens(t, "no roots", addr, key, pin)
	opens(t, "the authority of the server", addr, key, pin, shamir.WithRoots(peer.Roots(t)))
	opens(t, "another name of the server", addr, key, pin, shamir.WithRoots(peer.Roots(t)), shamir.WithServerName("localhost"))
	_, err := shamir.Open(patient(t), addr, key, pin, shamir.WithRoots(x509.NewCertPool()))
	wantError(t, "another authority", err, shamir.ErrCertificate, shamir.NotApplied)
	_, err = shamir.Open(patient(t), addr, key, pin, shamir.WithRoots(peer.Roots(t)), shamir.WithServerName("db.example"))
	wantError(t, "the name of another server", err, shamir.ErrCertificate, shamir.NotApplied)
}

// With TLS the client knows that nobody has judged the password.
func TestACutBehindThePassword(t *testing.T) {
	server := peer.NewServer(t)
	server.Handle = newDatabase().Handle
	l := peer.Listen(t, peer.Kinds["tls"])
	server.Serve(t, l)
	server.Drop(1)
	started := time.Now()
	_, err := shamir.Open(patient(t), l.Endpoint.String(), shamir.Password(peer.Account, peer.Password), shamir.WithPin(shamir.Pin(server.Pin())))
	failure := wantError(t, "a cut behind the password", err, shamir.ErrConnection, shamir.NotApplied)
	if failure.Retryable || !failure.NotBefore.After(started.Add(time.Minute)) {
		t.Errorf("the error is %+v", failure)
	}
}

// A password that was refused is not sent again, because the server counts.
func TestAPasswordThatFails(t *testing.T) {
	d := newDatabase("name")
	server, addr := serve(t, d)
	pin := shamir.WithPin(shamir.Pin(server.Pin()))
	// The server refuses a password by closing the connection, and without TLS a cut is the
	// same.
	server.Drop(1)
	_, err := shamir.Open(patient(t), addr, shamir.Password(peer.Account, peer.Password), pin)
	if failure := wantError(t, "a cut without TLS", err, shamir.ErrLoginRefused, shamir.NotApplied); failure.Retryable || !failure.NotBefore.IsZero() {
		t.Errorf("the error is %+v", failure)
	}

	client, err := shamir.Open(patient(t), addr, shamir.Password(peer.Account, peer.Password), pin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })
	if err := client.SetCredentials(shamir.Password("", "another password")); err != nil {
		t.Fatal(err)
	}
	wantError(t, "credentials of another account", client.SetCredentials(shamir.Password("bob", "x")), shamir.ErrInvalid, shamir.NotApplied)
	wantError(t, "no credentials", client.SetCredentials(shamir.Credentials{}), shamir.ErrInvalid, shamir.NotApplied)
	if err := client.Ping(patient(t)); err != nil {
		t.Errorf("the session at work: %v", err)
	}
	d.swap(func(a *asked) error { return errors.Join(a.Refuse(a.id, "session_expired"), errCut) })
	_, err = client.Execute(patient(t), "app", inBatch["write"])
	wantError(t, "a request in a session that is over", err, shamir.ErrSessionExpired, shamir.NotApplied)
	server.ForgetSession()
	for range 2 {
		failure := wantError(t, "the next login", client.Ping(patient(t)), shamir.ErrLoginRefused, shamir.NotApplied)
		if failure.Retryable || !failure.NotBefore.IsZero() {
			t.Errorf("the error is %+v", failure)
		}
	}
	refused := 0
	for _, event := range server.Events() {
		if event == "password refused" {
			refused++
		}
	}
	if refused != 1 {
		t.Errorf("the password was sent %d times", refused)
	}
	if err := client.SetCredentials(shamir.Password(peer.Account, peer.Password)); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(patient(t)); err != nil {
		t.Errorf("with the right password: %v", err)
	}
}
