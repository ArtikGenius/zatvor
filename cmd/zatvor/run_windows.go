package main

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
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
func resumeChild(_ *exec.Cmd, id sysapi.ProcID) error { return freeze.Resume(id) }

// killChild ends a child that was never registered, on its verified handle.
func killChild(cmd *exec.Cmd, id sysapi.ProcID) {
	if freeze.Terminate(id) != nil {
		_ = cmd.Process.Kill()
	}
}

// handleInterrupts keeps Ctrl+C from ending run itself. The child shares
// the console, so the console control event reaches it directly; run only
// swallows the event and keeps waiting for the child to end.
func handleInterrupts(*exec.Cmd) (stop func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, os.Interrupt)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-ch:
			case <-done:
				return
			}
		}
	}()
	return func() { signal.Stop(ch); close(done) }
}
