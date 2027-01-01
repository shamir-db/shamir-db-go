package live_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of replies in wire-dictionary.json.
const (
	replyPong          = 0
	replyKeyChallenge  = 29
	replyKeyAdded      = 30
	replySessionsEnded = 32
)

// overEveryTransport runs test for each listener of the server.
func overEveryTransport(t *testing.T, test func(t *testing.T, c link.Config)) {
	s := theServer(t)
	for name, endpoint := range s.Endpoints() {
		t.Run(name, func(t *testing.T) { test(t, trusting(endpoint)) })
	}
}

// trusting accepts the server the first time and keeps its pin afterwards.
func trusting(e address.Endpoint) link.Config {
	return link.Config{Endpoint: e, Trust: link.Trust{Pins: identity.NewMemoryStore(), AcceptNew: true}}
}

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	return ctx
}

func withPassword(password string) link.Password {
	return link.Password{Account: superuser, Secret: crypto.NewSecret([]byte(password))}
}

func mustOpen(t testing.TB, c link.Config, with link.Credentials) *link.Link {
	t.Helper()
	l, err := link.Open(patient(t), c, with)
	if err != nil {
		t.Fatalf("login over %v: %v", c.Endpoint, err)
	}
	t.Cleanup(l.Close)
	return l
}

// ask sends a body and returns the number of the reply and its members.
func ask(t testing.TB, l *link.Link, body []byte) (number uint64, members msgpack.Map) {
	t.Helper()
	answer, err := l.Do(patient(t), body)
	if err != nil {
		t.Fatalf("a request: %v", err)
	}
	reply, err := wire.DecodeResponse(answer)
	if err != nil {
		t.Fatalf("a reply: %v", err)
	}
	switch reply := reply.(type) {
	case uint64:
		return reply, nil
	case msgpack.Map:
		if len(reply) == 1 {
			number, _ = reply[0].Key.(uint64)
			members, _ = reply[0].Value.(msgpack.Map)
			return number, members
		}
	}
	t.Fatalf("a reply of another shape: %v", reply)
	return 0, nil
}

// member returns a member of a reply by its number.
func member[T any](t testing.TB, members msgpack.Map, number uint64) T {
	t.Helper()
	for _, entry := range members {
		if entry.Key == number {
			if value, ok := entry.Value.(T); ok {
				return value
			}
		}
	}
	var none T
	t.Fatalf("the reply has no member %d of the type %T: %v", number, none, members)
	return none
}

func mustAsk(t testing.TB, l *link.Link, body []byte, err error, want uint64) msgpack.Map {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	number, members := ask(t, l, body)
	if number != want {
		t.Fatalf("the reply has the number %d, want %d: %v", number, want, members)
	}
	return members
}

func mustRequest(t testing.TB, l *link.Link, text string, want uint64) msgpack.Map {
	t.Helper()
	request, err := named.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := request.Encode(nil)
	return mustAsk(t, l, encoded.Body, err, want)
}

// endAll ends every session of the account and returns how many there were beside
// the one it makes for that.
func endAll(t testing.TB, c link.Config) uint64 {
	t.Helper()
	l := mustOpen(t, c, withPassword(adminPassword))
	ended := member[uint64](t, mustRequest(t, l, `{"op": "logout", "other_sessions": true}`, replySessionsEnded), 0)
	l.EndSession()
	return ended - 1
}

func mustPing(t testing.TB, l *link.Link) {
	t.Helper()
	mustRequest(t, l, `{"op": "ping"}`, replyPong)
}

// logOut ends the session on the server: an account has room for 16.
func logOut(t testing.TB, l *link.Link) {
	t.Helper()
	mustRequest(t, l, `{"op": "logout", "other_sessions": false}`, replySessionsEnded)
	l.EndSession()
}

func wantFault(t testing.TB, what string, err, target error) *fault.Error {
	t.Helper()
	var f *fault.Error
	if !errors.As(err, &f) || !errors.Is(err, target) {
		t.Fatalf("%s: got %v, want %v", what, err, target)
	}
	return f
}

