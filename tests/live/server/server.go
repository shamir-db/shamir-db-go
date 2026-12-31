// Package server starts a real shamir-server for the live tests of both modules.
// SHAMIR_SERVER_BIN names the program; without it the tests are skipped, and with
// SHAMIR_LIVE_REQUIRED set they fail instead.
package server

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

const (
	programVariable  = "SHAMIR_SERVER_BIN"
	requiredVariable = "SHAMIR_LIVE_REQUIRED"
)

// The account that every server has.
const (
	Superuser = "admin"
	Password  = "correct horse battery staple"
)

// Server is a server in a directory of its own. Mostly it is the one of all tests.
type Server struct {
	Dir     string
	program string
	// local is the address that stays when the server is started again.
	local string

	// The rest belongs to the last start. Exited is closed when the program has ended.
	Exited  chan struct{}
	command *exec.Cmd
	log     *logBook
	listeners
}

// listeners are those that a native client can use, and one for browsers.
type listeners struct {
	// Endpoints are those of the main module, by the names of their transports.
	Endpoints map[string]address.Endpoint
	// QUIC is for the module quic. Browser is QUIC too, and speaks another protocol over it.
	QUIC, Browser address.Endpoint
}

func (l listeners) areOpen() bool {
	return len(l.Endpoints) == 4 && l.QUIC.Kind() != 0 && l.Browser.Kind() != 0
}

var started struct {
	once   sync.Once
	server *Server
	err    error
}

// Main runs the tests of a package, and ends the server of all tests after them.
func Main(m *testing.M) int {
	code := m.Run()
	if started.server != nil {
		started.server.stop()
	}
	return code
}

// path is the server program, or the end of the test.
func path(t *testing.T) string {
	t.Helper()
	program := os.Getenv(programVariable)
	if program == "" {
		if os.Getenv(requiredVariable) != "" {
			t.Fatalf("%s names no server program, and %s forbids to skip", programVariable, requiredVariable)
		}
		t.Skipf("no live test: %s names no server program", programVariable)
	}
	return program
}

// Shared is the server of all tests, which starts for the first one that needs it.
func Shared(t *testing.T) *Server {
	t.Helper()
	program := path(t)
	started.once.Do(func() { started.server, started.err = start(program) })
	if started.err != nil {
		t.Fatal(started.err)
	}
	started.server.ShowLog(t)
	return started.server
}

// Own starts a server for this test alone.
func Own(t *testing.T) *Server {
	t.Helper()
	own, err := start(path(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(own.stop)
	own.ShowLog(t)
	return own
}

// ShowLog shows the end of the present log when the test fails.
func (s *Server) ShowLog(t *testing.T) {
	log := s.log
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the server:\n%s", log.tail())
		}
	})
}

// configuration has all listeners that a native client can use, and the one of QUIC for
// browsers. The rate of logins is raised: all tests come from one network, in the first
// minute.
const configuration = `data_dir: %[1]s/data

logging: {
    level: info
    slow_query_threshold_ms: 0
}

kdf_defaults: {
    memory_kb: 19456
    time: 2
    parallelism: 1
    argon2_version: 19
}

argon2_concurrent_max: 4

listeners: [
    {
        kind: tcp
        addr: 127.0.0.1:0
        profile: tls_exporter
    }
    {
        kind: tcp
        addr: 127.0.0.1:0
        profile: plain
    }
    {
        kind: ws
        addr: 127.0.0.1:0
        path: /shamir/v1
        profile: tls_exporter
    }
    {
        kind: unix
        addr: %[2]s
        profile: plain
    }
    {
        kind: quic
        addr: 127.0.0.1:0
        profile: tls_exporter
    }
    {
        kind: quic
        addr: 127.0.0.1:0
        profile: tls_no_export
        browser_origin_allowlist: [
            https://app.example.com
        ]
    }
]

tls: {
    cert_path: %[1]s/cert.pem
    key_path:  %[1]s/key.pem
}

security: {
    connection: {
        auth_init_timeout_ms: 10000
        max_active_connections: 100
    }
    auth_init_rate_per_second: 1000
}

audit: {
    max_file_size_mb: 0
    retention_days: 0
}

observability: {
    addr: 127.0.0.1:0
}
`

const configName = "server.ktav"

// Patience bounds the start of the server and every wait of a test.
const Patience = time.Minute

