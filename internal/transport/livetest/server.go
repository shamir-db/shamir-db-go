// Package livetest runs the real server program for the tests that need it: those of
// tests/live and the examples of the guide.
package livetest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/transport/address"
)

const (
	programVariable  = "SHAMIR_SERVER_BIN"
	requiredVariable = "SHAMIR_LIVE_REQUIRED"
)

// Program is the server program that SHAMIR_SERVER_BIN names. It is empty when there is none
// and the tests that need it may be skipped, which SHAMIR_LIVE_REQUIRED makes an error.
func Program() (string, error) {
	program := os.Getenv(programVariable)
	if program == "" && os.Getenv(requiredVariable) != "" {
		return "", fmt.Errorf("%s names no server program, and %s forbids to go without", programVariable, requiredVariable)
	}
	return program, nil
}

// Missing says why a test is skipped.
const Missing = programVariable + " names no server program"

// Superuser is the first administrator of every server, and Password his password in the
// Standard configuration.
const (
	Superuser = "admin"
	Password  = "correct horse battery staple"
)

// Config is how a server is set up.
type Config struct {
	// Text makes the configuration. dir is the directory of the server, with slashes, and
	// local a local address that no other server has.
	Text func(dir, local string) string
	// Listeners is how many listeners the configuration has.
	Listeners int
	// Password is that of the first administrator.
	Password string
}

// Standard has the four listeners that a native client can use. Exporting is the same with a
// directory for exports.
var (
	Standard  = Config{Text: fourListeners("## It makes no exports."), Listeners: 4, Password: Password}
	Exporting = Config{Text: fourListeners("export_root: DIR/exports"), Listeners: 4, Password: Password}
)

// fourListeners makes a configuration. exports is a line about them, where DIR is the
// directory of the server. The rate of logins is raised: all tests come from one network, in
// the first minute.
func fourListeners(exports string) func(dir, local string) string {
	return func(dir, local string) string {
		return fmt.Sprintf(configuration, dir, local, strings.Replace(exports, "DIR", dir, 1))
	}
}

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
    %[3]s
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

// Patience bounds the start of a server.
const Patience = time.Minute

// Server is a server in a directory of its own.
type Server struct {
	// Dir has everything of the server. Stop removes it.
	Dir string

	program string
	config  Config
	// local is the address that stays when the server is started again.
	local string

	// The rest belongs to the last start.
	command   *exec.Cmd
	log       *Log
	exited    chan struct{}
	endpoints map[string]address.Endpoint
}

// Start starts the program with a new directory. Stop ends it.
func Start(program string, config Config) (*Server, error) {
	dir, err := os.MkdirTemp("", "shamir-go")
	if err != nil {
		return nil, err
	}
	local := filepath.Join(dir, "s.sock")
	if runtime.GOOS == "windows" {
		local = `\\.\pipe\` + filepath.Base(dir)
	}
	s := &Server{Dir: dir, program: program, config: config, local: local}
	text := config.Text(filepath.ToSlash(dir), local)
	if err = os.WriteFile(filepath.Join(dir, configName), []byte(text), 0o600); err == nil {
		err = s.Run()
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return s, nil
}

// Run starts the program in the directory of the server once more when it has ended. The ports
// are others then. The password is that of the first start; later ones find the account.
func (s *Server) Run() (err error) {
	command := exec.Command(s.program, "--config", filepath.Join(s.Dir, configName), "--bootstrap-password-stdin")
	log, exited := &Log{changed: make(chan struct{}, 1)}, make(chan struct{})
	command.Stdin = strings.NewReader(s.config.Password + "\n")
	command.Stdout, command.Stderr = log, log
	command.WaitDelay = 5 * time.Second
	giveConsole(command)
	if err := command.Start(); err != nil {
		return err
	}
	go func() {
		defer close(exited)
		_ = command.Wait()
	}()
	s.command, s.log, s.exited = command, log, exited
	limit := time.After(Patience)
	for {
		if s.endpoints, err = log.endpoints(s.local); err != nil || len(s.endpoints) == s.config.Listeners {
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
		_ = s.Kill()
		<-exited
		return fmt.Errorf("%w; its log:\n%s", err, log.Tail())
	}
	return nil
}

// Endpoints are the listeners by the names of their transports: tls, plain, websocket, local.
func (s *Server) Endpoints() map[string]address.Endpoint { return s.endpoints }

// Pin is the pin of the server as its log has it, or empty when it is not there.
func (s *Server) Pin() string { return s.log.pin() }

// Log is what the program has printed since its last start.
func (s *Server) Log() *Log { return s.log }

// Exited is closed when the program has ended. Then ExitCode tells how.
func (s *Server) Exited() <-chan struct{} { return s.exited }

// ExitCode is what the program has ended with.
func (s *Server) ExitCode() int { return s.command.ProcessState.ExitCode() }

// Kill ends the program, which is a child of this process, at once.
func (s *Server) Kill() error { return s.command.Process.Kill() }

// Interrupt asks the program to stop in order, as Ctrl+C does.
func (s *Server) Interrupt() error { return interrupt(s.command.Process) }

// Stop ends the server and leaves nothing of it.
func (s *Server) Stop() {
	_ = s.Kill()
	<-s.exited
	_ = os.RemoveAll(s.Dir)
}
