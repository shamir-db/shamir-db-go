package client_test

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	mu           sync.Mutex
	pins         map[string]shamir.Pin
	reads        int
	lastPrevious *shamir.Pin
	saves        int
}

func (m *memory) Pin(_ context.Context, server string) (*shamir.Pin, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if pin, known := m.pins[server]; known {
		return &pin, nil
	}
	return nil, nil
}

func (s *memory) Save(_ context.Context, server string, previous *shamir.Pin, pin shamir.Pin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stored, known := s.pins[server]; known != (previous != nil) || known && stored != *previous {
		return shamir.ErrPinChanged
	}
	if previous == nil {
		s.lastPrevious = nil
	} else {
		copy := *previous
		s.lastPrevious = &copy
	}
	s.saves++
	s.pins[server] = pin
	return nil
}

type transientPinError struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (s *transientPinError) Pin(context.Context, string) (*shamir.Pin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls == 1 {
		return nil, s.err
	}
	return nil, nil
}

func (s *transientPinError) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (*transientPinError) Save(context.Context, string, *shamir.Pin, shamir.Pin) error { return nil }

func TestInitialPinStoreError(t *testing.T) {
	server, addr := serve(t, newDatabase())
	store := &transientPinError{err: errors.New("temporary pin store failure")}
	_, err := shamir.Open(patient(t), addr, shamir.Password(peer.Account, peer.Password),
		shamir.WithPins(store), shamir.WithPin(shamir.Pin(server.Pin())))
	failure := wantError(t, "an initial pin-store error", err, shamir.Code("environment"), shamir.NotApplied)
	if !errors.Is(err, store.err) || store.count() != 1 || len(server.Events()) != 0 {
		t.Errorf("the error was retried or the server was contacted: %v, calls %d, events %q", failure, store.count(), server.Events())
	}
}

func TestPinIsBoundAcrossLinks(t *testing.T) {
	d := newDatabase()
	server, addr := serve(t, d)
	store := &memory{pins: map[string]shamir.Pin{}}
	pin := shamir.Pin(server.Pin())
	client, err := shamir.Open(patient(t), addr, shamir.Password(peer.Account, peer.Password),
		shamir.WithPins(store), shamir.WithPin(pin), shamir.TrustRotation())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })

	forceFullLogin := func() error {
		d.swap(func(a *asked) error {
			d.swap(nil)
			server.ForgetSession()
			return errors.Join(a.Refuse(a.id, "session_expired"), errCut)
		})
		_, err := client.Execute(patient(t), "app", inBatch["write"])
		wantError(t, "the peer ends the session", err, shamir.ErrSessionExpired, shamir.NotApplied)
		return client.Ping(patient(t))
	}

	server.Rotate(t)
	if err := forceFullLogin(); err != nil {
		t.Fatalf("following a verified rotation on a full login: %v", err)
	}
	name := ""
	store.mu.Lock()
	for candidate := range store.pins {
		name = candidate
	}
	store.mu.Unlock()
	rotated := shamir.Pin(server.Pin())
	store.mu.Lock()
	stored := store.pins[name]
	store.mu.Unlock()
	if stored != rotated {
		t.Errorf("the pin after the followed rotation is %v", stored)
	}
	if got := server.Events(); len(slices.DeleteFunc(got, func(event string) bool { return event != "password" })) != 2 {
		t.Errorf("the peer did not force a second full login: %q", got)
	}

	store.mu.Lock()
	delete(store.pins, name)
	store.mu.Unlock()
	server.Rotate(t)
	if err := forceFullLogin(); err != nil {
		t.Fatalf("following a verified rotation after store loss with WithPin: %v", err)
	}
	store.mu.Lock()
	stored = store.pins[name]
	if stored != shamir.Pin(server.Pin()) || store.lastPrevious != nil || store.saves != 3 {
		t.Errorf("rotation after store loss has pin %v and previous %v in %d saves, want the new pin and nil previous", stored, store.lastPrevious, store.saves)
	}
	store.mu.Unlock()

	server.ReplaceKey(t)
	store.mu.Lock()
	store.pins[name] = shamir.Pin(server.Pin())
	store.mu.Unlock()
	store.mu.Lock()
	reads := store.reads
	store.mu.Unlock()
	wantError(t, "a foreign store pin after WithPin", forceFullLogin(), shamir.ErrPinMismatch, shamir.NotApplied)
	store.mu.Lock()
	readDelta := store.reads - reads
	store.mu.Unlock()
	if readDelta != 1 {
		t.Errorf("the link-open pin mismatch was retried: store read %d times", readDelta)
	}
	if got := server.Events(); len(slices.DeleteFunc(got, func(event string) bool { return event != "password" })) != 3 {
		t.Errorf("the peer did not force full logins after the followed rotations: %q", got)
	}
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

