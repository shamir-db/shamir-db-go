package livetest

import (
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

// Log collects what a server prints.
type Log struct {
	// changed has room for one word that there is more.
	changed chan struct{}
	mu      sync.Mutex
	text    strings.Builder
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case l.changed <- struct{}{}:
	default:
	}
	return l.text.Write(p)
}

var (
	colours = regexp.MustCompile("\x1b\\[[0-9;]*m")
	port    = regexp.MustCompile(`local_addr=\S*:(\d+)`)
	kind    = regexp.MustCompile(`kind=(\w+)`)
	profile = regexp.MustCompile(`profile=(?:Some\()?(\w+)`)
	pinned  = regexp.MustCompile(`SHA-256 pin .*\bpin=([0-9a-f]{64})\b`)
)

// Lines are the whole lines so far, without colours.
func (l *Log) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := strings.Split(colours.ReplaceAllString(l.text.String(), ""), "\n")
	return lines[:len(lines)-1]
}

// Tail is the end of the log, for a test that has failed.
func (l *Log) Tail() string {
	lines := l.Lines()
	return strings.Join(lines[max(0, len(lines)-80):], "\n")
}

// Has reports whether a line has this text.
func (l *Log) Has(text string) bool {
	for _, line := range l.Lines() {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

func (l *Log) pin() string {
	for _, line := range l.Lines() {
		if found := pinned.FindStringSubmatch(line); found != nil {
			return found[1]
		}
	}
	return ""
}

// endpoints finds the listeners that are open, by the names of their transports.
func (l *Log) endpoints(local string) (map[string]address.Endpoint, error) {
	found := map[string]address.Endpoint{}
	for _, line := range l.Lines() {
		if !strings.Contains(line, "listener bound") {
			continue
		}
		if strings.Contains(line, local) {
			endpoint, err := address.NewLocal(local)
			if err != nil {
				return nil, err
			}
			found["local"] = endpoint
			continue
		}
		bound, of, with := port.FindStringSubmatch(line), kind.FindStringSubmatch(line), profile.FindStringSubmatch(line)
		if bound == nil || of == nil || with == nil {
			continue
		}
		name, way := "", address.Kind(0)
		switch of[1] + " " + with[1] {
		case "Tcp TlsExporter":
			name, way = "tls", address.TLS
		case "Tcp Plain":
			name, way = "plain", address.Plain
		case "Ws TlsExporter":
			name, way = "websocket", address.WebSocket
		case "Quic TlsExporter":
			name, way = "quic", address.QUIC
		case "Quic TlsNoExport":
			name, way = "browser", address.QUIC
		default:
			continue
		}
		number, err := strconv.ParseUint(bound[1], 10, 16)
		if err != nil {
			return nil, err
		}
		if found[name], err = address.New(way, "127.0.0.1", uint16(number)); err != nil {
			return nil, err
		}
	}
	return found, nil
}
