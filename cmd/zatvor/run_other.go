//go:build !windows

package main

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// The command starts normally and is registered right after: there is a
// small unprotected window until stage 4 (macOS and Linux).
func childAttr() *syscall.SysProcAttr { return nil }

func resumeChild(*exec.Cmd, sysapi.ProcID) error { return nil }

func killChild(cmd *exec.Cmd, _ sysapi.ProcID) { _ = cmd.Process.Kill() }

// handleInterrupts forwards Ctrl+C and termination to the child; run keeps
// waiting and exits with what the child does.
func handleInterrupts(cmd *exec.Cmd) (stop func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-ch:
				_ = cmd.Process.Signal(s)
			case <-done:
				return
			}
		}
	}()
	return func() { signal.Stop(ch); close(done) }
}
