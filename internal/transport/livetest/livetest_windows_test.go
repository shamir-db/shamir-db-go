package livetest

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Whoever ends the tests in the middle ends their server too. This program is started once more
// in the place of the tests, and by that a second time in the place of the server.
func TestServerEndsWithItsTests(t *testing.T) {
	const variable = "SHAMIR_LIVE_IN_THE_PLACE_OF"
	again := func(as string) (*exec.Cmd, *bufio.Reader) {
		command := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		command.Env = append(os.Environ(), variable+"="+as)
		printed, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		return command, bufio.NewReader(printed)
	}
	// long is more than this test needs, so nothing stays for ever when it fails.
	const long = 2 * Patience
	switch os.Getenv(variable) {
	case "the tests":
		server, printed := again("the server")
		giveConsole(server)
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		if err := bind(server.Process); err != nil {
			t.Fatal(err)
		}
		// Not before it belongs to this process.
		address, err := printed.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		fmt.Print(address)
		time.Sleep(long)
		return
	case "the server":
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(listener.Addr())
		time.Sleep(long)
		return
	}

	tests, printed := again("the tests")
	if err := tests.Start(); err != nil {
		t.Fatal(err)
	}
	// Without an address in time their end is that of the reading, too.
	defer time.AfterFunc(Patience, func() { _ = tests.Process.Kill() }).Stop()
	address, err := printed.ReadString('\n')
	if killed := tests.Process.Kill(); err != nil || killed != nil {
		t.Fatalf("the tests have printed %q: %v, %v", address, err, killed)
	}
	_ = tests.Wait()
	address = strings.TrimSpace(address)
	if _, _, err := net.SplitHostPort(address); err != nil {
		t.Fatalf("the server has printed %q", address)
	}
	for end := time.Now().Add(Patience); ; time.Sleep(10 * time.Millisecond) {
		free, err := net.Listen("tcp", address)
		if err == nil {
			_ = free.Close()
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the server is left behind at %s: %v", address, err)
		}
	}
}
