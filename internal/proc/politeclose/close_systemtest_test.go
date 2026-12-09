//go:build systemtest && windows

package politeclose

import (
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/proc/testguard"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

func TestMain(m *testing.M) { systest.Main(m) }

// spawnWindow spawns a testguard child with a window (flag -window or
// -window-ignore-close) and waits until the window is up.
func spawnWindow(t *testing.T, flag string) sysapi.ProcID {
	t.Helper()
	id := testguard.Spawn(t, "child", flag)
	deadline := time.Now().Add(10 * time.Second)
	for len(topWindows(map[uint32]bool{uint32(id.PID): true})) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("child %d opened no visible top-level window", id.PID)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := testguard.Check(id); err != nil {
		t.Fatalf("testguard.Check(%d) = %v", id.PID, err)
	}
	return id
}

// running: the process of id still runs (verified on a handle).
func running(t *testing.T, id sysapi.ProcID) bool {
	t.Helper()
	h, err := open(id)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

// D6: a window that honours WM_CLOSE closes its process within the grace;
// one that ignores it (a "save?" prompt) stays running and is reported in
// remaining after the grace. Close never terminates it.
func TestPoliteCloseWindow(t *testing.T) {
	systest.Require(t)
	polite := spawnWindow(t, "-window")
	stubborn := spawnWindow(t, "-window-ignore-close")

	start := time.Now()
	closed, remaining := Close([]sysapi.ProcID{polite}, 5*time.Second)
	if !slices.Contains(closed, polite) || len(remaining) != 0 {
		t.Fatalf("polite child: closed %v remaining %v", closed, remaining)
	}
	t.Logf("polite child closed in %s", time.Since(start).Round(time.Millisecond))

	const grace = 2 * time.Second
	start = time.Now()
	closed, remaining = Close([]sysapi.ProcID{stubborn}, grace)
	if waited := time.Since(start); waited < grace-100*time.Millisecond {
		t.Fatalf("returned after %s, before the grace of %s", waited, grace)
	}
	if len(closed) != 0 || !slices.Contains(remaining, stubborn) {
		t.Fatalf("stubborn child: closed %v remaining %v", closed, remaining)
	}
	time.Sleep(500 * time.Millisecond)
	if !running(t, stubborn) {
		t.Fatal("the child that ignored WM_CLOSE is not running: Close must never terminate")
	}
	if err := testguard.Check(stubborn); err != nil {
		t.Fatalf("testguard.Check(stubborn) after Close = %v", err)
	}

	// A ProcID whose creation time differs (a reused PID) is never asked:
	// it counts as gone, and the real process keeps running.
	foreign := sysapi.ProcID{PID: stubborn.PID, Created: stubborn.Created.Add(time.Second)}
	closed, remaining = Close([]sysapi.ProcID{foreign}, time.Second)
	if !slices.Contains(closed, foreign) || len(remaining) != 0 || !running(t, stubborn) {
		t.Fatalf("foreign id: closed %v remaining %v running %v", closed, remaining, running(t, stubborn))
	}
}
