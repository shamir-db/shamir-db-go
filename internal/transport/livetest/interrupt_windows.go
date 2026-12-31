package livetest

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// On Windows the server hears only Ctrl+C, and that goes to every program of a console. A
// process group of its own does not help: it hears only Ctrl+Break, which the server does not.
// So the server gets a console without a window for itself alone, and a helper without any
// console enters it and presses the keys there. The helper is this very program, started once
// more; see Helper.

// Creation flags of CreateProcess.
const (
	createNoWindow  = 0x08000000
	detachedProcess = 0x00000008
)

// helperVariable has the number of the process that a helper presses Ctrl+C for.
const helperVariable = "SHAMIR_LIVE_CTRL_C"

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	attachConsole            = kernel32.NewProc("AttachConsole")
	setConsoleCtrlHandler    = kernel32.NewProc("SetConsoleCtrlHandler")
	generateConsoleCtrlEvent = kernel32.NewProc("GenerateConsoleCtrlEvent")
)

func giveConsole(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	// A process inherits that its parent does not listen to Ctrl+C. This one listens again.
	_, _, _ = setConsoleCtrlHandler.Call(0, 0)
}

func interrupt(server *os.Process) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	helper := exec.Command(program)
	helper.Env = append(os.Environ(), helperVariable+"="+strconv.Itoa(server.Pid))
	helper.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess}
	if printed, err := helper.CombinedOutput(); err != nil {
		return fmt.Errorf("Ctrl+C for the server: %w: %s", err, printed)
	}
	return nil
}

// Helper does the work of a helper process and ends it, when this process is one. A TestMain
// whose tests use Server.Interrupt calls it before anything else.
func Helper() {
	asked := os.Getenv(helperVariable)
	if asked == "" {
		return
	}
	pid, err := strconv.ParseUint(asked, 10, 32)
	if err == nil {
		err = pressCtrlC(uint32(pid))
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func pressCtrlC(pid uint32) error {
	const ctrlC, everybodyHere = 0, 0
	for _, step := range []struct {
		what string
		call *syscall.LazyProc
		args []uintptr
	}{
		{"AttachConsole", attachConsole, []uintptr{uintptr(pid)}},
		// This process does not listen itself.
		{"SetConsoleCtrlHandler", setConsoleCtrlHandler, []uintptr{0, 1}},
		{"GenerateConsoleCtrlEvent", generateConsoleCtrlEvent, []uintptr{ctrlC, everybodyHere}},
	} {
		if done, _, err := step.call.Call(step.args...); done == 0 {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return nil
}
