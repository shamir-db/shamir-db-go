package native

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

func addressOf(t *testing.T, l *peer.Listener) netip.AddrPort {
	t.Helper()
	addr, err := netip.ParseAddrPort(l.Endpoint.DialAddress())
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// silence is an address at which somebody listens who says nothing.
func silence(t *testing.T) netip.AddrPort {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	return socket.LocalAddr().(*net.UDPAddr).AddrPort()
}

// accepting takes the connections of a listener until it is closed.
func accepting(t *testing.T) *peer.Listener {
	t.Helper()
	l := listen.QUIC(t, listen.Options{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, err := l.Accept(); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		l.Close()
		<-done
	})
	return l
}

func TestAddressesOfAName(t *testing.T) {
	alive := accepting(t)
	there := addressOf(t, alive)
	for name, servers := range map[string][]netip.AddrPort{
		"one":                     {there},
		"the first says nothing":  {silence(t), there},
		"the second says nothing": {there, silence(t)},
		"the same address, twice": {there, there},
		// Not possible with the socket for IPv6.
		"the first fails at once": {netip.AddrPortFrom(netip.MustParseAddr("::ffff:127.0.0.1"), there.Port()), there},
	} {
		c, err := Limits{}.race(patient(t), servers, unchecked())
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if state := c.ConnectionState(); state.NegotiatedProtocol != "shamir/1" || !state.HandshakeComplete || state.DidResume {
			t.Errorf("%s: the connection is %+v", name, state)
		}
		c.Abort()
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c, err := (Limits{}).race(ctx, []netip.AddrPort{silence(t), silence(t)}, unchecked()); c != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("nobody waits: %v, %v", c, err)
	}
	for _, address := range []string{"127.0.0.1", "127.0.0.1:no-such-port", ""} {
		if c, err := (Limits{}).Dial(patient(t), address, unchecked()); c != nil || err == nil {
			t.Errorf("%q: %v, %v", address, c, err)
		}
	}
}
