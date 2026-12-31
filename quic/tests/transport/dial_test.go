package transport_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// silence is an address at which somebody listens who says nothing.
func silence(t *testing.T) (*net.UDPConn, netip.AddrPort) {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	return socket, socket.LocalAddr().(*net.UDPAddr).AddrPort()
}

// accepting is a server that takes every connection and says nothing over it.
func accepting(t *testing.T, o listen.Options) netip.AddrPort {
	t.Helper()
	l := listen.QUIC(t, o)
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
	return netip.MustParseAddrPort(l.Endpoint.DialAddress())
}

// forBrowsers speaks another protocol.
func forBrowsers(config *tls.Config) { config.NextProtos = []string{"h3"} }

func TestAddressesOfAName(t *testing.T) {
	noGoroutinesLeft(t, "addresses", func(t *testing.T) {
		there := accepting(t, listen.Options{})
		_, nobody := silence(t)
		// No system sends anything to the port 0.
		wrong := netip.AddrPortFrom(there.Addr(), 0)
		begin := time.Now()
		for name, servers := range map[string][]netip.AddrPort{
			"one":                     {there},
			"the first says nothing":  {nobody, there},
			"the second says nothing": {there, nobody},
			"the same address, twice": {there, there},
			// Each would have to wait for its turn, if a failure did not end that of the last.
			"many that fail at once": append(slices.Repeat([]netip.AddrPort{wrong}, 100), there),
		} {
			c, err := native.Limits{}.DialFirst(patient(t), servers, unchecked())
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if state := c.ConnectionState(); state.NegotiatedProtocol != "shamir/1" || !state.HandshakeComplete {
				t.Errorf("%s: the connection is %+v", name, state)
			}
			c.Abort()
		}
		if took := time.Since(begin); took > 20*time.Second {
			t.Errorf("all that took %v", took)
		}
		for _, address := range []string{"127.0.0.1", "127.0.0.1:no-such-port", ""} {
			if c, err := (native.Limits{}).Dial(patient(t), address, unchecked()); c != nil || err == nil {
				t.Errorf("%q: %v, %v", address, c, err)
			}
		}
	})
}

// A server that answers and is not the right one is what the user is told of, at once, whatever
// the other addresses of the name do.
func TestARefusalBesideSilence(t *testing.T) {
	noGoroutinesLeft(t, "refusal", func(t *testing.T) {
		other := accepting(t, listen.Options{TLS: forBrowsers})
		_, nobody := silence(t)
		wrong := netip.AddrPortFrom(other.Addr(), 0)
		begin := time.Now()
		for name, servers := range map[string][]netip.AddrPort{
			"first": {other, nobody}, "last": {nobody, other}, "behind an address of no use": {wrong, other},
		} {
			_, err := native.Limits{}.DialFirst(patient(t), servers, unchecked())
			var alert tls.AlertError
			if !errors.As(err, &alert) || alert != 120 {
				t.Errorf("%s: %v", name, err)
			}
			// The same through the main module, whose own time for a connection is not over then.
			endpoint, err := address.New(address.QUIC, "db.example", 7331)
			if err != nil {
				t.Fatal(err)
			}
			_, err = channel.Open(patient(t), endpoint, channel.Options{Timeout: peer.Patience, QUIC: func(ctx context.Context, _ string, config *tls.Config) (channel.QUICConn, error) {
				conn, err := native.Limits{}.DialFirst(ctx, servers, config)
				if err != nil {
					return nil, err
				}
				return conn, nil
			}})
			wantFault(t, name, err, fault.ErrProtocol)
		}
		if took := time.Since(begin); took > peer.Patience/2 {
			t.Errorf("the refusals took %v", took)
		}
		// Without one the time that was over says more than an address that this computer can not use.
		soon, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := (native.Limits{}).DialFirst(soon, []netip.AddrPort{wrong, nobody}, unchecked()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("nobody answers: %v", err)
		}
	})
}

func TestFamiliesTakeTurns(t *testing.T) {
	parse := func(texts ...string) (servers []netip.AddrPort) {
		for _, text := range texts {
			servers = append(servers, netip.MustParseAddrPort(text))
		}
		return servers
	}
	for _, test := range []struct{ given, want []netip.AddrPort }{
		{parse("[::1]:1", "[::2]:1", "[::3]:1", "1.1.1.1:1"), parse("[::1]:1", "1.1.1.1:1", "[::2]:1", "[::3]:1")},
		{parse("1.1.1.1:1", "[::1]:1", "[::2]:1"), parse("1.1.1.1:1", "[::1]:1", "[::2]:1")},
		{parse("1.1.1.1:1", "2.2.2.2:1"), parse("1.1.1.1:1", "2.2.2.2:1")},
	} {
		if got := native.Mixed(test.given); !slices.Equal(got, test.want) {
			t.Errorf("%v: got %v, want %v", test.given, got, test.want)
		}
	}
}
