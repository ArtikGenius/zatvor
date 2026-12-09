//go:build systemtest && windows

package freezer_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/server"
	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/proc/testguard"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

func TestMain(m *testing.M) { systest.Main(m) }

// guarded is the live control behind testguard: a process this test did not
// spawn is refused before any OS call.
type guarded struct{}

func (guarded) Suspend(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return freeze.Suspend(id)
}

func (guarded) Resume(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return freeze.Resume(id)
}

func (guarded) Terminate(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return freeze.Terminate(id)
}

// TestFreezeCloseOwnChildren freezes a two-process group of this test's own
// testguard children through the freezer, checks that both stop counting,
// closes the group while frozen and checks that both exited and the journal
// is empty. testguard.Check accepts only direct children of the test, so the
// tree is given to the freezer as root and child by PPID (the shape
// match.Tree hands it); both are real processes spawned here.
func TestFreezeCloseOwnChildren(t *testing.T) {
	systest.Require(t)
	dir := t.TempDir()
	counters := []string{filepath.Join(dir, "c1"), filepath.Join(dir, "c2")}
	ids := []sysapi.ProcID{
		testguard.Spawn(t, "child", "-counter", counters[0]),
		testguard.Spawn(t, "child", "-counter", counters[1]),
	}
	for _, c := range counters {
		waitAdvance(t, c, 0, 5*time.Second)
	}
	// Exit waits: a handle each, opened while testguard vouches for the PID
	// and checked against the creation time, before anything is closed.
	handles := make([]windows.Handle, len(ids))
	for i, id := range ids {
		if err := testguard.Check(id); err != nil {
			t.Fatalf("testguard.Check(%d) = %v", id.PID, err)
		}
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(id.PID))
		if err != nil {
			t.Fatalf("OpenProcess(%d): %v", id.PID, err)
		}
		t.Cleanup(func() { windows.CloseHandle(h) })
		var c, e, k, u windows.Filetime
		if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil || !time.Unix(0, c.Nanoseconds()).Equal(id.Created) {
			t.Fatalf("handle of %d does not name the spawned child: %v", id.PID, err)
		}
		handles[i] = h
	}

	path := filepath.Join(dir, freezer.JournalFile)
	f, err := freezer.New(guarded{}, path)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = f.Resume("g")
		}
	})
	frozen, np := f.Freeze("g", []ptable.Proc{
		{ID: ids[1], PPID: ids[0].PID},
		{ID: ids[0], PPID: os.Getpid()},
	})
	if len(frozen) != 2 || len(np) != 0 {
		t.Fatalf("Freeze = %v, %+v; want both frozen", frozen, np)
	}
	if es, err := freezer.Load(path); err != nil || len(es) != 2 {
		t.Fatalf("journal = %+v, %v; want 2 entries", es, err)
	}

	before := []string{readRaw(t, counters[0]), readRaw(t, counters[1])}
	time.Sleep(time.Second)
	for i, c := range counters {
		if after := readRaw(t, c); after != before[i] {
			t.Fatalf("counter %d changed while frozen: %q -> %q", i, before[i], after)
		}
	}
	t.Logf("both counters held for 1s while frozen")

	n, err := f.Close("g")
	if err != nil || n != 2 {
		t.Fatalf("Close = %d, %v; want 2, nil", n, err)
	}
	closed = true
	for i, h := range handles {
		ev, err := windows.WaitForSingleObject(h, 10_000)
		if err != nil || ev != windows.WAIT_OBJECT_0 {
			t.Fatalf("child %d did not exit after Close: %d, %v", ids[i].PID, ev, err)
		}
		var code uint32
		if err := windows.GetExitCodeProcess(h, &code); err == nil {
			t.Logf("child %d exited with code %d", ids[i].PID, code)
		}
	}
	if es, err := freezer.Load(path); err != nil || len(es) != 0 {
		t.Fatalf("journal after Close = %+v, %v; want empty", es, err)
	}
	if fz := f.Frozen(); len(fz) != 0 {
		t.Fatalf("Frozen() after Close = %v", fz)
	}
}

func readRaw(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	return string(b)
}

