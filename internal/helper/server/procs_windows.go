package server

import (
	"fmt"
	"math"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// WinProcOps is the real ProcOps (R3.8). Every op opens one handle, checks
// the ProcID's creation time on it (proc/freeze), then the target's token
// user, session and protection against the client (CheckTarget), and only
// then acts on that same handle.
type WinProcOps struct{}

var _ ProcOps = WinProcOps{}

func (WinProcOps) Suspend(c Client, id sysapi.ProcID) error {
	return actOn(c, id, windows.PROCESS_SUSPEND_RESUME, freeze.SuspendHandle)
}

func (WinProcOps) Resume(c Client, id sysapi.ProcID) error {
	return actOn(c, id, windows.PROCESS_SUSPEND_RESUME, freeze.ResumeHandle)
}

func (WinProcOps) Terminate(c Client, id sysapi.ProcID) error {
	return actOn(c, id, windows.PROCESS_TERMINATE, freeze.TerminateHandle)
}

// Owned checks that pid runs as c's user in c's session (for conns.reset).
func (WinProcOps) Owned(c Client, pid int) error {
	if pid <= 0 || pid > math.MaxUint32 {
		return fmt.Errorf("pid %d: %w", pid, sysapi.ErrGone)
	}
	if pid == os.Getpid() {
		return fmt.Errorf("pid %d: %w: the helper itself", pid, ErrNotOwned)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("pid %d: OpenProcess: %w", pid, freeze.Classify(err))
	}
	defer windows.CloseHandle(h)
	ti, err := targetInfo(h)
	if err != nil {
		return fmt.Errorf("pid %d: %w", pid, err)
	}
	ti.Protected = false // resetting a protected process's connections is no act on the process
	if err := CheckTarget(c, ti); err != nil {
		return fmt.Errorf("pid %d: %w", pid, err)
	}
	return nil
}

func actOn(c Client, id sysapi.ProcID, right uint32, fn func(windows.Handle) error) error {
	if id.PID == os.Getpid() {
		return fmt.Errorf("pid %d: %w: the helper itself", id.PID, ErrNotOwned)
	}
	err := freeze.OnVerifiedHandle(id, right, func(h windows.Handle) error {
		ti, err := targetInfo(h)
		if err != nil {
			return err
		}
		if err := CheckTarget(c, ti); err != nil {
			return err
		}
		return fn(h)
	})
	if err != nil {
		return fmt.Errorf("pid %d: %w", id.PID, err)
	}
	return nil
}

// targetInfo reads the token user, session, integrity level and protection
// of the process of h (PROCESS_QUERY_LIMITED_INFORMATION).
func targetInfo(h windows.Handle) (TargetInfo, error) {
	sid, session, err := processToken(h)
	if err != nil {
		return TargetInfo{}, freeze.Classify(err)
	}
	var prot byte // PS_PROTECTION
	var n uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessProtectionInformation, unsafe.Pointer(&prot), 1, &n); err != nil {
		return TargetInfo{}, fmt.Errorf("NtQueryInformationProcess(protection): %w", err)
	}
	il, err := processIntegrity(h)
	if err != nil {
		return TargetInfo{}, err
	}
	return TargetInfo{SID: sid, Session: session, Protected: prot != 0, Integrity: il}, nil
}

// processIntegrity is the integrity level RID of the process of h.
func processIntegrity(h windows.Handle) (uint32, error) {
	var t windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t); err != nil {
		return 0, freeze.Classify(fmt.Errorf("OpenProcessToken: %w", err))
	}
	defer t.Close()
	return tokenIntegrity(t)
}
