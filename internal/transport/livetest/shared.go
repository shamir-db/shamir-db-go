package livetest

import (
	"os"
	"sync"
	"testing"
)

// shared is the server of all tests of a package.
var shared struct {
	once   sync.Once
	server *Server
	err    error
}

// Main is the TestMain of a package of live tests. It ends the server of Shared.
func Main(m *testing.M) {
	Helper()
	code := m.Run()
	if shared.server != nil {
		shared.server.Stop()
	}
	os.Exit(code)
}

// programFor is the server program, or the end of a test that has none.
func programFor(t *testing.T) string {
	t.Helper()
	program, err := Program()
	if err != nil {
		t.Fatal(err)
	}
	if program == "" {
		t.Skipf("no live test: %s", Missing)
	}
	return program
}

// Shared is the server of all tests of the package, which the first test that needs it starts.
// When a test fails, the end of the server's log is shown with it.
func Shared(t *testing.T, config Config) *Server {
	t.Helper()
	program := programFor(t)
	shared.once.Do(func() { shared.server, shared.err = Start(program, config) })
	if shared.err != nil {
		t.Fatal(shared.err)
	}
	ShowLog(t, shared.server)
	return shared.server
}

// Own starts a server for this test alone, which may stop it.
func Own(t *testing.T, config Config) *Server {
	t.Helper()
	own, err := Start(programFor(t), config)
	if err != nil {
		t.Fatal(err)
	}
	ShowLog(t, own)
	t.Cleanup(own.Stop)
	return own
}

// ShowLog shows the end of the present log when the test fails. A server that was started again
// has another one.
func ShowLog(t *testing.T, s *Server) {
	log := s.Log()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the server:\n%s", log.Tail())
		}
	})
}
