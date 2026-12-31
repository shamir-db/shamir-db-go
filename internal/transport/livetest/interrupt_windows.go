package livetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"structs"
	"sync"
	"syscall"
	"unsafe"
)

// On Windows the server hears only Ctrl+C, and that goes to every program of a console. A
// process group of its own does not help: it hears only Ctrl+Break, which the server does not.
// So the server gets a console without a window for itself alone, and a helper without any
// console enters it and presses the keys there. The helper is this very program, started once
// more; see Helper.
//
// In a console of its own the server does not hear the Ctrl+C that ends its tests. So it is in a
// job of this process, which Windows ends with everything in it when this process ends.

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
	createJobObject          = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	assignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
)

func giveConsole(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	// A process inherits that its parent does not listen to Ctrl+C. This one listens again.
	_, _, _ = setConsoleCtrlHandler.Call(0, 0)
}

// jobLimits is JOBOBJECT_EXTENDED_LIMIT_INFORMATION of a 64-bit Windows.
type jobLimits struct {
	_ structs.HostLayout

	processTime, jobTime     int64
	flags                    uint32
	minimumSet, maximumSet   uintptr
	processes                uint32
	affinity                 uintptr
	priority, scheduling     uint32
	transfers                [6]uint64
	processMemory, jobMemory uintptr
	processPeak, jobPeak     uintptr
}

const (
	extendedLimits = 9
	killOnJobClose = 0x2000
)

// job is made once. Nobody closes it but the end of this process.
var job = sync.OnceValues(func() (uintptr, error) {
	made, _, err := createJobObject.Call(0, 0)
	if made == 0 {
		return 0, fmt.Errorf("CreateJobObject: %w", err)
	}
	limits := jobLimits{flags: killOnJobClose}
	done, _, err := setInformationJobObject.Call(made, extendedLimits, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits))
	if done == 0 {
		return 0, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return made, nil
})

// bind lets the server end with this process.
func bind(server *os.Process) error {
	of, err := job()
	if err != nil {
		return err
	}
	held := server.WithHandle(func(handle uintptr) {
		done, _, failure := assignProcessToJobObject.Call(of, handle)
		if done == 0 {
			err = fmt.Errorf("AssignProcessToJobObject: %w", failure)
		}
	})
	return errors.Join(held, err)
}

func interrupt(server *os.Process) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), Patience)
	defer cancel()
	helper := exec.CommandContext(ctx, program)
	helper.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess}
	// As long as its handle is open, no other process gets the number of the server.
	held := server.WithHandle(func(uintptr) {
		helper.Env = append(os.Environ(), helperVariable+"="+strconv.Itoa(server.Pid))
		if printed, failure := helper.CombinedOutput(); failure != nil {
			err = fmt.Errorf("Ctrl+C for the server: %w: %s", failure, printed)
		}
	})
	return errors.Join(held, err)
}

// help does the work of a helper process and ends it, when this process is one.
func help() {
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