// waitAdvance waits until the counter file holds a number greater than last.
func waitAdvance(t *testing.T, path string, last int, wait time.Duration) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		if b, err := os.ReadFile(path); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > last {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("counter in %s did not pass %d within %s", path, last, wait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// deniedControl is our own handle as a non-elevated zatvord sees an
// elevated process: every op is refused with access denied.
type deniedControl struct{}

func (deniedControl) Suspend(id sysapi.ProcID) error   { return deny(id) }
func (deniedControl) Resume(id sysapi.ProcID) error    { return deny(id) }
func (deniedControl) Terminate(id sysapi.ProcID) error { return deny(id) }

func deny(id sysapi.ProcID) error {
	return fmt.Errorf("pid %d: %w", id.PID, sysapi.ErrAccessDenied)
}

// inProcessHelper is the helper's real process ops (server.WinProcOps,
// with its token user, session and integrity checks) called in-process
// for this test's own identity, behind testguard.
type inProcessHelper struct{ me server.Client }

func (h inProcessHelper) Status() sysapi.HelperStatus {
	return sysapi.HelperStatus{State: sysapi.StatusOK}
}
func (h inProcessHelper) Elevated() sysapi.ProcessControl { return h }

func (h inProcessHelper) Suspend(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return server.WinProcOps{}.Suspend(h.me, id)
}

func (h inProcessHelper) Resume(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return server.WinProcOps{}.Resume(h.me, id)
}

func (h inProcessHelper) Terminate(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return server.WinProcOps{}.Terminate(h.me, id)
}

// R3.8: a process our own handle may not touch is frozen, resumed and
// frozen again through the helper's process ops, journaled via "helper".
// A medium-integrity zatvord cannot be simulated on the elevated runner, so
// our own handle is a control that refuses everything; the helper side is
// the real WinProcOps with this test's own SID and session (Task 3 tests
// the refusals of other users and sessions).
func TestHelperSuspendsElevatedChild(t *testing.T) {
	systest.Require(t)
	counter := filepath.Join(t.TempDir(), "c")
	id := testguard.Spawn(t, "child", "-counter", counter)
	waitAdvance(t, counter, 0, 5*time.Second)

	tok := windows.GetCurrentProcessToken()
	u, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), freezer.JournalFile)
	f, err := freezer.New(deniedControl{}, path)
	if err != nil {
		t.Fatal(err)
	}
	f.SetHelper(inProcessHelper{me: server.Client{SID: u.User.Sid.String(), Session: session, Full: true}})
	t.Cleanup(func() { _ = f.Resume("g") })

	frozen, np := f.Freeze("g", []ptable.Proc{{ID: id, PPID: os.Getpid()}})
	if len(frozen) != 1 || len(np) != 0 {
		t.Fatalf("Freeze = %v, %+v; want frozen through the helper", frozen, np)
	}
	es, err := freezer.Load(path)
	if err != nil || len(es) != 1 || es[0].Via != freezer.ViaHelper {
		t.Fatalf("journal = %+v, %v; want one entry via helper", es, err)
	}
	before := readRaw(t, counter)
	time.Sleep(time.Second)
	if after := readRaw(t, counter); after != before {
		t.Fatalf("counter changed while frozen through the helper: %q -> %q", before, after)
	}
	if err := f.Resume("g"); err != nil {
		t.Fatalf("Resume through the helper: %v", err)
	}
	last, _ := strconv.Atoi(strings.TrimSpace(before))
	waitAdvance(t, counter, last, 5*time.Second)
	if es, _ := freezer.Load(path); len(es) != 0 {
		t.Fatalf("journal after Resume = %+v", es)
	}
}

// D6: ClosePolitely resumes a frozen child with a window, asks it to close
// with WM_CLOSE, and it exits by itself (nothing is terminated).
func TestClosePolitelyFrozenWindow(t *testing.T) {
	systest.Require(t)
	counter := filepath.Join(t.TempDir(), "c")
	id := testguard.Spawn(t, "child", "-window", "-counter", counter)
	waitAdvance(t, counter, 0, 10*time.Second) // counts once its window is up
	path := filepath.Join(t.TempDir(), freezer.JournalFile)
	f, err := freezer.New(guarded{}, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Resume("g") })
	if frozen, np := f.Freeze("g", []ptable.Proc{{ID: id, PPID: os.Getpid()}}); len(frozen) != 1 || len(np) != 0 {
		t.Fatalf("Freeze = %v, %+v", frozen, np)
	}
	start := time.Now()
	closed, remaining, notAsked, err := f.ClosePolitely("g", []sysapi.ProcID{id})
	if err != nil || len(closed) != 1 || len(remaining) != 0 || len(notAsked) != 0 {
		t.Fatalf("ClosePolitely = %v, %v, %v, %v", closed, remaining, notAsked, err)
	}
	if waited := time.Since(start); waited > 10*time.Second {
		t.Fatalf("closing took %s", waited)
	}
	if es, _ := freezer.Load(path); len(es) != 0 {
		t.Fatalf("journal after the polite close = %+v", es)
	}
}
