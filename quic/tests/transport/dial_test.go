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

	quicgo "github.com/quic-go/quic-go"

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
		there, full := accepting(t, listen.Options{}), accepting(t, listen.Options{IsFull: true})
		_, nobody := silence(t)
		begin := time.Now()
		for name, servers := range map[string][]netip.AddrPort{
			"one":                     {there},
			"the first says nothing":  {nobody, there},
			"the second says nothing": {there, nobody},
			"the same address, twice": {there, there},
			// Each would have to wait a quarter of a second for its turn, if a failure did not end
			// that of the last. An address at which nobody is does cost that: no system tells of it.
			"many that fail at once": append(slices.Repeat([]netip.AddrPort{full}, 100), there),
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
		other, full := accepting(t, listen.Options{TLS: forBrowsers}), accepting(t, listen.Options{IsFull: true})
		_, nobody := silence(t)
		begin := time.Now()
		quick := native.Limits{Grace: 50 * time.Millisecond}
		for name, servers := range map[string][]netip.AddrPort{
			"first": {other, nobody}, "last": {nobody, other}, "behind one that fails": {full, other},
		} {
			_, err := quick.DialFirst(patient(t), servers, unchecked())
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
				conn, err := quick.DialFirst(ctx, servers, config)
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
	})
}

// An address that this computer can not use says less than everything else. Here it has the
// port 0: Linux refuses to send there, and Windows sends and says nothing.
func TestAnAddressOfNoUse(t *testing.T) {
	noGoroutinesLeft(t, "address", func(t *testing.T) {
		full := accepting(t, listen.Options{IsFull: true})
		_, nobody := silence(t)
		useless := netip.AddrPortFrom(full.Addr(), 0)
		dial := func(limit time.Duration, second netip.AddrPort) error {
			soon, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()
			_, err := native.Limits{}.DialFirst(soon, []netip.AddrPort{useless, second}, unchecked())
			return err
		}
		if err := dial(100*time.Millisecond, nobody); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("beside silence: %v", err)
		}
		// The time is for Windows, where the first one goes on until its end.
		err := dial(2*time.Second, full)
		var failure *quicgo.TransportError
		if !errors.As(err, &failure) || !failure.Remote || failure.ErrorCode != quicgo.ConnectionRefused {
			t.Errorf("beside a server that is full: %v", err)
		}
	})
}

// The first address is the right one and far away, the second is a wrong server next door. It
// answers first, and does not end the try that began before its own.
func TestAWrongServerThatIsNearer(t *testing.T) {
	noGoroutinesLeft(t, "nearer", func(t *testing.T) {
		l := listen.QUIC(t, listen.Options{})
		far := listen.NewRelay(t, l.Endpoint)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = l.Accept()
		}()
		near := accepting(t, listen.Options{TLS: forBrowsers})
		far.Lose(true)
		// Longer than it takes until the second address has its turn and has answered.
		time.AfterFunc(400*time.Millisecond, func() { far.Lose(false) })
		c, err := native.Limits{Grace: peer.Patience}.DialFirst(patient(t),
			[]netip.AddrPort{netip.MustParseAddrPort(far.Endpoint.DialAddress()), near}, unchecked())
		if err != nil {
			l.Close()
			t.Fatal(err)
		}
		c.Abort()
		peer.Soon(t, "the connection at the right server", done)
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
