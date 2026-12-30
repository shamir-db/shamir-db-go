package pinfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	// The umask of some systems lets the group write there.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := New(filepath.Join(dir, "pins.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustSave(t *testing.T, s *Store, server string, previous *identity.Pin, pin identity.Pin) {
	t.Helper()
	if err := s.Save(context.Background(), server, previous, pin); err != nil {
		t.Fatalf("save %s: %v", server, err)
	}
}

func wantPin(t *testing.T, s *Store, server string, want *identity.Pin) {
	t.Helper()
	got, err := s.Pin(context.Background(), server)
	if err != nil || (got == nil) != (want == nil) || got != nil && *got != *want {
		t.Errorf("the pin of %s: %v, %v, want %v", server, got, err, want)
	}
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	one, two := identity.Pin{1}, identity.Pin{2}
	const server, pipe = "db.example:7331", `\\.\pipe\"shamir"`
	wantPin(t, s, server, nil)
	mustSave(t, s, server, nil, one)
	mustSave(t, s, pipe, nil, two)
	// Another program sees the same.
	other, err := New(s.path)
	if err != nil {
		t.Fatal(err)
	}
	wantPin(t, other, server, &one)
	wantPin(t, other, pipe, &two)

	// A change names what it replaces.
	for name, previous := range map[string]*identity.Pin{"no pin": nil, "another pin": &two} {
		if err := s.Save(ctx, server, previous, identity.Pin{3}); !errors.Is(err, identity.ErrStoreChanged) {
			t.Errorf("a change that starts from %s: %v", name, err)
		}
	}
	if err := s.Save(ctx, "unknown", &one, two); !errors.Is(err, identity.ErrStoreChanged) {
		t.Errorf("a change of a server that is not there: %v", err)
	}
	wantPin(t, s, server, &one)
	mustSave(t, s, server, nil, one)
	mustSave(t, s, server, &one, two)
	wantPin(t, other, server, &two)

	// Only the file and its lock are left.
	entries, err := os.ReadDir(filepath.Dir(s.path))
	if err != nil || len(entries) != 2 {
		t.Errorf("the directory has %v, %v", entries, err)
	}
	if runtime.GOOS != "windows" {
		for _, entry := range entries {
			if info, err := entry.Info(); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("the rights of %s: %v, %v", entry.Name(), info.Mode(), err)
			}
		}
	}
}

// TestStoreTogether has many writers, each with a store of its own.
func TestStoreTogether(t *testing.T) {
	s := newStore(t)
	const writers = 24
	var all sync.WaitGroup
	for i := range writers {
		all.Go(func() {
			name, pin := fmt.Sprintf("server %d", i), identity.Pin{byte(i + 1)}
			own, err := New(s.path)
			if err == nil {
				err = own.Save(context.Background(), name, nil, pin)
			}
			if err != nil {
				t.Errorf("writer %d: %v", i, err)
				return
			}
			// Others replace the file meanwhile: a pin that is there never seems to be
			// missing.
			for range 5 {
				wantPin(t, own, name, &pin)
			}
		})
	}
	all.Wait()
	for i := range writers {
		wantPin(t, s, fmt.Sprintf("server %d", i), &identity.Pin{byte(i + 1)})
	}
}

func TestStoreRefuses(t *testing.T) {
	pin := strings.Repeat("0", 64)
	for name, text := range map[string]string{
		"an empty file":     "",
		"another file":      "db.example:7331 " + pin,
		"another format":    `{"version": 2, "pins": {}}`,
		"no format":         `{"pins": {}}`,
		"an unknown member": `{"version": 1, "pins": {}, "more": 1}`,
		"half a pin":        `{"version": 1, "pins": {"a": "00"}}`,
		"two documents":     `{"version": 1, "pins": {}} {"version": 1, "pins": {}}`,
		"a large file":      `{"version": 1, "pins": {}}` + strings.Repeat(" ", maxFileBytes),
	} {
		s := newStore(t)
		if err := os.WriteFile(s.path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		// Never an unknown server: that one could be trusted.
		if got, err := s.Pin(context.Background(), "a"); got != nil || !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
		if err := s.Save(context.Background(), "a", nil, identity.Pin{1}); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s was replaced: %v", name, err)
		}
	}

	s := newStore(t)
	if err := os.Mkdir(s.path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pin(context.Background(), "a"); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a directory: %v", err)
	}
	if _, err := New(""); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("no path: %v", err)
	}
	for _, name := range []string{"a\xff", "a\xfe"} {
		s := newStore(t)
		if err := s.Save(context.Background(), name, nil, identity.Pin{1}); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("a name that is not UTF-8: %v", err)
		}
		if _, err := s.Pin(context.Background(), name); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("a name that is not UTF-8: %v", err)
		}
	}
	missing, err := New(filepath.Join(t.TempDir(), "missing", "pins.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := missing.Save(context.Background(), "a", nil, identity.Pin{1}); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a missing directory: %v", err)
	}

	if runtime.GOOS != "windows" {
		s := newStore(t)
		mustSave(t, s, "a", nil, identity.Pin{1})
		// Chmod, because the umask takes bits away from WriteFile.
		if err := os.Chmod(s.path, 0o620); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pin(context.Background(), "a"); !errors.Is(err, fault.ErrLocal) {
			t.Errorf("a file the group may write: %v", err)
		}
	}
}

