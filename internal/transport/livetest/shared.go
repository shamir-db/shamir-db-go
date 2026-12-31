package livetest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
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

// silent is how a test passes without a check.
var silent = regexp.MustCompile(`\b(t\.Logf?\(|runtime\.GOOS)`)

// NoneWithoutServer is a test of its own in each package of live tests, and the only one there
// that needs no server.
//
// Without a server no test of the package passes: it is skipped, or fails where
// SHAMIR_LIVE_REQUIRED is set. That is asked of all of them here, so of each new one too. The CI
// job sets the variable, and wants every name that the sources have among those that passed.
//
// A test that finds that it can not run on this system, says so and returns has passed too. So
// none of them says anything but an error, and none asks for the system.
func NoneWithoutServer(t *testing.T) {
	t.Helper()
	sources, err := filepath.Glob("*_test.go")
	if err != nil || len(sources) == 0 {
		t.Fatalf("the sources are %q, %v", sources, err)
	}
	for _, source := range sources {
		text, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if found := silent.Find(text); found != nil {
			t.Errorf("%s has %q: a test that does not check what it promises has to fail", source, found)
		}
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	without := func(required string, arguments ...string) string {
		command := exec.Command(program, arguments...)
		command.Env = append(os.Environ(), programVariable+"=", requiredVariable+"="+required)
		// It ends with an error when tests fail.
		printed, _ := command.CombinedOutput()
		return string(printed)
	}
	var tests []string
	for line := range strings.Lines(without("", "-test.list=^Test")) {
		if name := strings.TrimSpace(line); strings.HasPrefix(name, "Test") && name != t.Name() {
			tests = append(tests, name)
		}
	}
	if len(tests) == 0 {
		t.Fatal("no test was found")
	}
	for required, want := range map[string]string{"": "SKIP", "1": "FAIL"} {
		printed := without(required, "-test.v", "-test.skip=^"+t.Name()+"$")
		for _, test := range tests {
			if !strings.Contains(printed, "--- "+want+": "+test+" (") {
				t.Errorf("%s: without a server and with %s=%q there is no %s of it", test, requiredVariable, required, want)
			}
		}
	}
}
