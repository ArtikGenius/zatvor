package protect

import (
	"errors"
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ProcHold is an open handle on one process (query and synchronize rights
// only: it cannot act on it). While it is open the OS cannot give the PID to
// another process, so a child that names the PID as parent and was created
// before the process exited really is its child (T11-8).
type ProcHold interface {
	// Exited reports whether the process has exited and when.
	Exited() (at time.Time, exited bool)
	Close()
}

// ErrHoldUnsupported: this OS cannot hold a process (only Windows can).
var ErrHoldUnsupported = errors.New("protect: holding a process is not supported on this OS")

// HoldFunc opens a ProcHold on id after checking through the handle that it
// is the process with that PID and creation time.
type HoldFunc func(id sysapi.ProcID) (ProcHold, error)
