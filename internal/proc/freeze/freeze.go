// Package freeze suspends, resumes and terminates whole processes.
//
// A process is named by sysapi.ProcID (PID plus creation time). Suspend,
// Resume and Terminate open one handle to the PID, read the creation time
// through that handle and act on the same handle only if it equals
// id.Created exactly, so a PID reused between the caller's checks and the
// action is refused. Errors wrap sysapi.ErrGone (exited, or the creation
// time differs) and sysapi.ErrAccessDenied (an elevated or protected
// process) where those apply.
//
// The package does not decide whether acting is allowed: safe mode and, in
// tests, testguard.Check are the caller's job. Only Windows is implemented;
// other OSes return ErrUnsupported.
package freeze

import (
	"errors"
	"fmt"
	"os"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ErrUnsupported is returned on OSes without an implementation yet.
var ErrUnsupported = errors.New("freeze: unsupported on this OS")

// Suspend suspends every thread of the process id names.
func Suspend(id sysapi.ProcID) error { return act(id, "suspend", suspend) }

// Resume undoes one Suspend of the process id names.
func Resume(id sysapi.ProcID) error { return act(id, "resume", resume) }

// Terminate ends the process id names at once (TerminateProcess). It does
// not resume it first and does not wait for it to exit.
func Terminate(id sysapi.ProcID) error { return act(id, "terminate", terminate) }

// Control is the live sysapi.ProcessControl: each method is the package
// function of the same name.
type Control struct{}

// Suspend is freeze.Suspend.
func (Control) Suspend(id sysapi.ProcID) error { return Suspend(id) }

// Resume is freeze.Resume.
func (Control) Resume(id sysapi.ProcID) error { return Resume(id) }

// Terminate is freeze.Terminate.
func (Control) Terminate(id sysapi.ProcID) error { return Terminate(id) }

var _ sysapi.ProcessControl = Control{}

func act(id sysapi.ProcID, what string, f func(sysapi.ProcID) error) error {
	if id.PID <= 0 {
		return fmt.Errorf("freeze: %s pid %d: not a valid pid", what, id.PID)
	}
	if id.PID == os.Getpid() {
		return fmt.Errorf("freeze: %s pid %d: refusing to act on this process", what, id.PID)
	}
	if id.Created.IsZero() {
		return fmt.Errorf("freeze: %s pid %d: no creation time", what, id.PID)
	}
	if err := f(id); err != nil {
		return fmt.Errorf("freeze: %s pid %d: %w", what, id.PID, err)
	}
	return nil
}
