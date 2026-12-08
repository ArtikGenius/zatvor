package freeze

import (
	"errors"
	"fmt"
	"math"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

var (
	ntdll                = windows.NewLazySystemDLL("ntdll.dll")
	procNtSuspendProcess = ntdll.NewProc("NtSuspendProcess")
	procNtResumeProcess  = ntdll.NewProc("NtResumeProcess")
)

// terminateExitCode is the exit code a closed process gets: 1, a plain
// failure, so nothing reads it as a clean exit.
const terminateExitCode = 1

func suspend(id sysapi.ProcID) error {
	return onVerifiedHandle(id, windows.PROCESS_SUSPEND_RESUME, SuspendHandle)
}

func resume(id sysapi.ProcID) error {
	return onVerifiedHandle(id, windows.PROCESS_SUSPEND_RESUME, ResumeHandle)
}

func terminate(id sysapi.ProcID) error {
	return onVerifiedHandle(id, windows.PROCESS_TERMINATE, TerminateHandle)
}

// OnVerifiedHandle is the handle check of Suspend, Resume and Terminate for
// callers that add their own checks on the same handle (the helper checks
// the process's token user and session): it opens id.PID with right plus
// PROCESS_QUERY_LIMITED_INFORMATION and SYNCHRONIZE, verifies the creation
// time and that the process still runs, and calls fn on that handle. It
// does not do the pid checks of the package functions.
func OnVerifiedHandle(id sysapi.ProcID, right uint32, fn func(windows.Handle) error) error {
	return onVerifiedHandle(id, right, fn)
}

// SuspendHandle suspends the process of h (PROCESS_SUSPEND_RESUME).
func SuspendHandle(h windows.Handle) error { return ntCall(procNtSuspendProcess)(h) }

// ResumeHandle resumes the process of h (PROCESS_SUSPEND_RESUME).
func ResumeHandle(h windows.Handle) error { return ntCall(procNtResumeProcess)(h) }

// TerminateHandle terminates the process of h (PROCESS_TERMINATE, and
// SYNCHRONIZE to tell an exiting process from a refusal).
func TerminateHandle(h windows.Handle) error {
	if err := windows.TerminateProcess(h, terminateExitCode); err != nil {
		// A process that is already exiting refuses with access denied.
		if exited(h) {
			return fmt.Errorf("TerminateProcess: %w: %w", sysapi.ErrGone, err)
		}
		return fmt.Errorf("TerminateProcess: %w", classify(err))
	}
	return nil
}

// Classify wraps ERROR_ACCESS_DENIED in sysapi.ErrAccessDenied and
// ERROR_INVALID_PARAMETER (OpenProcess of a pid no process has) in
// sysapi.ErrGone.
func Classify(err error) error { return classify(err) }

// ntCall calls NtSuspendProcess or NtResumeProcess on the handle.
func ntCall(fn *windows.LazyProc) func(windows.Handle) error {
	return func(h windows.Handle) error {
		if err := fn.Find(); err != nil {
			return err
		}
		r, _, _ := fn.Call(uintptr(h))
		switch st := windows.NTStatus(r); st {
		case windows.STATUS_SUCCESS:
			return nil
		case windows.STATUS_ACCESS_DENIED:
			return fmt.Errorf("%s: %w: %w", fn.Name, sysapi.ErrAccessDenied, st)
		case windows.STATUS_PROCESS_IS_TERMINATING:
			return fmt.Errorf("%s: %w: %w", fn.Name, sysapi.ErrGone, st)
		default:
			return fmt.Errorf("%s: %w", fn.Name, st)
		}
	}
}

// onVerifiedHandle opens the process with only the given right plus
// query-limited and synchronize rights, checks through that handle that it
// still runs and that its creation time is id.Created, then calls fn on the
// same handle.
func onVerifiedHandle(id sysapi.ProcID, right uint32, fn func(windows.Handle) error) error {
	if id.PID > math.MaxUint32 {
		return fmt.Errorf("invalid pid")
	}
	h, err := windows.OpenProcess(right|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(id.PID))
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", classify(err))
	}
	defer windows.CloseHandle(h)

	var created, exitedAt, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exitedAt, &kernel, &user); err != nil {
		return fmt.Errorf("GetProcessTimes: %w", err)
	}
	if got := time.Unix(0, created.Nanoseconds()); !got.Equal(id.Created) {
		return fmt.Errorf("creation time %s differs from expected %s (pid reused?): %w",
			got.Format(time.RFC3339Nano), id.Created.Format(time.RFC3339Nano), sysapi.ErrGone)
	}
	if exited(h) {
		return fmt.Errorf("process has exited: %w", sysapi.ErrGone)
	}
	return fn(h)
}

// exited reports whether the process of h has exited (its handle is
// signaled).
func exited(h windows.Handle) bool {
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// classify wraps the Win32 errors that mean "not ours to touch" and "no
// such process" in the sysapi sentinels. OpenProcess on a PID no process
// has fails with ERROR_INVALID_PARAMETER.
func classify(err error) error {
	switch {
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return fmt.Errorf("%w: %w", sysapi.ErrAccessDenied, err)
	case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
		return fmt.Errorf("%w: %w", sysapi.ErrGone, err)
	}
	return err
}
