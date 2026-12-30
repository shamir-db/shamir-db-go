//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package pinfile

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// readNeedsLock: a file that is replaced stays whole for those who have it open.
const readNeedsLock = false

func writableByOthers(info fs.FileInfo) bool {
	if info.Mode().Perm()&0o022 != 0 {
		return true
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || stat.Uid != 0 && int(stat.Uid) != os.Geteuid()
}

// tryLock returns nil without an error when somebody else holds the lock. The
// lock file stays: without it two programs could hold locks of two files.
func tryLock(path string) (unlock func(), err error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func replace(_ context.Context, from, to string) error { return os.Rename(from, to) }
