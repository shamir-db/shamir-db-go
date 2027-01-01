// Package livetest runs the real server program for the tests that need it: those of
// tests/live in both modules, and the examples of the guide.
package livetest

import (
	"errors"
	"fmt"
	"io"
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
	// LogFile is where a configured file logger writes. Run reads it to discover listeners when
	// logging.file replaces stdout.
	LogFile func(dir string) string
}

// Standard has the four listeners that the main module can use. Exporting is the same with a
// directory for exports, and QUIC with two more listeners for the module quic.
var (
	Standard  = Config{Text: with(native, "## It makes no exports."), Listeners: 4, Password: Password}
	Exporting = Config{Text: with(native, "export_root: DIR/exports"), Listeners: 4, Password: Password}
	QUIC      = Config{Text: with(native+overQUIC, "## It makes no exports."), Listeners: 6, Password: Password}
)

// with makes a configuration with these listeners. exports is a line about them. DIR stands for
// the directory of the server and LOCAL for its local address. The rate of logins is raised: all
// tests come from one network, in the first minute.
func with(listeners, exports string) func(dir, local string) string {
	return func(dir, local string) string {
		text := fmt.Sprintf(configuration, listeners, exports)
		return strings.NewReplacer("DIR", dir, "LOCAL", local).Replace(text)
	}
}

// native are the listeners that the main module can use.
const native = `    {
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
        addr: LOCAL
        profile: plain
    }
`

// overQUIC are the one for native clients and the one for browsers, which speaks another protocol.
const overQUIC = `    {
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
`

const configuration = `data_dir: DIR/data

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
%s]

tls: {
    cert_path: DIR/cert.pem
    key_path:  DIR/key.pem
}

security: {
    connection: {
        auth_init_timeout_ms: 10000
        max_active_connections: 100
    }
    auth_init_rate_per_second: 1000
    %s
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

// Patience bounds the end of a server, and at its start the time without a new line in its log.
const Patience = time.Minute

// startLimit bounds a whole start. On a slow disk the first one takes more than Patience, step by
// step: storage 21 s and system tables 37 s on a Windows machine of the CI.
const startLimit = 4 * Patience

// Server is a server in a directory of its own.
type Server struct {
	// Dir has everything of the server. Stop removes it.
	Dir string

	program string
	config  Config
	// local is the address that stays when the server is started again.
	local   string
	logFile string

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
	logFile := ""
	if config.LogFile != nil {
		logFile = config.LogFile(dir)
	}
	s := &Server{Dir: dir, program: program, config: config, local: local, logFile: logFile}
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
// are others then. Only the first start gets the password; later ones find the account.
func (s *Server) Run() (err error) {
	var logOffset int64
	if s.logFile != "" {
		info, statErr := os.Stat(s.logFile)
		if statErr == nil {
			logOffset = info.Size()
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
	}
	command := exec.Command(s.program, "--config", filepath.Join(s.Dir, configName))
	log, exited := &Log{changed: make(chan struct{}, 1)}, make(chan struct{})
	if s.command == nil {
		command.Args = append(command.Args, "--bootstrap-password-stdin")
		command.Stdin = strings.NewReader(s.config.Password + "\n")
	}
	command.Stdout, command.Stderr = log, log
	command.WaitDelay = 5 * time.Second
	giveConsole(command)
	if err := command.Start(); err != nil {
		return err
	}
	// Before Wait, which gives the process up.
	err = bind(command.Process)
	go func() {
		defer close(exited)
		_ = command.Wait()
	}()
	s.command, s.log, s.exited = command, log, exited
	var fileUpdates <-chan time.Time
	if s.logFile != "" {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		fileUpdates = ticker.C
	}
	limit, silence := time.After(startLimit), time.NewTimer(Patience)
	defer silence.Stop()
	for err == nil {
		if s.logFile != "" {
			if err = log.readFile(s.logFile, &logOffset); err != nil {
				break
			}
		}
		if s.endpoints, err = log.endpoints(s.local); err != nil || len(s.endpoints) == s.config.Listeners {
			break
		}
		select {
		case <-log.changed:
			silence.Reset(Patience)
			continue
		case <-fileUpdates:
			continue
		case <-exited:
			err = errors.New("the server has ended")
		case <-silence.C:
			err = fmt.Errorf("the server did not open its listeners and its log has been silent for %v", Patience)
		case <-limit:
			err = fmt.Errorf("the server did not open its listeners in %v", startLimit)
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

// readFile appends bytes written by this run, leaving bytes from previous starts alone.
func (l *Log) readFile(path string, offset *int64) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < *offset {
		*offset = 0
	}
	if info.Size() == *offset {
		return nil
	}
	const chunkSize = 64 * 1024
	amount := min(info.Size()-*offset, chunkSize)
	buffer := make([]byte, amount)
	read, err := file.ReadAt(buffer, *offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	*offset += int64(read)
	if read > 0 {
		_, err = l.Write(buffer[:read])
	}
	return err
}

// Endpoints are the listeners by the names of their transports: tls, plain, websocket, local,
// and with the configuration QUIC also quic and browser.
func (s *Server) Endpoints() map[string]address.Endpoint { return s.endpoints }

// Pin is the pin of the server as its log has it, or empty when it is not there.
func (s *Server) Pin() string { return s.log.pin() }

// Log is what the program has printed since its last start.
func (s *Server) Log() *Log { return s.log }

// Exited is closed when the program has ended. Then ExitCode tells how.
func (s *Server) Exited() <-chan struct{} { return s.exited }

// WaitExit waits until the program has ended, for example after Interrupt.
func (s *Server) WaitExit() error {
	select {
	case <-s.exited:
		return nil
	case <-time.After(Patience):
		return fmt.Errorf("the server has not ended in %v", Patience)
	}
}

// ExitCode is what the program has ended with.
func (s *Server) ExitCode() int { return s.command.ProcessState.ExitCode() }

// Kill ends the program, which is a child of this process, at once.
func (s *Server) Kill() error { return s.command.Process.Kill() }

// Interrupt asks the program to stop in order, as Ctrl+C does. Main or Helper was called before.
func (s *Server) Interrupt() error {
	if !helps {
		return errors.New("the TestMain of this package calls neither livetest.Main nor livetest.Helper, so on Windows nobody can press Ctrl+C")
	}
	select {
	case <-s.exited:
		return errors.New("the server has ended already")
	default:
		return interrupt(s.command.Process)
	}
}

// helps: Helper was called.
var helps bool

// Helper stands at the beginning of a TestMain whose tests use Server.Interrupt; Main calls it.
// On Windows this program is started once more for that, as a helper: then Helper does its work
// and ends the process.
func Helper() {
	help()
	helps = true
}

// Stop ends the server and leaves nothing of it.
func (s *Server) Stop() {
	_ = s.Kill()
	<-s.exited
	_ = os.RemoveAll(s.Dir)
}
