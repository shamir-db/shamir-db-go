package channel

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

// dialLocal opens a named pipe. The server may not act as this user. The
// library keeps one goroutine for all pipes of the process, which no Close ends.
func dialLocal(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, path)
}
