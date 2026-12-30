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
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

// Store is an identity.Store in one JSON file. Every call reads the file, so
// several programs may use it; a lock file beside it, held only while the file is
// replaced, keeps their changes apart. The lock is one of the system and ends with
// its program, also when that crashes. A program that may only read needs none.
//
// A pin is no secret, but whoever can write the file, or take it away, chooses
// which server is trusted. New files have the rights 0600. On Unix a file or a
// directory that somebody else than this user and root may write is refused; a
// directory like /tmp, where everybody may write but remove only his own, is
// taken. The directories above it are not looked at.
//
// On Windows neither the access list of the file nor the one of the directory is
// looked at: put the file where only its user may write. There, a pin may also be
// missing after a loss of power right after Save.
type Store struct {
	path string
	// patience bounds the wait for the lock.
	patience time.Duration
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
	return &Store{path: absolute, patience: lockPatience}, nil
}

const (
	step = "pin store"
	// maxFileBytes bounds what is read: about 8,000 servers.
	maxFileBytes = 1 << 20
	version      = 1
	// lockPatience is far more than a program needs to replace the file.
	lockPatience = 10 * time.Second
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
	if err := checkName(server); err != nil {
		return nil, err
	}
	pins, err := s.read(ctx)
	if errors.Is(err, errMissing) && s.wasUsed() {
		// Windows may say so of a file that is replaced at this moment. Whoever holds
		// the lock replaces none.
		var unlock func()
		if unlock, err = s.lock(ctx); err != nil {
			return nil, err
		}
		defer unlock()
		pins, err = s.read(ctx)
	}
	if err != nil && !errors.Is(err, errMissing) {
		return nil, err
	}
	if pin, known := pins[server]; known {
		return &pin, nil
	}
	return nil, nil
}

// Save implements identity.Store. The new file takes the place of the old one in
// one step, after it is on the disk: whoever reads sees the one or the other. On
// Unix the step itself is on the disk too when Save returns.
func (s *Store) Save(ctx context.Context, server string, previous *identity.Pin, pin identity.Pin) error {
	if err := checkName(server); err != nil {
		return err
	}
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	pins, err := s.read(ctx)
	if err != nil && !errors.Is(err, errMissing) {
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

// checkName refuses a name that JSON would change: its pin would not be found
// again, and two such names would share one.
func checkName(server string) error {
	if !utf8.ValidString(server) {
		return fault.New(fault.Local, fault.CodeInput, step, "the name of the server is not UTF-8")
	}
	return nil
}

// errMissing says that there is no file. It is not an error of the store.
var errMissing = errors.New("there is no store yet")

// wasUsed reports whether somebody has saved a pin here: the lock file stays.
func (s *Store) wasUsed() bool {
	_, err := os.Stat(s.lockPath())
	return !errors.Is(err, fs.ErrNotExist)
}

func (s *Store) lockPath() string { return s.path + ".lock" }

// read returns no pins and errMissing when there is no file.
func (s *Store) read(ctx context.Context) (map[string]identity.Pin, error) {
	// A file that is not there means an unknown server: nobody else may have
	// removed it.
	if err := checkDirectory(filepath.Dir(s.path)); err != nil {
		return nil, unusable("the directory is not one where only its owner may write", err)
	}
	file, err := open(ctx, s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]identity.Pin{}, errMissing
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
	if err == nil {
		err = syncDirectory(filepath.Dir(s.path))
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
	within, cancel := context.WithTimeout(ctx, s.patience)
	defer cancel()
	for {
		unlock, err = tryLock(s.lockPath())
		if err != nil {
			return nil, unusable("the lock file can not be used", err)
		}
		if unlock != nil {
			return unlock, nil
		}
		if err := wait(within, retryPause); err != nil {
			code := fault.CodeEnvironment
			if ctx.Err() != nil {
				code = fault.CodeCanceled
			}
			return nil, fault.Wrap(fault.Local, code, step, "another program holds the lock file open", err)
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