func mustState(t testing.TB, l *link.Link) *login.ResumeState {
	t.Helper()
	state, err := l.Session().ResumeState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestPasswordLogin(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		l := mustOpen(t, c, withPassword(adminPassword))
		if s := l.Session(); s.Account() != superuser || s.QueryVersion() != login.QueryVersion {
			t.Errorf("the session is %v, version %d", s, s.QueryVersion())
		}
		mustPing(t, l)
		mustPing(t, l)
		logOut(t, l)

		// The pin of the first login is enough for the second.
		c.Trust.AcceptNew = false
		l = mustOpen(t, c, withPassword(adminPassword))
		mustPing(t, l)
		logOut(t, l)
	})
}

func TestWrongPassword(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		_, err := link.Open(patient(t), c, withPassword("another password"))
		wantFault(t, "a wrong password", err, fault.ErrLoginRefused)
		// The right one goes through, and ends the count of the failures.
		logOut(t, mustOpen(t, c, withPassword(adminPassword)))
	})
}

func TestWrongPin(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		l := mustOpen(t, c, withPassword(adminPassword))
		pin := l.Session().Pin()
		logOut(t, l)

		wrong := c
		wrong.Trust.Pins = identity.NewMemoryStore()
		if err := wrong.Trust.Pins.Save(patient(t), c.Endpoint.Authority(), nil, identity.Pin{1}); err != nil {
			t.Fatal(err)
		}
		_, err := link.Open(patient(t), wrong, withPassword(adminPassword))
		if f := wantFault(t, "a wrong pin", err, fault.ErrPinMismatch); f.Server == nil || f.Server.PresentedPin != [32]byte(pin) {
			t.Errorf("the pin of the server is %v, the error says %+v", pin, f.Server)
		}
	})
}

func TestKeyLogin(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		key, err := credential.GenerateEd25519(nil)
		if err != nil {
			t.Fatal(err)
		}
		l := mustOpen(t, c, withPassword(adminPassword))
		enrollment, err := l.Session().EnrollOwnKey()
		if err != nil {
			t.Fatal(err)
		}
		body, err := enrollment.Begin(key.PublicKey(), "go live test")
		members := mustAsk(t, l, body, err, replyKeyChallenge)
		body, err = enrollment.Add(patient(t), key, credential.EnrollmentChallenge{
			ID: member[string](t, members, 0), Nonce: member[[]byte](t, members, 1), ExpiresAtNS: member[uint64](t, members, 2),
		})
		added := member[msgpack.Map](t, mustAsk(t, l, body, err, replyKeyAdded), 0)
		id := member[string](t, added, 0)
		logOut(t, l)

		l = mustOpen(t, c, link.Key{Account: superuser, ID: id, Signer: key})
		mustPing(t, l)
		// The session of a key is continued like any other.
		state := mustState(t, l)
		l.Close()
		if l, err = link.Resume(patient(t), c, state); err != nil {
			t.Fatal(err)
		}
		mustPing(t, l)
		logOut(t, l)

		other, err := credential.GenerateEd25519(nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = link.Open(patient(t), c, link.Key{Account: superuser, ID: id, Signer: other})
		wantFault(t, "another key", err, fault.ErrLoginRefused)
	})
}

func TestReconnect(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		l := mustOpen(t, c, withPassword(adminPassword))
		mustPing(t, l)
		state, ends := mustState(t, l), l.Session().ExpiresAtNS()
		l.Close()
		for range 2 {
			next, err := link.Resume(patient(t), c, state)
			if err != nil {
				t.Fatal(err)
			}
			if !next.Resumed() || next.Session().ExpiresAtNS() != ends {
				t.Errorf("the session ends at %d, not at %d", next.Session().ExpiresAtNS(), ends)
			}
			t.Cleanup(next.Close)
			mustPing(t, next)
			// The next round leaves a connection that is still open.
			l = next
		}
		logOut(t, l)
		_, err := link.Resume(patient(t), c, state)
		wantFault(t, "a reconnect after the logout", err, fault.ErrPrimaryLoginRequired)
	})
}