func start(program string) (*Server, error) {
	dir, err := os.MkdirTemp("", "shamir-go")
	if err != nil {
		return nil, err
	}
	local := filepath.Join(dir, "s.sock")
	if runtime.GOOS == "windows" {
		local = `\\.\pipe\` + filepath.Base(dir)
	}
	config := filepath.Join(dir, configName)
	if err := os.WriteFile(config, fmt.Appendf(nil, configuration, filepath.ToSlash(dir), local), 0o600); err != nil {
		return nil, err
	}
	s := &Server{program: program, Dir: dir, local: local}
	if err := s.Run(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return s, nil
}

// Run starts the program in the directory of the server, also once more when it has ended. The
// password is that of the first start; later ones find the account.
func (s *Server) Run() (err error) {
	command := exec.Command(s.program, "--config", filepath.Join(s.Dir, configName), "--bootstrap-password-stdin")
	log, exited := &logBook{changed: make(chan struct{}, 1)}, make(chan struct{})
	command.Stdin = strings.NewReader(Password + "\n")
	command.Stdout, command.Stderr = log, log
	command.WaitDelay = 5 * time.Second
	if err := command.Start(); err != nil {
		return err
	}
	go func() {
		defer close(exited)
		_ = command.Wait()
	}()
	s.command, s.log, s.Exited = command, log, exited
	limit := time.After(Patience)
	for {
		if s.listeners, err = log.listeners(s.local); err != nil || s.areOpen() {
			break
		}
		select {
		case <-log.changed:
			continue
		case <-exited:
			err = errors.New("the server has ended")
		case <-limit:
			err = fmt.Errorf("the server did not open its listeners in %v", Patience)
		}
		break
	}
	if err != nil {
		s.end()
		return fmt.Errorf("%w; its log:\n%s", err, log.tail())
	}
	return nil
}

// Kill ends the program, which is a child of this process, in the middle of its work.
func (s *Server) Kill() error { return s.command.Process.Kill() }

// CanInterrupt says whether Interrupt works here. On Windows the server hears only Ctrl+C,
// which would go to every program of this console, the tests too.
const CanInterrupt = runtime.GOOS != "windows"

// Interrupt tells the program to stop in its own way.
func (s *Server) Interrupt() error { return s.command.Process.Signal(os.Interrupt) }

func (s *Server) end() {
	_ = s.Kill()
	<-s.Exited
}

// stop ends the server and leaves nothing of it.
func (s *Server) stop() {
	s.end()
	_ = os.RemoveAll(s.Dir)
}

// logBook collects what the server prints.
type logBook struct {
	// changed has room for one word that there is more.
	changed chan struct{}
	mu      sync.Mutex
	text    strings.Builder
}

func (l *logBook) Write(p []byte) (int, error) {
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
)

// lines are the whole lines so far, without colours.
func (l *logBook) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := strings.Split(colours.ReplaceAllString(l.text.String(), ""), "\n")
	return lines[:len(lines)-1]
}

func (l *logBook) tail() string {
	lines := l.lines()
	return strings.Join(lines[max(0, len(lines)-80):], "\n")
}

// listeners finds those that are open.
func (l *logBook) listeners(local string) (found listeners, err error) {
	found.Endpoints = map[string]address.Endpoint{}
	for _, line := range l.lines() {
		if !strings.Contains(line, "listener bound") {
			continue
		}
		if strings.Contains(line, local) {
			if found.Endpoints["local"], err = address.NewLocal(local); err != nil {
				return found, err
			}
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
		case "Quic TlsExporter", "Quic TlsNoExport":
			way = address.QUIC
		default:
			continue
		}
		number, err := strconv.ParseUint(bound[1], 10, 16)
		if err != nil {
			return found, err
		}
		endpoint, err := address.New(way, "127.0.0.1", uint16(number))
		if err != nil {
			return found, err
		}
		switch {
		case way != address.QUIC:
			found.Endpoints[name] = endpoint
		case with[1] == "TlsExporter":
			found.QUIC = endpoint
		default:
			found.Browser = endpoint
		}
	}
	return found, nil
}

// Relay passes bytes to the server and back until it is cut. The one for QUIC is in the
// tests of its module.
type Relay struct {
	Endpoint address.Endpoint
	listener net.Listener
	work     sync.WaitGroup

	mu   sync.Mutex
	open []net.Conn
}

// NewRelay starts one that ends with the test.
func NewRelay(t *testing.T, to address.Endpoint) *Relay {
	t.Helper()
	r := &Relay{}
	var err error
	dial := func() (net.Conn, error) { return net.Dial("tcp", to.DialAddress()) }
	if to.Kind() == address.Local {
		path := ""
		r.listener, path = peer.ListenLocal(t)
		r.Endpoint, err = address.NewLocal(path)
		dial = func() (net.Conn, error) { return peer.DialLocal(to.Path()) }
	} else if r.listener, err = net.Listen("tcp", "127.0.0.1:0"); err == nil {
		r.Endpoint, err = address.New(to.Kind(), "127.0.0.1", uint16(r.listener.Addr().(*net.TCPAddr).Port))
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
			r.mu.Unlock()
			for _, way := range [][2]net.Conn{{client, server}, {server, client}} {
				r.work.Go(func() {
					_, _ = io.Copy(way[0], way[1])
					_ = way[0].Close()
				})
			}
		}
	})
	t.Cleanup(func() {
		_ = r.listener.Close()
		r.Cut()
		r.work.Wait()
	})
	return r
}

// Cut closes every connection.
func (r *Relay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.open {
		_ = conn.Close()
	}
	r.open = nil
}