func TestStoreIsLocked(t *testing.T) {
	s := newStore(t)
	mustSave(t, s, "known", nil, identity.Pin{2})
	unlock, err := tryLock(s.lockPath())
	if err != nil || unlock == nil {
		t.Fatalf("the lock: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = s.Save(ctx, "a", nil, identity.Pin{1})
	if !errors.Is(err, fault.ErrLocal) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a save while another program works: %v", err)
	}
	// Reading needs no lock, and the store has a patience of its own.
	wantPin(t, s, "a", nil)
	wantPin(t, s, "known", &identity.Pin{2})
	s.patience = 20 * time.Millisecond
	err = s.Save(context.Background(), "a", nil, identity.Pin{1})
	var f *fault.Error
	if !errors.As(err, &f) || f.Code != fault.CodeEnvironment || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a save while the lock file stays open: %v", err)
	}
	unlock()
	s.patience = lockPatience
	mustSave(t, s, "a", nil, identity.Pin{1})
}

// TestStoreWithoutItsFile: a store that was used and has no file may be one whose
// file is being replaced. Only the lock tells.
func TestStoreWithoutItsFile(t *testing.T) {
	s := newStore(t)
	unlock, err := tryLock(s.lockPath())
	if err != nil || unlock == nil {
		t.Fatalf("the lock: %v", err)
	}
	s.patience = 20 * time.Millisecond
	if pin, err := s.Pin(context.Background(), "a"); pin != nil || !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a missing file while another program works: %v, %v", pin, err)
	}
	unlock()
	s.patience = lockPatience
	wantPin(t, s, "a", nil)

	missing, err := New(filepath.Join(filepath.Dir(s.path), "missing", "pins.json"))
	if err != nil {
		t.Fatal(err)
	}
	if pin, err := missing.Pin(context.Background(), "a"); pin != nil || !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a directory that is away: %v, %v", pin, err)
	}
}

// TestStoreAfterACrash has what a program leaves that ended between the new file
// and its rename.
func TestStoreAfterACrash(t *testing.T) {
	s := newStore(t)
	one, two := identity.Pin{1}, identity.Pin{2}
	mustSave(t, s, "a", nil, one)
	if err := os.WriteFile(s.path+".123.new", []byte(`{"version": 1, "pi`), 0o600); err != nil {
		t.Fatal(err)
	}
	wantPin(t, s, "a", &one)
	mustSave(t, s, "a", &one, two)
	wantPin(t, s, "a", &two)
}

// TestStoreDirectory: whoever may write there can take the file away, and an
// unknown server may be trusted.
func TestStoreDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Not checked there; the documentation of Store says so.
		return
	}
	s := newStore(t)
	mustSave(t, s, "a", nil, identity.Pin{1})
	directory := filepath.Dir(s.path)
	for mode, good := range map[os.FileMode]bool{
		0o700: true, 0o755: true, 0o777 | os.ModeSticky: true, 0o777: false, 0o770: false,
	} {
		if err := os.Chmod(directory, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pin(context.Background(), "a"); (err == nil) != good || err != nil && !errors.Is(err, fault.ErrLocal) {
			t.Errorf("a directory with the rights %v: %v", mode, err)
		}
		if err := s.Save(context.Background(), "a", nil, identity.Pin{1}); (err == nil) != good {
			t.Errorf("a save in a directory with the rights %v: %v", mode, err)
		}
	}
}
