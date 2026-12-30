package pinfile

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// readNeedsLock: a file somebody has open can not be replaced.
const readNeedsLock = true

// The access control lists are not looked at.
func writableByOthers(fs.FileInfo) bool { return false }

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

// maxReplaces bounds the wait for a virus scanner or an indexer that has just
// opened the file.
const maxReplaces = 100

func replace(ctx context.Context, from, to string) error {
	for try := 1; ; try++ {
		err := os.Rename(from, to)
		if !errors.Is(err, errorAccessDenied) && !errors.Is(err, errorSharingViolation) || try == maxReplaces {
			return err
		}
		if wait(ctx, retryPause) != nil {
			return err
		}
	}
}