// TestRevokedSession ends a session from another one of the same account.
func TestRevokedSession(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		l := mustOpen(t, c, withPassword(adminPassword))
		mustPing(t, l)
		state := mustState(t, l)
		other := mustOpen(t, c, withPassword(adminPassword))
		mustRequest(t, other, `{"op": "logout", "other_sessions": true}`, replySessionsEnded)
		other.EndSession()

		select {
		case <-l.Over():
		case <-patient(t).Done():
			t.Fatal("the server keeps the connection of a revoked session")
		}
		_, err := l.Do(patient(t), []byte{0})
		var refused *link.RequestError
		if !errors.As(err, &refused) || refused.Outcome != link.NotApplied {
			t.Errorf("a request in a revoked session: %v", err)
		}
		_, err = link.Resume(patient(t), c, state)
		wantFault(t, "a reconnect to a revoked session", err, fault.ErrReconnectRefused)
		state.Forget()
		logOut(t, mustOpen(t, c, withPassword(adminPassword)))
	})
}

// The public session reports the account that logged in.
func TestSessionAccount(t *testing.T) {
	if got := openAdmin(t).Session().Account; got != superuser {
		t.Errorf("session account is %q, want %q", got, superuser)
	}
}

// The public session reports the pin proved by the shared live server.
func TestSessionPin(t *testing.T) {
	server := theServer(t)
	want, err := shamir.ParsePin(server.Pin())
	if err != nil {
		t.Fatal(err)
	}
	if got := openAdmin(t).Session().Pin; got != want {
		t.Errorf("session pin is %v, want %v", got, want)
	}
}

// An unchanged server key has no pending, signed change in the session.
func TestSessionChange(t *testing.T) {
	if change := openAdmin(t).Session().Change; change != nil {
		t.Errorf("session unexpectedly reports a key change: %+v", change)
	}
}

// The session reports the query-language version negotiated with the live server.
func TestSessionQueryVersion(t *testing.T) {
	if got := openAdmin(t).Session().QueryVersion; got != login.QueryVersion {
		t.Errorf("session query version is %d, want %d", got, login.QueryVersion)
	}
}

type callerSigner struct {
	credential.Signer
	signs int
}

func (s *callerSigner) Sign(ctx context.Context, message []byte) ([]byte, error) {
	s.signs++
	return s.Signer.Sign(ctx, message)
}

// Key login calls the Sign method of the signer supplied by the caller.
func TestCallerSignerWrappingKey(t *testing.T) {
	owner := openAdmin(t)
	base, seed, err := shamir.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	clear(seed)
	key, err := owner.EnrollKey(patient(t), base, "caller signer")
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &callerSigner{Signer: base}
	byKey, err := openWith(t, "tls", shamir.Key(superuser, key.ID, wrapped))
	if err != nil {
		t.Fatal(err)
	}
	if wrapped.signs != 1 {
		t.Errorf("the caller's signer was called %d times, want once", wrapped.signs)
	}
	mustPingClient(t, byKey)
}

// WithRoots accepts a leaf signed by a generated test CA on an isolated live server.
func TestWithRootsTestCA(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "go live test CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(leafDER)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	config := livetest.Standard
	var provisionErr error
	config.Text = func(dir, local string) string {
		if err := os.WriteFile(filepath.Join(dir, "cert.pem"), certificatePEM, 0o600); err != nil {
			provisionErr = err
		} else if err := os.WriteFile(filepath.Join(dir, "key.pem"), keyPEM, 0o600); err != nil {
			provisionErr = err
		}
		return livetest.Standard.Text(dir, local)
	}
	server := livetest.Own(t, config)
	if provisionErr != nil {
		t.Fatal(provisionErr)
	}
	endpoint := server.Endpoints()["tls"]
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: endpoint.Host()}); err != nil {
		t.Fatalf("the generated CA does not verify the endpoint certificate: %v", err)
	}

	credentials := shamir.Password(superuser, adminPassword)
	_, err = shamir.Open(patient(t), endpoint.String(), credentials,
		shamir.WithPins(new(pinMemory)), shamir.TrustNewServer(), shamir.WithRoots(x509.NewCertPool()))
	if !errors.Is(err, shamir.ErrCertificate) {
		t.Fatalf("empty roots: got %v, want ErrCertificate", err)
	}

	client, err := shamir.Open(patient(t), endpoint.String(), credentials,
		shamir.WithPins(new(pinMemory)), shamir.TrustNewServer(), shamir.WithRoots(roots))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Errorf("close client: %v", err)
		}
	})
	mustPingClient(t, client)
}

