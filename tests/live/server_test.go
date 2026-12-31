// Package live_test runs against a real shamir-server. SHAMIR_SERVER_BIN names the
// program; without it the tests are skipped, and with SHAMIR_LIVE_REQUIRED set
// they fail instead.
package live_test

import (
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	live atomic.Int64

	gateMu       sync.Mutex
	gate         chan struct{}
	gateHit      chan struct{}
	gateResponse bool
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
			r.live.Add(1)
			r.mu.Unlock()
			var remaining atomic.Int32
			remaining.Store(2)
			for i, way := range [][2]net.Conn{{client, server}, {server, client}} {
				way := way
				responseTraffic := i == 0
				r.work.Go(func() {
					reader := io.Reader(way[1])
					if responseTraffic {
						reader = gatedRelayReader{relay: r, source: way[1], response: true}
					} else {
						reader = gatedRelayReader{relay: r, source: way[1]}
					}
					_, _ = io.Copy(way[0], reader)
					_ = way[0].Close()
					if remaining.Add(-1) == 0 {
						r.live.Add(-1)
					}
				})
			}
		}
	})
	t.Cleanup(func() {
		_ = r.listener.Close()
		r.cut()
		waitForGroup(t, "relay", &r.work, patience)
	})
	return r
}

// gatedRelayReader pauses bytes in the selected direction at the relay.
type gatedRelayReader struct {
	relay    *relay
	source   net.Conn
	response bool
}

func (r gatedRelayReader) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	if n == 0 {
		return n, err
	}
	r.relay.gateMu.Lock()
	gate, hit := r.relay.gate, r.relay.gateHit
	if r.relay.gateResponse != r.response {
		gate, hit = nil, nil
	}
	r.relay.gateMu.Unlock()
	if gate != nil {
		select {
		case hit <- struct{}{}:
		default:
		}
		<-gate
	}
	return n, err
}

// holdTraffic gates request bytes on the relay until release is called, and reports when
// actual client traffic reaches the gate.
func (r *relay) holdTraffic() (<-chan struct{}, func()) {
	return r.holdDirection(false)
}

// holdResponses gates server-to-client bytes until release is called.
func (r *relay) holdResponses() (<-chan struct{}, func()) {
	return r.holdDirection(true)
}

func (r *relay) holdDirection(response bool) (<-chan struct{}, func()) {
	gate, hit := make(chan struct{}), make(chan struct{}, 1)
	r.gateMu.Lock()
	r.gate, r.gateHit, r.gateResponse = gate, hit, response
	r.gateMu.Unlock()
	return hit, func() {
		r.gateMu.Lock()
		if r.gate == gate {
			r.gate, r.gateHit = nil, nil
		}
		r.gateMu.Unlock()
		close(gate)
	}
}

// cut closes every connection and reports how many connections it cut.
func (r *relay) cut() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	cut := int(r.live.Load())
	for _, conn := range r.open {
		_ = conn.Close()
	}
	r.open = nil
	return cut
}

// connections counts the connections opened since the last cut.
func (r *relay) connections() int {
	return int(r.live.Load())
}

func waitForRelayDrain(t testing.TB, r *relay) bool {
	t.Helper()
	timer := time.NewTimer(patience)
	defer timer.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for r.connections() != 0 {
		select {
		case <-timer.C:
			t.Errorf("relay connections did not close within %v", patience)
			return false
		case <-ticker.C:
		}
	}
	return true
}

func waitForGroup(t testing.TB, what string, group *sync.WaitGroup, limit time.Duration) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		t.Errorf("%s did not finish within %v", what, limit)
		return false
	}
}

func clientGoroutineStacks() map[string]int {
	const module = "github.com/shamir-db/shamir-db-go/internal/"
	all := make([]byte, 4<<20)
	stacks := string(all[:runtime.Stack(all, true)])
	got := make(map[string]int)
	for stack := range strings.SplitSeq(stacks, "\n\n") {
		if !strings.Contains(stack, module) || strings.Contains(stack, "/tests/") {
			continue
		}
		if _, frames, ok := strings.Cut(stack, "\n"); ok {
			got[frames]++
		}
	}
	return got
}

func wantNoClientGoroutines(t testing.TB, baseline map[string]int) {
	t.Helper()
	deadline := time.NewTimer(patience)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		current := clientGoroutineStacks()
		var left []string
		for stack, count := range current {
			if count > baseline[stack] {
				left = append(left, stack)
			}
		}
		if len(left) == 0 {
			return
		}
		select {
		case <-deadline.C:
			t.Errorf("goroutines of this test's client are left:\n%s", strings.Join(left, "\n\n"))
			return
		case <-ticker.C:
		}
	}
}
