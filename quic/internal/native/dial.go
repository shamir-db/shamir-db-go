package native

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	quicgo "github.com/quic-go/quic-go"

	shamir "github.com/shamir-db/shamir-db-go"
)

// Dial opens a connection and its stream, see shamir.QUICDialer. All addresses of a name are
// tried, one shortly after the other: a UDP port that nobody serves says nothing.
func (l Limits) Dial(ctx context.Context, address string, config *tls.Config) (shamir.QUICConn, error) {
	servers, err := resolve(ctx, address)
	if err != nil {
		return nil, err
	}
	return l.DialFirst(ctx, Mixed(servers), config)
}

func resolve(ctx context.Context, address string) ([]netip.AddrPort, error) {
	host, service, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := net.DefaultResolver.LookupPort(ctx, "udp", service)
	if err != nil {
		return nil, err
	}
	hosts, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	servers := make([]netip.AddrPort, len(hosts))
	for i, ip := range hosts {
		servers[i] = netip.AddrPortFrom(ip.Unmap(), uint16(port))
	}
	return servers, nil
}

// Mixed lets IPv6 and IPv4 take turns, beginning with the first address: often it is a whole
// family that does not work (RFC 8305, 4).
func Mixed(servers []netip.AddrPort) []netip.AddrPort {
	var families [2][]netip.AddrPort
	for _, server := range servers {
		family := 0
		if server.Addr().Is4() != servers[0].Addr().Is4() {
			family = 1
		}
		families[family] = append(families[family], server)
	}
	mixed := make([]netip.AddrPort, 0, len(servers))
	for i := range servers {
		for _, family := range families {
			if i < len(family) {
				mixed = append(mixed, family[i])
			}
		}
	}
	return mixed
}

// DialFirst takes the first connection there is to one of the servers. The next one gets its
// try when the last has failed or a moment has passed. A server that answers and is not the
// right one ends it, as over TCP, where only the first that answers is asked: no other try
// begins. Those that began before the one of that server get a moment, because a handshake
// takes several round trips and a wrong server may only be nearer. When DialFirst returns,
// nothing is left of the others.
func (l Limits) DialFirst(ctx context.Context, servers []netip.AddrPort, config *tls.Config) (shamir.QUICConn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		at   int
		conn *conn
		err  error
	}
	results := make(chan result)
	turn := time.NewTimer(0)
	defer turn.Stop()
	begun, running, isDecided := 0, 0, false
	stops := make([]context.CancelFunc, len(servers))
	begin := func() {
		at := begun
		begun++
		running++
		turn.Reset(stagger)
		var try context.Context
		try, stops[at] = context.WithCancel(ctx)
		go func() {
			c, err := l.connect(try, servers[at], config)
			results <- result{at, c, err}
		}()
	}

	var won *conn
	var isLate <-chan time.Time
	failures := make([]error, len(servers))
	for running > 0 || begun == 0 {
		var next <-chan time.Time
		if begun < len(servers) && !isDecided {
			next = turn.C
		}
		select {
		case <-next:
			begin()
		case <-isLate:
			cancel()
		case r := <-results:
			running--
			switch {
			case r.err == nil && won == nil:
				won = r.conn
			case r.err == nil:
				r.conn.Abort()
			default:
				failures[r.at] = r.err
			}
			switch {
			case won != nil || ctx.Err() != nil:
				isDecided = true
				cancel()
			case isRefusal(r.err):
				isDecided = true
				for _, stop := range stops[r.at:begun] {
					stop()
				}
				if isLate == nil {
					isLate = time.After(cmp.Or(l.Grace, grace))
				}
			case !isDecided && begun < len(servers):
				begin()
			}
		}
	}
	if won == nil {
		return nil, telling(failures)
	}
	return won, nil
}

// isRefusal reports that a server has answered which is not the right one.
func isRefusal(err error) bool {
	var certificate *tls.CertificateVerificationError
	var alert tls.AlertError
	return errors.As(err, &certificate) || errors.As(err, &alert)
}

// telling picks the error that says most, and of two such the one of the first address, so that
// nobody is told something else because another address was faster.
func telling(failures []error) (most error) {
	best := -1
	for _, failure := range failures {
		if weight := weightOf(failure); weight > best {
			most, best = failure, weight
		}
	}
	return most
}

func weightOf(err error) int {
	var socket *net.OpError
	var failure *quicgo.TransportError
	switch {
	case err == nil:
		// There was no try.
		return -1
	case isRefusal(err):
		return 3
	case errors.As(err, &socket), errors.As(err, &failure) && !failure.Remote:
		// Nothing has left this computer, for example because it has no IPv6. The library makes
		// a failure of its own of what the system says to its first packet.
		return 0
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return 1
	}
	return 2
}

func (l Limits) connect(ctx context.Context, server netip.AddrPort, config *tls.Config) (*conn, error) {
	network := "udp6"
	if server.Addr().Is4() {
		network = "udp4"
	}
	socket, err := net.ListenUDP(network, nil)
	if err != nil {
		return nil, err
	}
	c := newConn(socket, l)
	c.quic, err = c.transport.Dial(ctx, net.UDPAddrFromAddrPort(server), config, l.config(c.tail))
	if err == nil {
		c.stream, err = c.quic.OpenStreamSync(ctx)
	}
	if err != nil {
		c.Abort()
		return nil, alerted(err)
	}
	return c, nil
}

// alerted names the alert of TLS that the library gives as a number when the server has sent
// it.
func alerted(err error) error {
	var failure *quicgo.TransportError
	if errors.As(err, &failure) && failure.ErrorCode.IsCryptoError() {
		return fmt.Errorf("%w%.0w", err, tls.AlertError(failure.ErrorCode-0x100))
	}
	return err
}
