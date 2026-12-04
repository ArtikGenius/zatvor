package main

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// createSuspended: the child's first thread starts suspended.
const createSuspended = 0x00000004

func childAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createSuspended}
}

// resumeChild lets the suspended child run: NtResumeProcess on the child's
// verified handle (PID and creation time re-checked on that handle), never
// by name.
func resumeChild(_ *exec.Cmd, id sysapi.ProcID) error { return childControl.Resume(id) }

// killChild ends a child that was never registered, on its verified handle.
func killChild(cmd *exec.Cmd, id sysapi.ProcID) {
	if childControl.Terminate(id) != nil {
		_ = cmd.Process.Kill()
	}
}

// interruptSignals: Ctrl+C. The child shares the console, so the console
// control event reaches it directly; run only catches it (so it does not end
// itself) and keeps waiting for the child, which forwardSignal leaves alone.
var interruptSignals = []os.Signal{os.Interrupt}

func forwardSignal(*exec.Cmd, os.Signal) {}
