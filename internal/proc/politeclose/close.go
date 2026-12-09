// Package politeclose asks processes to close the way a user would (D6):
// WM_CLOSE goes to every visible top-level window they own, then it waits
// for them to exit. It never terminates anything: a process that shows a
// "save changes?" prompt, or has no window at all, keeps running and is
// returned in remaining.
//
// Each ProcID is verified on a handle first (its creation time, like
// proc/freeze), and that handle is what the wait uses, so a PID reused
// while it waits is never mistaken for the process asked to close. Only
// Windows is implemented; elsewhere every process is returned in
// remaining.
package politeclose

import (
	"os"
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Grace is how long a polite close waits for the processes to exit (D6).
const Grace = 30 * time.Second

// Close posts WM_CLOSE to the visible top-level windows of ids and waits up
// to grace for them to exit. closed are those that exited (or were gone
// already); remaining are those still running afterwards, and those that
// could not be verified (no creation time, this process, an invalid PID).
// It never terminates a process.
func Close(ids []sysapi.ProcID, grace time.Duration) (closed, remaining []sysapi.ProcID) {
	var valid []sysapi.ProcID
	for _, id := range ids {
		if refused(id) {
			remaining = append(remaining, id)
			continue
		}
		valid = append(valid, id)
	}
	if len(valid) == 0 {
		return nil, remaining
	}
	c, r := closeProcs(valid, grace)
	return c, append(remaining, r...)
}

// refused: id is never acted on (no valid PID, no creation time, or this
// process).
func refused(id sysapi.ProcID) bool {
	return id.PID <= 0 || id.Created.IsZero() || id.PID == os.Getpid()
}
