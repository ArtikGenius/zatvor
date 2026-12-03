//go:build systemtest && windows

package freezer_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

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