func TestRememberedPinAfterStoreLossWithoutExplicitPin(t *testing.T) {
	d := newDatabase()
	server, addr := serve(t, d)
	store := &memory{pins: map[string]shamir.Pin{}}
	client, err := shamir.Open(patient(t), addr, shamir.Password(peer.Account, peer.Password),
		shamir.WithPins(store), shamir.TrustNewServer(), shamir.TrustRotation())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(patient(t)) })

	name := ""
	store.mu.Lock()
	for candidate := range store.pins {
		name = candidate
	}
	store.mu.Unlock()
	if name == "" {
		t.Fatal("the first proven pin was not saved")
	}
	forceFullLogin := func() error {
		d.swap(func(a *asked) error {
			d.swap(nil)
			server.ForgetSession()
			return errors.Join(a.Refuse(a.id, "session_expired"), errCut)
		})
		_, err := client.Execute(patient(t), "app", inBatch["write"])
		wantError(t, "the peer ends the session", err, shamir.ErrSessionExpired, shamir.NotApplied)
		return client.Ping(patient(t))
	}

	store.mu.Lock()
	delete(store.pins, name)
	store.mu.Unlock()
	server.Rotate(t)
	if err := forceFullLogin(); err != nil {
		t.Fatalf("following a verified rotation after store loss: %v", err)
	}
	store.mu.Lock()
	stored := store.pins[name]
	store.mu.Unlock()
	if stored != shamir.Pin(server.Pin()) {
		t.Errorf("the rotated pin after store loss is %v", stored)
	}
	store.mu.Lock()
	if store.lastPrevious != nil || store.saves != 2 {
		t.Errorf("rotation after store loss saved previous pin %v in %d saves, want nil in the second save", store.lastPrevious, store.saves)
	}
	store.mu.Unlock()

	store.mu.Lock()
	delete(store.pins, name)
	store.mu.Unlock()
	server.ReplaceKey(t)
	if err := forceFullLogin(); !errors.Is(err, shamir.ErrPinMismatch) {
		t.Errorf("a new key after store loss was accepted without WithPin: %v", err)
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
	store.mu.Lock()
	if store.lastPrevious != nil || store.saves != 2 {
		t.Errorf("explicit-pin rotation after store loss saved previous pin %v in %d saves, want nil in the second save", store.lastPrevious, store.saves)
	}
	store.mu.Unlock()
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

// The store has the pin of the server, the client has proved one: each client of a store goes on
// after what another one, or an administrator, has written there.
func TestPinsOfASharedStore(t *testing.T) {
	d := newDatabase()
	server, addr := serve(t, d)
	password := shamir.Password(peer.Account, peer.Password)
	first := shamir.Pin(server.Pin())
	store := &memory{pins: map[string]shamir.Pin{}}
	open := func(options ...shamir.Option) *shamir.Client {
		t.Helper()
		client, err := shamir.Open(patient(t), addr, password, append(options, shamir.WithPins(store))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close(patient(t)) })
		return client
	}
	again := func(what string, client *shamir.Client) {
		t.Helper()
		d.swap(func(a *asked) error {
			d.swap(nil)
			server.ForgetSession()
			return errors.Join(a.Refuse(a.id, "session_expired"), errCut)
		})
		_, err := client.Execute(patient(t), "app", inBatch["write"])
		wantError(t, "the peer ends the session", err, shamir.ErrSessionExpired, shamir.NotApplied)
		if err := client.Ping(patient(t)); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	stored := func() (name string, pin shamir.Pin) {
		store.mu.Lock()
		defer store.mu.Unlock()
		for name, pin = range store.pins {
		}
		return name, pin
	}
	write := func(name string, pin *shamir.Pin) {
		store.mu.Lock()
		defer store.mu.Unlock()
		if pin == nil {
			delete(store.pins, name)
		} else {
			store.pins[name] = *pin
		}
	}

	follows := open(shamir.TrustNewServer(), shamir.TrustRotation())
	decides := open()
	server.Rotate(t)
	open(shamir.TrustRotation())
	name, rotated := stored()
	if rotated != shamir.Pin(server.Pin()) {
		t.Fatalf("the store has %v", rotated)
	}
	again("a rotation that another client has followed", follows)
	again("the same without TrustRotation", decides)

	// The old pin beside the store that has the new one.
	open(shamir.WithPin(first), shamir.TrustRotation())
	_, err := shamir.Open(patient(t), addr, password, shamir.WithPins(store), shamir.WithPin(first))
	wantError(t, "the old pin without TrustRotation", err, shamir.ErrPinMismatch, shamir.NotApplied)
	// The server shows the pin of the program, and the store has another one.
	foreign := rotated
	foreign[0]++
	write(name, &foreign)
	_, err = shamir.Open(patient(t), addr, password, shamir.WithPins(store), shamir.WithPin(rotated), shamir.TrustRotation())
	wantError(t, "a store pin that the server does not show", err, shamir.ErrPinMismatch, shamir.NotApplied)
	if _, pin := stored(); pin != foreign {
		t.Errorf("the store was changed to %v", pin)
	}

	// The key is replaced, and an administrator puts the file right.
	server.ReplaceKey(t)
	replaced := shamir.Pin(server.Pin())
	write(name, &replaced)
	again("a file that was put right", decides)

	write(name, nil)
	again("an entry that is lost", decides)
	if _, pin := stored(); pin != replaced {
		t.Errorf("the lost entry is not written again: %v", pin)
	}
}
