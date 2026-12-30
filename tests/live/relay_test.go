package live_test

import (
	"io"
	"net"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{listener: listener}
	if r.endpoint, err = address.New(to.Kind(), "127.0.0.1", uint16(listener.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	r.work.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", to.DialAddress())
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
		_ = listener.Close()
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
