//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package pinfile

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

func writableByOthers(info fs.FileInfo) bool {
	return info.Mode().Perm()&0o022 != 0 || !trusted(info)
}

// trusted reports whether this user or root is the owner.
func trusted(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

func checkDirectory(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	sticky := info.Mode()&fs.ModeSticky != 0
	if info.Mode().Perm()&0o022 != 0 && !sticky || !trusted(info) {
		return fmt.Errorf("the rights are %v", info.Mode())
	}
	return nil
}

// open needs no second try: a file that is replaced stays whole for its readers.
func open(_ context.Context, path string) (*os.File, error) { return os.Open(path) }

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

// syncDirectory brings the new name of a file to the disk.
func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	if err := directory.Sync(); !errors.Is(err, syscall.EINVAL) {
		return err
	}
	// This file system can not do it.
	return nil
}
