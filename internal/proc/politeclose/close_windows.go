package politeclose

import (
	"errors"
	"math"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	procGetWindow    = user32.NewProc("GetWindow")
	procPostMessageW = user32.NewProc("PostMessageW")
)

const (
	wmClose = 0x0010 // WM_CLOSE
	gwOwner = 4      // GW_OWNER
)

// target is a verified process and the handle the wait uses.
type target struct {
	id sysapi.ProcID
	h  windows.Handle
}

func closeProcs(ids []sysapi.ProcID, grace time.Duration) (closed, remaining []sysapi.ProcID) {
	var ts []target
	for _, id := range ids {
		h, err := open(id)
		switch {
		case errors.Is(err, sysapi.ErrGone):
			closed = append(closed, id)
		case err != nil:
			remaining = append(remaining, id)
		default:
			ts = append(ts, target{id: id, h: h})
		}
	}
	defer func() {
		for _, t := range ts {
			_ = windows.CloseHandle(t.h)
		}
	}()
	if len(ts) == 0 {
		return closed, remaining
	}
	// The handles are open, so none of these PIDs can be reused while the
	// windows are enumerated and asked to close.
	pids := map[uint32]bool{}
	for _, t := range ts {
		pids[uint32(t.id.PID)] = true
	}
	for _, w := range topWindows(pids) {
		// A window of a process at a higher integrity refuses (UIPI): that
		// process stays and is reported in remaining.
		_, _, _ = procPostMessageW.Call(uintptr(w), wmClose, 0, 0)
	}
	deadline := time.Now().Add(grace)
	for _, t := range ts {
		if exitedBy(t.h, deadline) {
			closed = append(closed, t.id)
		} else {
			remaining = append(remaining, t.id)
		}
	}
	return closed, remaining
}

// open opens id with SYNCHRONIZE after verifying its creation time (and
// that it still runs) on the same handle; a process that is gone or whose
// PID now names another process is sysapi.ErrGone.
func open(id sysapi.ProcID) (windows.Handle, error) {
	if id.PID > math.MaxUint32 {
		return 0, errors.New("politeclose: invalid pid")
	}
	var dup windows.Handle
	err := freeze.OnVerifiedHandle(id, 0, func(h windows.Handle) error {
		cur := windows.CurrentProcess()
		return windows.DuplicateHandle(cur, h, cur, &dup, windows.SYNCHRONIZE, false, 0)
	})
	if err != nil {
		return 0, err
	}
	return dup, nil
}

// exitedBy waits until deadline for the process of h to exit.
func exitedBy(h windows.Handle, deadline time.Time) bool {
	left := time.Until(deadline)
	ms := uint32(0)
	switch {
	case left >= time.Duration(math.MaxUint32-1)*time.Millisecond:
		ms = math.MaxUint32 - 1 // never INFINITE
	case left > 0:
		ms = uint32(left.Milliseconds())
	}
	ev, err := windows.WaitForSingleObject(h, ms)
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// enum is the state of the one EnumWindows walk in progress (the callback
// is made once: a process can make only so many).
var (
	enumMu   sync.Mutex
	enumPIDs map[uint32]bool
	enumOut  []windows.HWND
	enumCB   = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil || !enumPIDs[pid] {
			return 1
		}
		if !windows.IsWindowVisible(hwnd) {
			return 1
		}
		if owner, _, _ := procGetWindow.Call(uintptr(hwnd), gwOwner); owner != 0 {
			return 1 // an owned window (a dialog): its owner's WM_CLOSE asks
		}
		enumOut = append(enumOut, hwnd)
		return 1 // go on
	})
)

// topWindows are the visible top-level windows without an owner that
// belong to pids, on this thread's desktop.
func topWindows(pids map[uint32]bool) []windows.HWND {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumPIDs, enumOut = pids, nil
	_ = windows.EnumWindows(enumCB, nil)
	out := enumOut
	enumPIDs, enumOut = nil, nil
	return out
}
