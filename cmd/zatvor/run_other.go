//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// The command starts normally and is registered right after: there is a
// small unprotected window until stage 4 (macOS and Linux; today run stops
// earlier, because the process table is Windows only).
func childAttr() *syscall.SysProcAttr { return nil }

func resumeChild(*exec.Cmd, sysapi.ProcID) error { return nil }

func killChild(cmd *exec.Cmd, _ sysapi.ProcID) { _ = cmd.Process.Kill() }

var interruptSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// forwardSignal passes Ctrl+C and termination to the child; run keeps
// waiting and exits with what the child does.
func forwardSignal(cmd *exec.Cmd, s os.Signal) { _ = cmd.Process.Signal(s) }
