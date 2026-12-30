//go:build !windows && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package pinfile

import (
	"context"
	"errors"
	"io/fs"
	"os"
)

// errNoStore: without a lock and without a check of the rights the store would
// promise what it does not do.
var errNoStore = errors.New("this system has no store of pins in a file")

func writableByOthers(fs.FileInfo) bool { return true }

func checkDirectory(string) error { return errNoStore }

func open(context.Context, string) (*os.File, error) { return nil, errNoStore }

func tryLock(string) (func(), error) { return nil, errNoStore }

func replace(context.Context, string, string) error { return errNoStore }

func syncDirectory(string) error { return errNoStore }
