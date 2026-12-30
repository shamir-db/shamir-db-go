//go:build !unix && !windows

package channel

import (
	"context"
	"errors"
	"net"
)

func dialLocal(context.Context, string) (net.Conn, error) {
	return nil, errors.New("this system has no local transport")
}
