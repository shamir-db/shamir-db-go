package pinfile

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// The access lists are not looked at; Store says so.

func writableByOthers(fs.FileInfo) bool { return false }

// checkDirectory finds a directory that is away, for example on a share: the file
// in it would seem to be missing.
func checkDirectory(path string) error {
	_, err := os.Stat(path)
	return err
}

// syncDirectory does nothing: the system has no such call for a program without
// special rights.
func syncDirectory(string) error { return nil }

const (
	errorAccessDenied     = syscall.Errno(5)
	errorSharingViolation = syscall.Errno(32)
)

// tryLock returns nil without an error when somebody else holds the lock. The
// lock is the file itself, opened so that nobody else can open it. It stays.
func tryLock(path string) (unlock func(), err error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const shared = 0
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, shared, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, errorSharingViolation) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = syscall.CloseHandle(handle) }, nil
}

// Tries bound the waits for whoever has the file open for a moment: a reader keeps
// a writer out, a writer a reader, and a virus scanner both.
const (
	openTries    = 40
	replaceTries = 200
)

func open(ctx context.Context, path string) (file *os.File, err error) {
	err = repeat(ctx, openTries, func() (err error) {
		file, err = os.Open(path)
		return err
	})
	return file, err
}

func replace(ctx context.Context, from, to string) error {
	return repeat(ctx, replaceTries, func() error { return os.Rename(from, to) })
}

func repeat(ctx context.Context, tries int, op func() error) error {
	for try := 1; ; try++ {
		err := op()
		if !errors.Is(err, errorAccessDenied) && !errors.Is(err, errorSharingViolation) || try == tries {
			return err
		}
		if wait(ctx, retryPause) != nil {
			return err
		}
	}
}
