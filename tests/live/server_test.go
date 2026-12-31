// Package live_test runs against a real shamir-server. SHAMIR_SERVER_BIN names the
// program; without it the tests are skipped, and with SHAMIR_LIVE_REQUIRED set
// they fail instead.
package live_test

import (
	"io"
	"net"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

const (
	superuser     = livetest.Superuser
	adminPassword = livetest.Password

	// patience bounds every wait of a test.
	patience = livetest.Patience
)

func TestMain(m *testing.M) { livetest.Main(m) }

// theServer is the server of all tests that do not stop it.
func theServer(t *testing.T) *livetest.Server {
	t.Helper()
	return livetest.Shared(t, livetest.Standard)
}

// relay passes bytes to the server and back until it is cut.
type relay struct {
	endpoint address.Endpoint
	listener net.Listener
	work     sync.WaitGroup

	mu   sync.Mutex
	open []net.Conn
}

func newRelay(t *testing.T, to address.Endpoint) *relay {
	t.Helper()
	r := &relay{}
	var err error
	dial := func() (net.Conn, error) { return net.Dial("tcp", to.DialAddress()) }
	if to.Kind() == address.Local {
		path := ""
		r.listener, path = peer.ListenLocal(t)
		r.endpoint, err = address.NewLocal(path)
		dial = func() (net.Conn, error) { return peer.DialLocal(to.Path()) }
	} else if r.listener, err = net.Listen("tcp", "127.0.0.1:0"); err == nil {
		r.endpoint, err = address.New(to.Kind(), "127.0.0.1", uint16(r.listener.Addr().(*net.TCPAddr).Port))
	}
	if err != nil {
		t.Fatal(err)
	}
	r.work.Go(func() {
		for {
			client, err := r.listener.Accept()
			if err != nil {
				return
			}
			server, err := dial()
			if err != nil {
				_ = client.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, client, server)
			r.mu.Unlock()
			for _, way := range [][2]net.Conn{{client, server}, {server, client}} {
				r.work.Go(func() {
					_, _ = io.Copy(way[0], way[1])
					_ = way[0].Close()
				})
			}
		}
	})
	t.Cleanup(func() {
		_ = r.listener.Close()
		r.cut()
		r.work.Wait()
	})
	return r
}

// cut closes every connection.
func (r *relay) cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.open {
		_ = conn.Close()
	}
	r.open = nil
}
