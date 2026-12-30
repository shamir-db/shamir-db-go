package identity

import (
	"context"
	"crypto/ed25519"
	"errors"
	"math"
	"sync"
	"testing"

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
	exporter := make([]byte, ExporterBytes)
	exporter[5] = 1
	tcp, err := TLS(exporter)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := WebSocketTLS(exporter)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]Binding{"tcp": tcp, "ws": socket, "unix": LocalSocket()}
	for name, b := range names {
		if b.Listener != name || b.Check() != nil || !b.Equal(b) {
			t.Errorf("%s: %+v", name, b)
		}
	}
	if tcp.Equal(PlainTCP()) || tcp.Equal(socket) {
		t.Error("different channels are equal")
	}
	for _, bad := range [][]byte{nil, exporter[:31], make([]byte, ExporterBytes)} {
		if _, err := TLS(bad); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("an exporter of %d bytes: %v", len(bad), err)
		}
	}
	bound := crypto.NewSecret(exporter)
	for _, bad := range []Binding{
		{},
		{Transport: TCP, Mode: TLSExporter, Exporter: bound},
		{Listener: "tcp", Transport: TCP, Mode: NoTLS, Exporter: bound},
		{Listener: "tcp", Transport: TCP, Mode: 2, Exporter: bound},
		{Listener: "ws", Transport: WebSocket, Mode: NoTLS, Exporter: PlainTCP().Exporter},
		{Listener: "unix", Transport: Local, Mode: TLSExporter, Exporter: bound},
		{Listener: "x", Transport: 4, Mode: TLSExporter, Exporter: bound},
	} {
		if err := bad.Check(); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%+v: %v", bad, err)
		}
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
