//go:build !windows

package livetest

import (
	"os"
	"os/exec"
)

func giveConsole(*exec.Cmd) {}

func interrupt(server *os.Process) error { return server.Signal(os.Interrupt) }

// Helper does nothing here. On Windows it is a part of Server.Interrupt.
func Helper() {}
