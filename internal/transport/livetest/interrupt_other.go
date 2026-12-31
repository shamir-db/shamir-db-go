//go:build !windows

package livetest

import (
	"os"
	"os/exec"
)

func giveConsole(*exec.Cmd) {}

// bind has nothing to do: the server is in the console of its tests and hears the Ctrl+C that
// ends them.
func bind(*os.Process) error { return nil }

func interrupt(server *os.Process) error { return server.Signal(os.Interrupt) }

func help() {}
