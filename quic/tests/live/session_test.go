package live_test

import (
	"context"
	"crypto/tls"
	"errors"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	namedrequest "github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Numbers of replies in wire-dictionary.json.
const (
	replyPong          = 0
	replyKeyChallenge  = 29
	replyKeyAdded      = 30
	replySessionsEnded = 32
)

// settings accept the server the first time and keep its pin afterwards.
func settings(e address.Endpoint, l native.Limits) link.Config {
	dial := func(ctx context.Context, address string, config *tls.Config) (channel.QUICConn, error) {
		conn, err := l.Dial(ctx, address, config)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
	return link.Config{
		Endpoint: e, Channel: channel.Options{QUIC: dial}, Trust: link.Trust{Pins: identity.NewMemoryStore(), AcceptNew: true},
	}
}

func withPassword() link.Password {
	return link.Password{Account: livetest.Superuser, Secret: crypto.NewSecret([]byte(livetest.Password))}
}

func mustOpen(t *testing.T, c link.Config, with link.Credentials) *link.Link {
	t.Helper()
	l, err := link.Open(patient(t), c, with)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// mustAsk sends a body and gives the members of the reply, whose number has to be want.
func mustAsk(t *testing.T, l *link.Link, body []byte, err error, want uint64) msgpack.Map {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	answer, err := l.Do(patient(t), body)
	if err != nil {
		t.Fatalf("a request: %v", err)
	}
	reply, err := wire.DecodeResponse(answer)
	if err != nil {
		t.Fatalf("a reply: %v", err)
	}
	if reply == any(want) {
		return nil
	}
	if outer, isMap := reply.(msgpack.Map); isMap && len(outer) == 1 && outer[0].Key == any(want) {
		members, _ := outer[0].Value.(msgpack.Map)
		return members
	}
	t.Fatalf("the reply is %v, want the number %d", reply, want)
	return nil
}

func mustRequest(t *testing.T, l *link.Link, text string, want uint64) msgpack.Map {
	t.Helper()
	request, err := namedrequest.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := request.Encode(nil)
	return mustAsk(t, l, encoded.Body, err, want)
}

func mustPing(t *testing.T, l *link.Link) {
	t.Helper()
	mustRequest(t, l, `{"op": "ping"}`, replyPong)
}

// member gives a member of a reply by its number.
func member[T any](t *testing.T, members msgpack.Map, number uint64) T {
	t.Helper()
	for _, entry := range members {
		if value, ok := entry.Value.(T); ok && entry.Key == any(number) {
			return value
		}
	}
	var none T
	t.Fatalf("the reply has no member %d of the type %T: %v", number, none, members)
	return none
}

func logOut(t *testing.T, l *link.Link) {
	t.Helper()
	if err := l.LogOut(patient(t)); err != nil {
		t.Errorf("the logout: %v", err)
	}
}

// TestKeyLogin enrols a key over QUIC, which the server allows over its native profile, and
// logs in with it.
func TestKeyLogin(t *testing.T) {
	c := settings(endpoint(theServer(t)), native.Limits{})
	key, err := credential.GenerateEd25519(nil)
	if err != nil {
		t.Fatal(err)
	}
	l := mustOpen(t, c, withPassword())
	enrollment, err := l.Session().EnrollOwnKey()
	if err != nil {
		t.Fatal(err)
	}
	body, err := enrollment.Begin(key.PublicKey(), "go live test over QUIC")
	members := mustAsk(t, l, body, err, replyKeyChallenge)
	body, err = enrollment.Add(patient(t), key, credential.EnrollmentChallenge{
		ID: member[string](t, members, 0), Nonce: member[[]byte](t, members, 1), ExpiresAtNS: member[uint64](t, members, 2),
	})
	id := member[string](t, member[msgpack.Map](t, mustAsk(t, l, body, err, replyKeyAdded), 0), 0)
	logOut(t, l)

	l = mustOpen(t, c, link.Key{Account: livetest.Superuser, ID: id, Signer: key})
	mustPing(t, l)
	// The session goes on over another connection.
	state, err := l.Session().ResumeState()
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err = link.Open(patient(t), c, link.Key{Account: livetest.Superuser, ID: id, Signer: other}); !errors.Is(err, fault.ErrLoginRefused) {
		t.Errorf("another key: %v", err)
	}
}

// TestReconnectAfterACut silences the way to the server. The client notices it by itself, opens
// another connection and goes on with its session.
func TestReconnectAfterACut(t *testing.T) {
	relay := listen.NewRelay(t, endpoint(theServer(t)))
	soon := native.Limits{Idle: 3 * time.Second, KeepAlive: 500 * time.Millisecond}
	k, err := keeper.New(keeper.Config{Link: settings(relay.Endpoint, soon), Credentials: withPassword()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.Close)
	l, err := k.Link(patient(t))
	if err != nil {
		t.Fatal(err)
	}
	mustPing(t, l)
	relay.Cut()
	peer.Soon(t, "the end of the connection", l.Over())
	next, err := k.Link(patient(t))
	if err != nil {
		t.Fatal(err)
	}
	if next == l || !next.Resumed() {
		t.Errorf("the session is not continued: %v", next.Session())
	}
	mustPing(t, next)
}

// TestRevokedSession ends a session from another one of the same account. The server closes the
// connection behind its last word.
func TestRevokedSession(t *testing.T) {
	c := settings(endpoint(theServer(t)), native.Limits{})
	l, other := mustOpen(t, c, withPassword()), mustOpen(t, c, withPassword())
	mustPing(t, l)
	mustRequest(t, other, `{"op": "logout", "other_sessions": true}`, replySessionsEnded)
	other.EndSession()
	peer.Soon(t, "the end of the connection of a revoked session", l.Over())
	if err := l.Err(); !errors.Is(err, fault.ErrTransport) && !errors.Is(err, fault.ErrRefused) || errors.Is(err, fault.ErrLocal) {
		t.Errorf("the end of the link: %v", err)
	}
	logOut(t, mustOpen(t, c, withPassword()))
}
