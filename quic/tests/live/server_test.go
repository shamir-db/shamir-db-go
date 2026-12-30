// Package live_test runs the client over QUIC against a real shamir-server, as tests/live of
// the main module does over the other transports. SHAMIR_SERVER_BIN names the program; without
// it the tests are skipped, and with SHAMIR_LIVE_REQUIRED set they fail instead.
package live_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

const (
	programVariable  = "SHAMIR_SERVER_BIN"
	requiredVariable = "SHAMIR_LIVE_REQUIRED"

	superuser     = "admin"
	adminPassword = "correct horse battery staple"
)

// patience bounds the start of the server and every wait of a test.
const patience = time.Minute

// configuration has the two listeners of QUIC: the one for programs, and the one for browsers,
// which speaks another protocol. The rate of logins is raised: all tests come from one network,
// in the first minute.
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

// server is a server in a directory of its own. Mostly it is the one of all tests.
type server struct {
	dir     string
	command *exec.Cmd
	log     logBook
	exited  chan struct{}
	// native is the listener for programs, browser the one for browsers.
	native, browser address.Endpoint
}

var started struct {
	once   sync.Once
	server *server
	err    error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if started.server != nil {
		started.server.stop()
	}
	os.Exit(code)
}

// program is the server program, or the end of the test.
func program(t *testing.T) string {
	t.Helper()
	path := os.Getenv(programVariable)
	if path == "" {
		if os.Getenv(requiredVariable) != "" {
			t.Fatalf("%s names no server program, and %s forbids to skip", programVariable, requiredVariable)
		}
		t.Skipf("no live test: %s names no server program", programVariable)
	}
	return path
}

// theServer starts the server for the first test that needs it.
func theServer(t *testing.T) *server {
	t.Helper()
	path := program(t)
	started.once.Do(func() { started.server, started.err = start(path) })
	if started.err != nil {
		t.Fatal(started.err)
	}
	showLog(t, started.server)
	return started.server
}

// startOwn starts a server for this test alone.
func startOwn(t *testing.T) *server {
	t.Helper()
	own, err := start(program(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(own.stop)
	showLog(t, own)
	return own
}

func showLog(t *testing.T, s *server) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the server:\n%s", s.log.tail())
		}
	})
}

func start(program string) (*server, error) {
	dir, err := os.MkdirTemp("", "shamir-go-quic")
	if err != nil {
		return nil, err
	}
	config := filepath.Join(dir, "server.ktav")
	if err := os.WriteFile(config, fmt.Appendf(nil, configuration, filepath.ToSlash(dir)), 0o600); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	s := &server{dir: dir, exited: make(chan struct{})}
	s.log.changed = make(chan struct{}, 1)
	s.command = exec.Command(program, "--config", config, "--bootstrap-password-stdin")
	s.command.Stdin = strings.NewReader(adminPassword + "\n")
	s.command.Stdout, s.command.Stderr = &s.log, &s.log
	s.command.WaitDelay = 5 * time.Second
	if err := s.command.Start(); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	go func() {
		defer close(s.exited)
		_ = s.command.Wait()
	}()
	if err := s.listens(); err != nil {
		s.stop()
		return nil, fmt.Errorf("%w; its log:\n%s", err, s.log.tail())
	}
	return s, nil
}

// listens waits until both listeners are open.
func (s *server) listens() (err error) {
	limit := time.After(patience)
	for {
		if s.native, err = s.log.listener("TlsExporter"); err != nil {
			return err
		}
		if s.browser, err = s.log.listener("TlsNoExport"); err != nil {
			return err
		}
		if s.native.Kind() != 0 && s.browser.Kind() != 0 {
			return nil
		}
		select {
		case <-s.log.changed:
		case <-s.exited:
			return errors.New("the server has ended")
		case <-limit:
			return fmt.Errorf("the server did not open its listeners in %v", patience)
		}
	}
}

// stop ends the program, which is a child of this process, and leaves nothing of it.
func (s *server) stop() {
	_ = s.command.Process.Kill()
	<-s.exited
	_ = os.RemoveAll(s.dir)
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
	bound   = regexp.MustCompile(`local_addr=\S*:(\d+)`)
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

// listener finds the listener of a profile, or none as long as it is not open.
func (l *logBook) listener(profile string) (address.Endpoint, error) {
	for _, line := range l.lines() {
		port := bound.FindStringSubmatch(line)
		if port == nil || !strings.Contains(line, "listener bound") || !strings.Contains(line, "kind=Quic") || !strings.Contains(line, profile) {
			continue
		}
		number, err := strconv.ParseUint(port[1], 10, 16)
		if err != nil {
			return address.Endpoint{}, err
		}
		return address.New(address.QUIC, "127.0.0.1", uint16(number))
	}
	return address.Endpoint{}, nil
}
