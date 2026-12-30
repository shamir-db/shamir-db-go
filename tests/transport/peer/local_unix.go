//go:build unix

package peer

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// localPath is short: a socket path has little room, and t.TempDir has the name
// of the test in it.
func localPath(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "peer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func listenLocal(path string) (net.Listener, error) { return net.Listen("unix", path) }
