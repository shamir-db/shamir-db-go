// Package live_test runs against a real shamir-server. SHAMIR_SERVER_BIN names the
// program; without it the tests are skipped, and with SHAMIR_LIVE_REQUIRED set
// they fail instead.
package live_test

import (
	"errors"
	"fmt"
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
)

const (
	programVariable  = "SHAMIR_SERVER_BIN"
	requiredVariable = "SHAMIR_LIVE_REQUIRED"

	admin         = "admin"
	adminPassword = "correct horse battery staple"
)

// server is the one server of all tests.
type server struct {
	command   *exec.Cmd
	dir       string
	log       *logBook
	exited    chan struct{}
	endpoints map[string]address.Endpoint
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

// theServer starts the server for the first test that needs it. When a test
// fails, the end of the server's log is shown with it.
func theServer(t *testing.T) *server {
	t.Helper()
	program := os.Getenv(programVariable)
	if program == "" {
		if os.Getenv(requiredVariable) != "" {
			t.Fatalf("%s names no server program, and %s forbids to skip", programVariable, requiredVariable)
		}
		t.Skipf("no live test: %s names no server program", programVariable)
	}
	started.once.Do(func() { started.server, started.err = start(program) })
	if started.err != nil {
		t.Fatal(started.err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the server:\n%s", started.server.log.tail())
		}
	})
	return started.server
}

// configuration has the four listeners a native client can use. The rate of
// logins is raised: all tests come from one network, in the first minute.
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

// patience bounds the start of the server and every wait of a test.
const patience = time.Minute

func start(program string) (*server, error) {
	dir, err := os.MkdirTemp("", "shamir-go")
	if err != nil {
		return nil, err
	}
	local := filepath.Join(dir, "s.sock")
	if runtime.GOOS == "windows" {
		local = `\\.\pipe\` + filepath.Base(dir)
	}
	config := filepath.Join(dir, "server.ktav")
	if err := os.WriteFile(config, fmt.Appendf(nil, configuration, filepath.ToSlash(dir), local), 0o600); err != nil {
		return nil, err
	}
	s := &server{
		dir: dir, log: &logBook{changed: make(chan struct{}, 1)}, exited: make(chan struct{}),
		command: exec.Command(program, "--config", config, "--bootstrap-password-stdin"),
	}
	s.command.Stdin = strings.NewReader(adminPassword + "\n")
	s.command.Stdout, s.command.Stderr = s.log, s.log
	s.command.WaitDelay = 5 * time.Second
	if err := s.command.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	go func() {
		defer close(s.exited)
		_ = s.command.Wait()
	}()
	limit := time.After(patience)
	for {
		if s.endpoints, err = s.log.endpoints(local); err != nil || len(s.endpoints) == 4 {
			break
		}
		select {
		case <-s.log.changed:
			continue
		case <-s.exited:
			err = errors.New("the server has ended")
		case <-limit:
			err = fmt.Errorf("the server did not open its listeners in %v", patience)
		}
		break
	}
	if err != nil {
		s.stop()
		return nil, fmt.Errorf("%w; its log:\n%s", err, s.log.tail())
	}
	return s, nil
}

// stop ends the server, which is a child of this process.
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

// endpoints finds the listeners that are open, by the names of their transports.
func (l *logBook) endpoints(local string) (map[string]address.Endpoint, error) {
	found := map[string]address.Endpoint{}
	for _, line := range l.lines() {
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
