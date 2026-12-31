package address

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

const (
	schemeTCP       = "shamir+tcp"
	schemeWebSocket = "shamir+ws"
	schemeQUIC      = "shamir+quic"
	schemeUnix      = "shamir+unix"
)

// Target is an address and what its text says about the login.
type Target struct {
	Endpoint Endpoint
	// Account is empty when the text names none.
	Account string
	// Pin is nil when the text has none.
	Pin *identity.Pin
	// AcceptNew is accept_new_host=1: without a pin, trust the first server.
	AcceptNew bool
}

// Parse reads the forms of the protocol documents, and that of QUIC, for which they have
// none, after their pattern:
//
//	shamir+tcp://alice@db.example.com:7331?pin=...
//	shamir+tcp://127.0.0.1:7334?plain=1
//	shamir+ws://[2001:db8::1]:7332?accept_new_host=1
//	shamir+quic://db.example.com:7331
//	/run/shamir.sock
//	\\.\pipe\shamir
//
// The port may be left out where the server's example configuration has one. A
// pin is SHA-256 of the server's public key, in base64url or in hexadecimal. A
// password has no place in an address and is refused, as is every other
// parameter. No error repeats the text: it may hold a password.
func Parse(text string) (Target, error) {
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, `\`) {
		endpoint, err := NewLocal(text)
		return Target{Endpoint: endpoint}, err
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme == "" {
		return Target{}, bad("this is neither a URL nor a local address")
	}
	kind, port := TLS, uint16(DefaultTLSPort)
	switch u.Scheme {
	case schemeTCP:
	case schemeWebSocket:
		kind, port = WebSocket, DefaultWebSocketPort
	case schemeQUIC:
		kind, port = QUIC, DefaultQUICPort
	case schemeUnix:
		return Target{}, bad("a local address is written alone, without a scheme")
	default:
		return Target{}, bad("the scheme is not shamir+tcp, shamir+ws or shamir+quic")
	}
	if u.Opaque != "" || u.Path != "" && u.Path != "/" || u.Fragment != "" {
		return Target{}, bad("an address has no path and no fragment")
	}
	var target Target
	if u.User != nil {
		if _, has := u.User.Password(); has {
			return Target{}, bad("a password has no place in an address")
		}
		if target.Account = u.User.Username(); target.Account == "" {
			return Target{}, bad("the account is empty")
		}
	}
	if err := target.query(u, &kind); err != nil {
		return Target{}, err
	}
	switch written := u.Port(); {
	case written != "":
		n, err := strconv.ParseUint(written, 10, 16)
		if err != nil {
			return Target{}, bad("the port is not a number up to 65535")
		}
		port = uint16(n)
	case strings.HasSuffix(u.Host, ":"):
		return Target{}, bad("the port is empty")
	case kind == Plain:
		return Target{}, bad("TCP without TLS has no default port")
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		host = "[" + host + "]"
	}
	target.Endpoint, err = New(kind, host, port)
	return target, err
}

// query reads the parameters, each at most once.
func (t *Target) query(u *url.URL, kind *Kind) error {
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return bad("the parameters can not be read")
	}
	for name, given := range values {
		if len(given) != 1 {
			return bad("a parameter is there twice")
		}
		value := given[0]
		switch name {
		case "plain", "accept_new_host":
			if value != "0" && value != "1" {
				return bad(name + " is 0 or 1")
			}
			on := value == "1"
			if name == "accept_new_host" {
				t.AcceptNew = on
			} else if on {
				if *kind != TLS {
					return bad("only shamir+tcp is possible without TLS")
				}
				*kind = Plain
			}
		case "pin":
			if t.Pin, err = ParsePin(value); err != nil {
				return err
			}
		default:
			return bad("an address knows the parameters pin, accept_new_host and plain")
		}
	}
	return nil
}

// ParsePin reads the 32 bytes of a pin in base64url, padded or not, or in
// hexadecimal, as Pin.String writes it.
func ParsePin(text string) (*identity.Pin, error) {
	var raw []byte
	var err error
	if len(text) == hex.EncodedLen(len(identity.Pin{})) {
		raw, err = hex.DecodeString(text)
	} else {
		raw, err = base64.RawURLEncoding.Strict().DecodeString(strings.TrimSuffix(text, "="))
	}
	if err != nil || len(raw) != len(identity.Pin{}) {
		return nil, bad("a pin is 32 bytes in base64url or hexadecimal")
	}
	pin := identity.Pin(raw)
	return &pin, nil
}
