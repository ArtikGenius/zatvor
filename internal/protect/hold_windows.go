//go:build windows

package protect

import (
	"fmt"
	"math"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

type winHold struct{ h windows.Handle }

// DefaultHold opens the process with PROCESS_QUERY_LIMITED_INFORMATION and
// SYNCHRONIZE, and verifies its creation time on that handle.
func DefaultHold(id sysapi.ProcID) (ProcHold, error) {
	if id.PID <= 0 || id.PID > math.MaxUint32 || id.Created.IsZero() {
		return nil, fmt.Errorf("protect: hold pid %d: not a verifiable process", id.PID)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(id.PID))
	if err != nil {
		return nil, fmt.Errorf("protect: hold pid %d: %w", id.PID, err)
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil || !time.Unix(0, created.Nanoseconds()).Equal(id.Created) {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("protect: hold pid %d: not the expected process", id.PID)
	}
	return &winHold{h}, nil
}

func (w *winHold) Exited() (time.Time, bool) {
	if ev, err := windows.WaitForSingleObject(w.h, 0); err != nil || ev != windows.WAIT_OBJECT_0 {
		return time.Time{}, false
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(w.h, &created, &exited, &kernel, &user); err != nil {
		return time.Time{}, true // exited, time unknown: nothing is adopted from it
	}
	return time.Unix(0, exited.Nanoseconds()), true
}

func (w *winHold) Close() { windows.CloseHandle(w.h) }
