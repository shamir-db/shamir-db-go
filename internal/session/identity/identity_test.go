package identity

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"math/big"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

func key(seed byte) (ed25519.PrivateKey, [32]byte) {
	raw := make([]byte, 32)
	raw[0] = seed
	private := ed25519.NewKeyFromSeed(raw)
	return private, [32]byte(private[32:])
}

func TestBindings(t *testing.T) {
	raw := make([]byte, exporterBytes)
	raw[5] = 1
	bound, zeros := crypto.NewSecret(raw), crypto.NewSecret(make([]byte, exporterBytes))
	plain, err := PlainTCP(netip.MustParseAddr("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	tcp := Binding{Listener: "tcp", Transport: TCP, Mode: TLSExporter, Exporter: bound}
	socket := Binding{Listener: "ws", Transport: WebSocket, Mode: TLSExporter, Exporter: bound}
	quic := Binding{Listener: "quic", Transport: QUIC, Mode: TLSExporter, Exporter: bound}
	for _, b := range []Binding{plain, tcp, socket, quic, LocalSocket()} {
		if b.Check() != nil || !b.Equal(b) {
			t.Errorf("%+v is refused", b)
		}
	}
	if plain.Listener != "tcp" || LocalSocket().Listener != "unix" {
		t.Error("the names of the listeners changed")
	}
	if tcp.Equal(plain) || tcp.Equal(socket) || tcp.Equal(quic) || socket.Equal(quic) {
		t.Error("different channels are equal")
	}
	for _, bad := range []Binding{
		{},
		{Transport: TCP, Mode: TLSExporter, Exporter: bound},
		{Listener: "tcp", Transport: TCP, Mode: TLSExporter},
		{Listener: "tcp", Transport: TCP, Mode: TLSExporter, Exporter: crypto.NewSecret(raw[:31])},
		{Listener: "tcp", Transport: TCP, Mode: TLSExporter, Exporter: zeros},
		{Listener: "tcp", Transport: TCP, Mode: NoTLS, Exporter: bound},
		{Listener: "tcp", Transport: TCP, Mode: 2, Exporter: bound},
		{Listener: "ws", Transport: WebSocket, Mode: NoTLS, Exporter: zeros},
		{Listener: "unix", Transport: Local, Mode: TLSExporter, Exporter: bound},
		{Listener: "quic", Transport: QUIC, Mode: NoTLS, Exporter: zeros},
		{Listener: "quic", Transport: QUIC, Mode: TLSExporter, Exporter: zeros},
		{Listener: "x", Transport: 5, Mode: TLSExporter, Exporter: bound},
	} {
		if err := bad.Check(); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestPlainTCPIsForLoopback(t *testing.T) {
	for _, text := range []string{"127.0.0.1", "127.9.9.9", "::1", "::ffff:127.0.0.1"} {
		if _, err := PlainTCP(netip.MustParseAddr(text)); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
	addresses := []netip.Addr{{}}
	for _, text := range []string{"10.0.0.1", "0.0.0.0", "::", "::ffff:10.0.0.1", "fe80::1", "128.0.0.1"} {
		addresses = append(addresses, netip.MustParseAddr(text))
	}
	for _, address := range addresses {
		if _, err := PlainTCP(address); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// tlsPair connects a client to a server through memory. wire is the server's
// end under its TLS.
func tlsPair(t *testing.T, version uint16) (client *tls.Conn, watch *EndWatch, server *tls.Conn, wire net.Conn) {
	t.Helper()
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, signer.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	near, wire := net.Pipe()
	watch = Watch(near)
	// The server is known by its pin, not by its certificate.
	client = tls.Client(watch, &tls.Config{InsecureSkipVerify: true, MaxVersion: version})
	server = tls.Server(wire, &tls.Config{
		Certificates:           []tls.Certificate{{Certificate: [][]byte{certificate}, PrivateKey: signer}},
		SessionTicketsDisabled: true,
	})
	t.Cleanup(func() {
		_ = near.Close()
		_ = wire.Close()
	})
	done := make(chan error, 1)
	go func() { done <- server.Handshake() }()
	if err := client.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return client, watch, server, wire
}

func TestTLSBinding(t *testing.T) {
	client, _, server, _ := tlsPair(t, tls.VersionTLS13)
	state := server.ConnectionState()
	// What the server takes: its label with an empty context.
	exporter, err := state.ExportKeyingMaterial("EXPORTER-ShamirDB-AUTH-v1", []byte{}, 32)
	if err != nil {
		t.Fatal(err)
	}
	tcp, err := TLS(client.ConnectionState())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Binding{Listener: "tcp", Transport: TCP, Mode: TLSExporter, Exporter: crypto.NewSecret(exporter)}); !tcp.Equal(want) {
		t.Error("the client and the server have different bindings")
	}
	socket, err := WebSocketTLS(client.ConnectionState())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Binding{Listener: "ws", Transport: WebSocket, Mode: TLSExporter, Exporter: crypto.NewSecret(exporter)}); !socket.Equal(want) {
		t.Error("the WebSocket binding differs")
	}
	quic, err := QUICTLS(client.ConnectionState())
	if err != nil {
		t.Fatal(err)
	}
	// The number and the name are those of TRANSPORT_QUIC.md, 1.
	if want := (Binding{Listener: "quic", Transport: 4, Mode: 1, Exporter: crypto.NewSecret(exporter)}); !quic.Equal(want) {
		t.Error("the QUIC binding differs")
	}
	other, _, _, _ := tlsPair(t, tls.VersionTLS13)
	if b, err := TLS(other.ConnectionState()); err != nil || b.Equal(tcp) {
		t.Errorf("two connections have one binding: %v", err)
	}

	old, _, _, _ := tlsPair(t, tls.VersionTLS12)
	for name, state := range map[string]tls.ConnectionState{
		"TLS 1.2": old.ConnectionState(), "no handshake": {}, "no exporter": {Version: tls.VersionTLS13, HandshakeComplete: true},
	} {
		if _, err := TLS(state); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := QUICTLS(state); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s for QUIC: %v", name, err)
		}
	}
}

func TestEndWatchTellsACloseFromACut(t *testing.T) {
	cases := map[string]struct {
		end func(server *tls.Conn, wire net.Conn) error
		cut bool
	}{
		"close_notify": {func(server *tls.Conn, _ net.Conn) error { return server.Close() }, false},
		"cut":          {func(_ *tls.Conn, wire net.Conn) error { return wire.Close() }, true},
	}
	for name, c := range cases {
		client, watch, server, wire := tlsPair(t, tls.VersionTLS13)
		done := make(chan error, 1)
		go func() { done <- c.end(server, wire) }()
		// crypto/tls says the same in both cases.
		if n, err := client.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
			t.Errorf("%s: %d bytes, %v", name, n, err)
		}
		if watch.Cut() != c.cut {
			t.Errorf("%s: cut is %v", name, watch.Cut())
		}
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestRotationTranscriptBytes has the bytes written out: the tag, SHA-256 of
// the previous key, the current key, the end.
func TestRotationTranscriptBytes(t *testing.T) {
	previous, current := [32]byte(bytes.Repeat([]byte{0x11}, 32)), [32]byte(bytes.Repeat([]byte{0x22}, 32))
	want := "5348414d49522d524f544154452d50524f4f462d7631" +
		"02d449a31fbb267c8f352e9968a79e3e5fc95c1bbeaa502fd6454ebde5a4bedc" +
		"2222222222222222222222222222222222222222222222222222222222222222" +
		"17979cff0cbda400"
	if got := hex.EncodeToString(RotationTranscript(previous, current, 1_700_000_003_600_000_000)); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestMemoryStore(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	first, second, third := Pin{1}, Pin{2}, Pin{3}

	if pin, err := store.Pin(ctx, "db:1"); pin != nil || err != nil {
		t.Fatalf("an unknown server: %v, %v", pin, err)
	}
	steps := []struct {
		name     string
		previous *Pin
		pin      Pin
		want     error
		stored   Pin
	}{
		{"rotation of an unknown server", &first, second, ErrStoreChanged, Pin{}},
		{"first use", nil, first, nil, first},
		{"first use again", nil, first, nil, first},
		{"first use of another server", nil, second, ErrStoreChanged, first},
		{"rotation from another pin", &third, second, ErrStoreChanged, first},
		{"rotation", &first, second, nil, second},
		{"the same rotation", &first, second, nil, second},
	}
	for _, step := range steps {
		err := store.Save(ctx, "db:1", step.previous, step.pin)
		if !errors.Is(err, step.want) || (step.want == nil) != (err == nil) {
			t.Errorf("%s: %v", step.name, err)
		}
		pin, err := store.Pin(ctx, "db:1")
		if err != nil || pin == nil != (step.stored == Pin{}) || pin != nil && *pin != step.stored {
			t.Errorf("%s: %v is stored, %v", step.name, pin, err)
		}
	}
	if !errors.Is(ErrStoreChanged, fault.ErrIdentity) {
		t.Error("a changed store is not an identity error")
	}

	// What the store returns is a copy.
	pin, _ := store.Pin(ctx, "db:1")
	*pin = third
	if again, _ := store.Pin(ctx, "db:1"); *again != second {
		t.Error("a caller changed the store")
	}

	// Of two first uses at the same time one wins.
	var wait sync.WaitGroup
	results := make([]error, 2)
	for i, pin := range []Pin{first, second} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results[i] = store.Save(ctx, "db:2", nil, pin)
		}()
	}
	wait.Wait()
	if (results[0] == nil) == (results[1] == nil) {
		t.Errorf("two first uses: %v", results)
	}
}

func TestCheckPin(t *testing.T) {
	const now = uint64(1_000) * second
	oldPrivate, old := key(1)
	_, current := key(2)
	strangerPrivate, stranger := key(3)
	pin, other := PinOf(old), PinOf(stranger)
	currentPin := PinOf(current)

	chain := func(signer ed25519.PrivateKey, previous [32]byte, until uint64) *frame.Rotation {
		r := &frame.Rotation{PreviousKey: previous, UntilNS: until}
		copy(r.Proof[:], ed25519.Sign(signer, RotationTranscript(previous, current, until)))
		return r
	}
	good := chain(oldPrivate, old, now+second)
	cases := []struct {
		name  string
		trust Trust
		chain *frame.Rotation
		want  error
		moved bool
	}{
		{"the pinned key", Trust{Pin: &currentPin}, nil, nil, false},
		{"the pinned key with a chain", Trust{Pin: &currentPin}, good, nil, false},
		{"no pin", Trust{}, nil, fault.ErrUnknownServer, false},
		{"no pin with a chain", Trust{}, good, fault.ErrUnknownServer, false},
		{"first use", Trust{AcceptNew: true}, nil, nil, false},
		{"another key", Trust{Pin: &pin, AcceptNew: true, AcceptRotation: true}, nil, fault.ErrPinMismatch, false},
		{"a rotation", Trust{Pin: &pin}, good, nil, true},
		{"a rotation from another key", Trust{Pin: &other}, good, fault.ErrPinMismatch, false},
		{"a rotation another key signed", Trust{Pin: &pin}, chain(strangerPrivate, old, now+second), fault.ErrPinMismatch, false},
		{"a rotation that ended now", Trust{Pin: &pin}, chain(oldPrivate, old, now), fault.ErrPinMismatch, false},
		{"the longest rotation", Trust{Pin: &pin}, chain(oldPrivate, old, now+maxOverlapNS), nil, true},
		{"a longer rotation", Trust{Pin: &pin}, chain(oldPrivate, old, now+maxOverlapNS+1), fault.ErrPinMismatch, false},
		{"a rotation without end", Trust{Pin: &pin}, chain(oldPrivate, old, math.MaxUint64), fault.ErrPinMismatch, false},
	}
	for _, c := range cases {
		rotation, err := CheckPin("test", current, c.chain, c.trust, now)
		if !errors.Is(err, c.want) || (c.want == nil) != (err == nil) || (rotation != nil) != c.moved {
			t.Errorf("%s: %+v, %v", c.name, rotation, err)
		}
		if rotation != nil && (rotation.PreviousPin != pin || rotation.NewPin != currentPin || rotation.UntilNS != c.chain.UntilNS) {
			t.Errorf("%s: %+v", c.name, rotation)
		}
	}
	for _, test := range []struct {
		name string
		make func() *fault.Error
		pin  bool
	}{
		{"signature is not proof", func() *fault.Error { return Refuse(fault.CodeSignature, "test", "bad signature", current) }, false},
		{"proved mismatch", func() *fault.Error { return Proved(fault.CodePinMismatch, "test", "wrong pin", current) }, true},
		{"accepted rotation pending", func() *fault.Error { return Pending("test", current, &fault.Rotation{NewPin: currentPin}) }, true},
	} {
		err := test.make()
		if (err.Server != nil) != test.pin || (err.Server != nil && err.Server.PresentedPin != [32]byte(currentPin)) {
			t.Errorf("%s: server pin is %+v", test.name, err.Server)
		}
	}
	changed := *good
	changed.UntilNS++
	if _, err := CheckPin("test", current, &changed, Trust{Pin: &pin}, now); !errors.Is(err, fault.ErrPinMismatch) {
		t.Errorf("a chain with another end: %v", err)
	}
}

func TestSaturate(t *testing.T) {
	if saturate(math.MaxUint64-1, 5) != math.MaxUint64 || saturate(1, 2) != 3 {
		t.Error("the addition wraps")
	}
}
