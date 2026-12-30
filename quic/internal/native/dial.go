package native

import (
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
	c, err := l.race(ctx, servers, config)
	if err != nil {
		return nil, err
	}
	return c, nil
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

// race takes the first connection there is. When it returns, nothing is left of the others.
func (l Limits) race(ctx context.Context, servers []netip.AddrPort, config *tls.Config) (*conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		conn *conn
		err  error
	}
	results := make(chan result, len(servers))
	for i, server := range servers {
		go func() {
			turn := time.NewTimer(time.Duration(i) * stagger)
			defer turn.Stop()
			select {
			case <-turn.C:
				c, err := l.connect(ctx, server, config)
				results <- result{c, err}
			case <-ctx.Done():
				results <- result{err: ctx.Err()}
			}
		}()
	}
	var won *conn
	var failure error
	for range servers {
		switch r := <-results; {
		case r.err != nil:
			if failure == nil {
				failure = r.err
			}
		case won == nil:
			won = r.conn
			cancel()
		default:
			r.conn.Abort()
		}
	}
	if won == nil {
		return nil, failure
	}
	return won, nil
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
