package identity

import (
	"context"
	"encoding/hex"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// Pin is SHA-256 of the server's raw public key.
type Pin [32]byte

// PinOf returns the pin of a public key.
func PinOf(key [32]byte) Pin { return Pin(crypto.SHA256(key[:])) }

// String is the pin in lower-case hexadecimal.
func (p Pin) String() string { return hex.EncodeToString(p[:]) }

// Equal compares two pins.
func (p Pin) Equal(o Pin) bool { return crypto.Equal(p[:], o[:]) }

// Trust says which server a login accepts.
type Trust struct {
	// Pin is the pin of the expected server, or nil if it was never met.
	Pin *Pin
	// AcceptNew accepts any server while Pin is nil. Save the pin afterwards.
	AcceptNew bool
	// AcceptRotation follows a change of the pinned key that the old key
	// signed. The caller answers for it: whoever stole the old key can sign too.
	AcceptRotation bool
}

// Store keeps the pins of known servers under a name the caller chooses, for
// example host:port. Its methods may be called from several goroutines.
type Store interface {
	// Pin returns the pin of server, or nil for a server never saved.
	Pin(ctx context.Context, server string) (*Pin, error)
	// Save replaces previous by pin. When another pin than previous is stored,
	// it changes nothing and returns ErrStoreChanged; pin itself is fine.
	Save(ctx context.Context, server string, previous *Pin, pin Pin) error
}

// ErrStoreChanged says that the stored pin is not the one the caller started from.
var ErrStoreChanged error = &fault.Error{
	Kind: fault.Identity, Code: fault.CodePinStoreChange, Detail: "another pin was stored meanwhile",
}

// MemoryStore is a Store that forgets everything with the process.
type MemoryStore struct {
	mu   sync.Mutex
	pins map[string]Pin
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore { return &MemoryStore{pins: map[string]Pin{}} }

// Pin implements Store.
func (s *MemoryStore) Pin(_ context.Context, server string) (*Pin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pin, ok := s.pins[server]; ok {
		return &pin, nil
	}
	return nil, nil
}

// Save implements Store.
func (s *MemoryStore) Save(_ context.Context, server string, previous *Pin, pin Pin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, known := s.pins[server]
	switch {
	case known && stored.Equal(pin):
		return nil
	case known != (previous != nil), known && !stored.Equal(*previous):
		return ErrStoreChanged
	}
	s.pins[server] = pin
	return nil
}