// A caller's empty pin store refuses the shared server until TrustNewServer saves its pin.
func TestUnknownServerTrustNewServer(t *testing.T) {
	server := theServer(t)
	endpoint := server.Endpoints()["tls"]
	store := new(pinMemory)
	credentials := shamir.Password(superuser, adminPassword)
	_, err := shamir.Open(patient(t), endpoint.String(), credentials, shamir.WithPins(store))
	var failure *shamir.Error
	if !errors.As(err, &failure) || !errors.Is(err, shamir.ErrUnknownServer) || failure.Outcome != shamir.NotApplied {
		t.Fatalf("an unknown server: got %v, want ErrUnknownServer and NotApplied", err)
	}
	wantPin, err := shamir.ParsePin(server.Pin())
	if err != nil {
		t.Fatal(err)
	}
	if failure.ServerPin == nil || *failure.ServerPin != wantPin {
		t.Errorf("unknown-server error pin is %v, want %v", failure.ServerPin, wantPin)
	}

	client, err := shamir.Open(patient(t), endpoint.String(), credentials, shamir.WithPins(store), shamir.TrustNewServer())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Errorf("close trusted client: %v", err)
		}
	})
	mustPingClient(t, client)
	if pin, err := store.Pin(context.Background(), endpoint.Authority()); err != nil || pin == nil || *pin != wantPin {
		t.Errorf("stored pin is %v, %v; want %v", pin, err, wantPin)
	}

	again, err := shamir.Open(patient(t), endpoint.String(), credentials, shamir.WithPins(store))
	if err != nil {
		t.Fatalf("open the remembered server: %v", err)
	}
	t.Cleanup(func() {
		if err := again.Close(context.Background()); err != nil {
			t.Errorf("close remembered client: %v", err)
		}
	})
	mustPingClient(t, again)
}

// TestLargeRequest: over WebSocket it is written in fragments. The body is no
// request, and the server says so; before that it has put the whole together and
// checked its proof, or the connection would be over.
func TestLargeRequest(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		l := mustOpen(t, c, withPassword(adminPassword))
		if _, err := l.Do(patient(t), bytes.Repeat([]byte{0xc1}, 1<<20)); err != nil && !errors.Is(err, fault.ErrRefused) {
			t.Fatalf("a large request: %v", err)
		}
		mustPing(t, l)
		logOut(t, l)
	})
}

// TestReconnectAfterACut leaves the reconnect to the keeper. The way to the server
// leads through a relay of the test, which can be cut.
func TestReconnectAfterACut(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, c link.Config) {
		endAll(t, c)
		relay := newRelay(t, c.Endpoint)
		k, err := keeper.New(keeper.Config{Link: trusting(relay.endpoint), Credentials: withPassword(adminPassword)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k.Close)
		l, err := k.Link(patient(t))
		if err != nil {
			t.Fatal(err)
		}
		mustPing(t, l)
		relay.cut()
		peer.Soon(t, "the end of the connection", l.Over())
		next, err := k.Link(patient(t))
		if err != nil {
			t.Fatal(err)
		}
		if next == l || !next.Resumed() {
			t.Errorf("the session is not continued: %v", next.Session())
		}
		mustPing(t, next)
		logOut(t, next)
		// Nobody told the keeper: the session itself says that it is over.
		last, err := k.Link(patient(t))
		if err != nil {
			t.Fatal(err)
		}
		if last.Resumed() {
			t.Error("a session was continued after its logout")
		}
		mustPing(t, last)
		// This one is left to Close, which logs out. Only the server knows it.
		k.Close()
		if left := endAll(t, c); left != 0 {
			t.Errorf("%d sessions outlive the keeper", left)
		}
	})
}
