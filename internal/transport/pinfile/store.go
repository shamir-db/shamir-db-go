// Package pinfile keeps the pins of known servers in a file, for programs that
// have no better place.
package pinfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

// Store is an identity.Store in one JSON file. Every call reads the file, so
// several programs may use it; a lock file beside it, held only while a file is
// replaced (on Windows also while it is read), keeps their changes apart. The
// lock is one of the system and ends with its program, also when that crashes.
//
// A pin is no secret, but whoever can write the file chooses which server is
// trusted. New files have the rights 0600; on Unix a file that somebody else than
// this user and root may write is refused. On Windows the rights are those of the directory: put the file
// where only its user may write.
type Store struct {
	path string
}

var _ identity.Store = (*Store)(nil)

// New returns a store in the file path, whose directory has to exist. The file
// is made by the first Save.
func New(path string) (*Store, error) {
	// A later change of the working directory must not lead to another file.
	absolute, err := filepath.Abs(path)
	if err != nil || path == "" {
		return nil, fault.Wrap(fault.Local, fault.CodeInput, step, "the store of pins needs a path", err)
	}
	return &Store{path: absolute}, nil
}

const (
	step = "pin store"
	// maxFileBytes bounds what is read: about 8,000 servers.
	maxFileBytes = 1 << 20
	version      = 1
)

// document is the content of the file.
type document struct {
	Version int `json:"version"`
	// Pins has the pins in hexadecimal by the names of the servers.
	Pins map[string]string `json:"pins"`
}

// Pin implements identity.Store. A file that can not be read or understood is an
// error, never an unknown server.
func (s *Store) Pin(ctx context.Context, server string) (*identity.Pin, error) {
	if readNeedsLock {
		unlock, err := s.lock(ctx)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	pins, err := s.read()
	if err != nil {
		return nil, err
	}
	if pin, known := pins[server]; known {
		return &pin, nil
	}
	return nil, nil
}

// Save implements identity.Store. The new file takes the place of the old one in
// one step, after it is on the disk: whoever reads sees the one or the other.
func (s *Store) Save(ctx context.Context, server string, previous *identity.Pin, pin identity.Pin) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	pins, err := s.read()
	if err != nil {
		return err
	}
	stored, known := pins[server]
	switch {
	case known && stored.Equal(pin):
		return nil
	case known != (previous != nil), known && !stored.Equal(*previous):
		return identity.ErrStoreChanged
	}
	pins[server] = pin
	return s.write(ctx, pins)
}

func (s *Store) read() (map[string]identity.Pin, error) {
	file, err := os.Open(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]identity.Pin{}, nil
	}
	if err != nil {
		return nil, unusable("the file can not be opened", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, unusable("the file can not be examined", err)
	}
	if !info.Mode().IsRegular() || writableByOthers(info) {
		return nil, unusable("the file is not a plain file that only its owner may write", nil)
	}
	text, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, unusable("the file can not be read", err)
	}
	if len(text) > maxFileBytes {
		return nil, unusable("the file is too large", nil)
	}
	return parse(text)
}

func parse(text []byte) (map[string]identity.Pin, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var content document
	if err := decoder.Decode(&content); err != nil {
		return nil, unusable("the file is not a store of pins", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, unusable("the file has more than one store of pins", nil)
	}
	if content.Version != version {
		return nil, unusable("the file has a format this program does not know", nil)
	}
	pins := make(map[string]identity.Pin, len(content.Pins)+1)
	for server, written := range content.Pins {
		pin, err := address.ParsePin(written)
		if err != nil {
			return nil, unusable("the file has a pin that is none", err)
		}
		pins[server] = *pin
	}
	return pins, nil
}

func (s *Store) write(ctx context.Context, pins map[string]identity.Pin) (err error) {
	content := document{Version: version, Pins: make(map[string]string, len(pins))}
	for server, pin := range pins {
		content.Pins[server] = pin.String()
	}
	text, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		return unusable("the pins can not be written", err)
	}
	if text = append(text, '\n'); len(text) > maxFileBytes {
		return unusable("there are too many pins for one file", nil)
	}
	// CreateTemp gives the rights 0600.
	file, err := os.CreateTemp(filepath.Dir(s.path), filepath.Base(s.path)+".*.new")
	if err != nil {
		return unusable("a new file can not be made", err)
	}
	defer func() {
		if err != nil {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()
	if _, err = file.Write(text); err == nil {
		err = file.Sync()
	}
	if err == nil {
		err = file.Close()
	}
	if err == nil {
		err = replace(ctx, file.Name(), s.path)
	}
	if err != nil {
		return unusable("the new file can not be written", err)
	}
	return nil
}

// retryPause is the pause before another look at a lock that is held.
const retryPause = 5 * time.Millisecond

// lock waits for the lock of the store.
func (s *Store) lock(ctx context.Context) (unlock func(), err error) {
	for {
		unlock, err = tryLock(s.path + ".lock")
		if err != nil {
			return nil, unusable("the lock file can not be used", err)
		}
		if unlock != nil {
			return unlock, nil
		}
		if err := wait(ctx, retryPause); err != nil {
			return nil, fault.Wrap(fault.Local, fault.CodeCanceled, step, "another program holds the lock", err)
		}
	}
}

func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func unusable(detail string, err error) error {
	return fault.Wrap(fault.Local, fault.CodeEnvironment, step, detail, err)
}
