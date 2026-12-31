// Package address says where a server is: the ways to reach one, their
// written forms and the authority a login with a key signs.
package address

import (
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

// Kind is a way to reach a server.
type Kind uint8

const (
	// TLS is TCP with TLS 1.3.
	TLS Kind = iota + 1
	// Plain is TCP without TLS, only on literal loopback addresses.
	Plain
	// WebSocket is the native WebSocket endpoint, always over TLS 1.3: the
	// server has no WebSocket without it.
	WebSocket
	// Local is a Unix socket or, on Windows, a named pipe.
	Local
	// QUIC is the native profile of QUIC, which has TLS 1.3 within it.
	QUIC
)

// Ports of the server's example configuration. TCP without TLS has none there. The one
// of QUIC is a port of UDP.
const (
	DefaultTLSPort       = 7331
	DefaultWebSocketPort = 7332
	DefaultQUICPort      = 7331
)

// Endpoint is one address of a server. Make it with New, NewLocal or Parse;
// the zero value is none.
type Endpoint struct {
	kind Kind
	// host is a name in lower case or an IP address in its short form.
	host string
	port uint16
	path string
}

// New returns the endpoint of a host. An IPv6 address may have its brackets.
func New(kind Kind, host string, port uint16) (Endpoint, error) {
	plainDottedHost := kind == Plain && strings.HasSuffix(strings.TrimSuffix(host, "]"), ".")
	switch kind {
	case TLS, Plain, WebSocket, QUIC:
	default:
		return Endpoint{}, bad("a host is for TCP, WebSocket and QUIC only")
	}
	if port == 0 {
		return Endpoint{}, bad("the port is missing")
	}
	host, err := canonicalHost(host)
	if err != nil {
		return Endpoint{}, err
	}
	if kind == Plain {
		if plainDottedHost {
			return Endpoint{}, bad("TCP without TLS is for literal loopback addresses only")
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Unmap().IsLoopback() {
			return Endpoint{}, bad("TCP without TLS is for literal loopback addresses only")
		}
	}
	return Endpoint{kind: kind, host: host, port: port}, nil
}

// NewLocal returns the endpoint of an absolute socket path, or on Windows of a
// pipe such as \\.\pipe\shamir. The address goes to the system as it is.
func NewLocal(path string) (Endpoint, error) {
	if err := checkLocal(runtime.GOOS, path); err != nil {
		return Endpoint{}, err
	}
	return Endpoint{kind: Local, path: path}, nil
}

// Kind is the way to reach the server, 0 for the zero value.
func (e Endpoint) Kind() Kind { return e.kind }

// Host is the name or the IP address without brackets, empty for Local.
func (e Endpoint) Host() string { return e.host }

// Path is the socket path or the name of the pipe, empty for a host.
func (e Endpoint) Path() string { return e.path }

// Authority is what is dialled, as a login with a key signs it: host:port with
// an IPv6 address in brackets, or the local endpoint itself.
func (e Endpoint) Authority() string {
	switch e.kind {
	case 0:
		return ""
	case Local:
		return e.path
	}
	return login.Authority(e.host, e.port)
}

// DialAddress is host:port for package net, empty for Local.
func (e Endpoint) DialAddress() string {
	if e.kind == 0 || e.kind == Local {
		return ""
	}
	return net.JoinHostPort(e.host, strconv.Itoa(int(e.port)))
}

// String is a form that Parse reads.
func (e Endpoint) String() string {
	switch e.kind {
	case TLS:
		return schemeTCP + "://" + e.Authority()
	case Plain:
		return schemeTCP + "://" + e.Authority() + "?plain=1"
	case WebSocket:
		return schemeWebSocket + "://" + e.Authority()
	case QUIC:
		return schemeQUIC + "://" + e.Authority()
	case Local:
		return e.path
	default:
		return "no address"
	}
}

const (
	maxHostBytes  = 253
	maxLabelBytes = 63
)

// canonicalHost brings a host to the one form that is dialled and signed. The
// server compares names byte by byte.
func canonicalHost(host string) (string, error) {
	if inner, ok := strings.CutPrefix(host, "["); ok {
		if inner, ok = strings.CutSuffix(inner, "]"); !ok || !strings.Contains(inner, ":") {
			return "", bad("brackets are for an IPv6 address")
		}
		host = inner
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", bad("an IPv6 address with a zone is not supported")
		}
		return ip.String(), nil
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > maxHostBytes {
		return "", bad("the host is empty or too long")
	}
	last := ""
	for label := range strings.SplitSeq(host, ".") {
		last = label
		if label == "" || len(label) > maxLabelBytes || label[0] == '-' || label[len(label)-1] == '-' {
			return "", bad("the host is not a name or an IP address")
		}
		for i := range len(label) {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", bad("the host has a character that no name has; write an international name as xn--")
			}
		}
	}
	// Some systems read 127.1 or 0177.0.0.1 as an address of their own choice.
	if strings.Trim(last, "0123456789") == "" {
		return "", bad("the host is not a complete IPv4 address")
	}
	return strings.ToLower(host), nil
}

const (
	pipePrefix   = `\\.\pipe\`
	maxPipeUnits = 256
)

// checkLocal applies the rules of the server for system (TRANSPORT_UNIX.md, 8).
func checkLocal(system, path string) error {
	if strings.IndexByte(path, 0) >= 0 || !utf8.ValidString(path) {
		return bad("the local address has a NUL byte or is not UTF-8")
	}
	if system == "windows" {
		if len(path) < len(pipePrefix) || !strings.EqualFold(path[:len(pipePrefix)], pipePrefix) {
			return bad(`a local address begins with \\.\pipe\ on Windows`)
		}
		if name := path[len(pipePrefix):]; name == "" || strings.Contains(name, `\`) {
			return bad("the name of the pipe is empty or has more than one part")
		}
		if len(utf16.Encode([]rune(path))) > maxPipeUnits {
			return bad("the name of the pipe is longer than 256 characters")
		}
		return nil
	}
	if !strings.HasPrefix(path, "/") {
		return bad("a local address is an absolute path")
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == ".." {
			return bad("a local address has no .. in it")
		}
	}
	// The size of sun_path, which ends with a NUL.
	limit := 108
	switch system {
	case "darwin", "ios", "freebsd", "openbsd", "netbsd", "dragonfly":
		limit = 104
	}
	if len(path) >= limit {
		return bad("the socket path has " + strconv.Itoa(len(path)) + " bytes, the system takes " + strconv.Itoa(limit-1))
	}
	return nil
}

func bad(detail string) error { return fault.New(fault.Local, fault.CodeInput, "address", detail) }
