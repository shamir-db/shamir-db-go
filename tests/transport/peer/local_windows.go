package peer

import (
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/go-winio"
)

var pipes atomic.Uint32

func localPath(testing.TB) string {
	return fmt.Sprintf(`\\.\pipe\shamir-go-peer-%d-%d`, os.Getpid(), pipes.Add(1))
}

// DialLocal opens a connection to a local listener, without the code under test.
func DialLocal(path string) (net.Conn, error) { return winio.DialPipe(path, nil) }

// listenLocal gives the pipe the buffers it has in the real server. Without one a
// write would wait for the reader.
func listenLocal(path string) (net.Listener, error) {
	return winio.ListenPipe(path, &winio.PipeConfig{InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10})
}
