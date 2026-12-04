// Package ptable reads the process table. It is read-only: it never
// suspends, resumes or terminates anything.
package ptable

import (
	"errors"
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ErrUnsupported is returned by Snapshot on platforms without an
// implementation.
var ErrUnsupported = errors.New("ptable: not supported on this OS")

// Proc is one process as seen in a snapshot.
type Proc struct {
	ID       sysapi.ProcID
	PPID     int
	Image    string // full path, "" if not readable
	Cmdline  string // "" if not readable
	Elevated bool   // we cannot suspend it (access denied)
}

// Table reads the process list.
type Table interface {
	Snapshot() ([]Proc, error)
}

// Created reads the creation time of pid on its own handle (read only). It
// is how an owner that still holds the process (its parent, or the process
// itself) pins a PID to the process it means: a later process with the
// same PID has another creation time.
func Created(pid int) (time.Time, error) { return created(pid) }

// New returns the table of this OS. Its Snapshot keeps a cache of the
// per-process details keyed by ProcID, pruned to live entries each time.
func New() Table { return newTable() }

// ParentAgrees reports whether the parent PID of the Toolhelp snapshot is
// the one read from the process handle. They differ when the PID was reused
// between the two reads; such an entry must be dropped.
func ParentAgrees(snapshotPPID, handlePPID int) bool { return snapshotPPID == handlePPID }
