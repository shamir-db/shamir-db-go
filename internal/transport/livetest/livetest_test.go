package livetest

import (
	"runtime"
	"strings"
	"testing"
)

// SHAMIR_LIVE_REQUIRED turns "there is nothing to test" into a failure.
func TestProgram(t *testing.T) {
	for _, c := range []struct {
		program, required string
		fails             bool
	}{
		{"", "", false},
		{"", "1", true},
		{"/opt/shamir-server", "", false},
		{"/opt/shamir-server", "1", false},
	} {
		t.Setenv(programVariable, c.program)
		t.Setenv(requiredVariable, c.required)
		if program, err := Program(); program != c.program || err != nil != c.fails {
			t.Errorf("%q, required %q: got %q, %v", c.program, c.required, program, err)
		}
	}
}

// What the server prints when it starts, as far as it is read here.
func TestLog(t *testing.T) {
	local := "/tmp/shamir-go1/s.sock"
	if runtime.GOOS == "windows" {
		local = `\\.\pipe\shamir-go1`
	}
	pin := strings.Repeat("0a", 32)
	log := &Log{changed: make(chan struct{}, 1)}
	for _, line := range []string{
		"\x1b[2m2026-12-31T00:00:00Z\x1b[0m \x1b[32m INFO\x1b[0m launch: server Ed25519 identity SHA-256 pin \x1b[3mpin\x1b[0m\x1b[2m=\x1b[0m" + pin,
		"INFO listener bound local_addr=127.0.0.1:4711 kind=Tcp profile=Some(TlsExporter)",
		"INFO listener bound local_addr=127.0.0.1:4712 kind=Tcp profile=Some(Plain)",
		"INFO listener bound local_addr=127.0.0.1:4713 kind=Ws profile=Some(TlsExporter)",
		"INFO listener bound path=" + local + " kind=Unix profile=Some(Plain)",
	} {
		if _, err := log.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := log.Write([]byte("a line that is not whole yet")); err != nil {
		t.Fatal(err)
	}

	if got := log.pin(); got != pin {
		t.Errorf("the pin is %q", got)
	}
	if !log.Has("identity SHA-256 pin pin="+pin) || log.Has("not whole") {
		t.Errorf("the lines are %q", log.Lines())
	}
	endpoints, err := log.endpoints(local)
	if err != nil {
		t.Fatal(err)
	}
	for name, port := range map[string]string{"tls": "4711", "plain": "4712", "websocket": "4713"} {
		if got := endpoints[name].DialAddress(); got != "127.0.0.1:"+port {
			t.Errorf("%s is at %q", name, got)
		}
	}
	if got := endpoints["local"].Path(); got != local {
		t.Errorf("the local address is %q", got)
	}
}
