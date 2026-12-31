package listen

import (
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

// Relay passes datagrams between clients and a server until it is cut.
type Relay struct {
	Endpoint address.Endpoint

	// losing says that what the server sends gets lost, and lost counts those datagrams that
	// are full, so that there are data in them.
	losing atomic.Bool
	lost   atomic.Int64

	front *net.UDPConn
	work  sync.WaitGroup

	mu     sync.Mutex
	isOver bool
	flows  map[netip.AddrPort]*flow
}

// flow is the way of one client. back is the socket that the server sees.
type flow struct {
	back  *net.UDPConn
	isCut atomic.Bool
}

// NewRelay starts one that ends with the test.
func NewRelay(t testing.TB, to address.Endpoint) *Relay {
	t.Helper()
	server, err := net.ResolveUDPAddr("udp4", to.DialAddress())
	if err != nil {
		t.Fatal(err)
	}
	r := &Relay{flows: map[netip.AddrPort]*flow{}}
	if r.front, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.front.Close()
		r.mu.Lock()
		r.isOver = true
		for _, f := range r.flows {
			_ = f.back.Close()
		}
		r.mu.Unlock()
		r.work.Wait()
	})
	if r.Endpoint, err = address.New(address.QUIC, "127.0.0.1", r.front.LocalAddr().(*net.UDPAddr).AddrPort().Port()); err != nil {
		t.Fatal(err)
	}
	r.work.Go(func() { r.forth(server) })
	return r
}

// Cut silences the ways there are, for both sides. That is all that somebody between them can
// do. Who comes later gets a new way.
func (r *Relay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.flows {
		f.isCut.Store(true)
	}
}

// Lose lets everything that the server sends get lost, until it is told to stop with that.
func (r *Relay) Lose(isLosing bool) { r.losing.Store(isLosing) }

// Lost is how many datagrams with data of the server have got lost.
func (r *Relay) Lost() int64 { return r.lost.Load() }

// full is the size of a datagram that has more in it than acknowledgements.
const full = 1000

// forth passes what the clients send. A datagram that can not be passed is lost.
func (r *Relay) forth(server *net.UDPAddr) {
	datagram := make([]byte, 64<<10)
	for {
		size, client, err := r.front.ReadFromUDPAddrPort(datagram)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		if f := r.way(client, server); f != nil && !f.isCut.Load() {
			_, _ = f.back.Write(datagram[:size])
		}
	}
}

func (r *Relay) way(client netip.AddrPort, server *net.UDPAddr) *flow {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f := r.flows[client]; f != nil || r.isOver {
		return f
	}
	back, err := net.DialUDP("udp4", nil, server)
	if err != nil {
		return nil
	}
	f := &flow{back: back}
	r.flows[client] = f
	r.work.Go(func() {
		datagram := make([]byte, 64<<10)
		for {
			size, err := back.Read(datagram)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			switch {
			case err != nil || f.isCut.Load():
			case r.losing.Load():
				if size >= full {
					r.lost.Add(1)
				}
			default:
				_, _ = r.front.WriteToUDPAddrPort(datagram[:size], client)
			}
		}
	})
	return f
}
