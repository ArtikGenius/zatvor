package supervisor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/supervisor"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// fakeControl records process calls; it touches no process.
type fakeControl struct {
	mu    sync.Mutex
	calls []string
	onOp  func()
}

func (f *fakeControl) rec(op string, id sysapi.ProcID) error {
	if f.onOp != nil {
		f.onOp()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op+" "+strconv.Itoa(id.PID))
	return nil
}

func (f *fakeControl) Suspend(id sysapi.ProcID) error   { return f.rec("suspend", id) }
func (f *fakeControl) Resume(id sysapi.ProcID) error    { return f.rec("resume", id) }
func (f *fakeControl) Terminate(id sysapi.ProcID) error { return f.rec("terminate", id) }

func (f *fakeControl) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// frozenJournal is a freezes.json a crashed daemon left: group g holds two
// frozen processes.
func frozenJournal(t *testing.T) (journalPath, marker string) {
	t.Helper()
	dir := t.TempDir()
	journalPath = filepath.Join(dir, freezer.JournalFile)
	f, err := freezer.New(&fakeControl{}, journalPath)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	if frozen, np := f.Freeze("g", []ptable.Proc{
		{ID: sysapi.ProcID{PID: 100, Created: created}, PPID: 4},
		{ID: sysapi.ProcID{PID: 101, Created: created.Add(time.Millisecond)}, PPID: 100},
	}); len(frozen) != 2 || len(np) != 0 {
		t.Fatalf("setup Freeze = %v, %v", frozen, np)
	}
	return journalPath, filepath.Join(dir, freezer.GiveUpFile)
}

func TestSupervisorGiveUpCloses(t *testing.T) {
	c := newChild(t)
	j, r := pendingJournal(t)
	path, marker := frozenJournal(t)
	pc := &fakeControl{}
	restoresAtClose := -1
	pc.onOp = func() {
		if !c.lastExited() {
			t.Error("process control used while the child is alive")
		}
		restoresAtClose = r.Restores()
	}
	err := wait(t, run(context.Background(), c.factory(-1, ""), j, r, newClock(),
		supervisor.WithFreezes(supervisor.Freezes{Journal: path, Marker: marker, Control: pc,
			KeepFrozen: func() bool { return false }})))

	var gu *supervisor.GaveUpError
	if !errors.As(err, &gu) {
		t.Fatalf("Run = %v, want *GaveUpError", err)
	}
	if got := pc.Calls(); !slices.Equal(got, []string{"terminate 100", "terminate 101"}) {
		t.Fatalf("calls = %v; want each frozen process terminated, never resumed", got)
	}
	if restoresAtClose != 0 {
		t.Fatalf("the change journal was reverted before the close (%d restores)", restoresAtClose)
	}
	if gu.Closed != 2 || gu.KeptFrozen != 0 || gu.Restored != 1 {
		t.Fatalf("GaveUpError = %+v; want 2 closed, then the revert", *gu)
	}
	if es, err := freezer.Load(path); err != nil || len(es) != 0 {
		t.Fatalf("freezes.json = %+v, %v; want empty", es, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("give-up marker written although nothing stays frozen: %v", err)
	}
	if r.Restores() != 1 || pendingCount(t, j) != 0 {
		t.Fatal("the change journal was not reverted")
	}
}

func TestSupervisorGiveUpKeepFrozen(t *testing.T) {
	c := newChild(t)
	j, r := pendingJournal(t)
	path, marker := frozenJournal(t)
	pc := &fakeControl{}
	err := wait(t, run(context.Background(), c.factory(-1, ""), j, r, newClock(),
		supervisor.WithFreezes(supervisor.Freezes{Journal: path, Marker: marker, Control: pc,
			KeepFrozen: func() bool { return true }})))

	var gu *supervisor.GaveUpError
	if !errors.As(err, &gu) {
		t.Fatalf("Run = %v, want *GaveUpError", err)
	}
	if got := pc.Calls(); len(got) != 0 {
		t.Fatalf("calls = %v; keep frozen must not act on any process", got)
	}
	if gu.Closed != 0 || gu.KeptFrozen != 2 || gu.Restored != 1 {
		t.Fatalf("GaveUpError = %+v; want 2 kept frozen, then the revert", *gu)
	}
	es, err := freezer.Load(path)
	if err != nil || len(es) != 2 {
		t.Fatalf("freezes.json = %+v, %v; want both entries kept for the next start", es, err)
	}
	m, err := freezer.LoadGiveUp(marker)
	if err != nil || m.At.IsZero() || len(m.Groups["g"]) != 2 {
		t.Fatalf("give-up marker = %+v, %v; want the time and group g with 2 processes", m, err)
	}
	if r.Restores() != 1 || pendingCount(t, j) != 0 {
		t.Fatal("the change journal was not reverted")
	}
}

// Another instance owns the journals: neither the frozen processes nor the
// change journal are touched.
func TestSupervisorGiveUpLockedTouchesNoProcess(t *testing.T) {
	c := newChild(t)
	j, r := pendingJournal(t)
	path, marker := frozenJournal(t)
	pc := &fakeControl{}
	err := wait(t, run(context.Background(), c.factory(-1, ""), j, r, newClock(),
		supervisor.WithRevertLock(func() (func(), bool) { return func() {}, false }),
		supervisor.WithFreezes(supervisor.Freezes{Journal: path, Marker: marker, Control: pc,
			KeepFrozen: func() bool { return false }})))
	var gu *supervisor.GaveUpError
	if !errors.As(err, &gu) || !gu.Locked {
		t.Fatalf("Run = %v, want a locked GaveUpError", err)
	}
	if len(pc.Calls()) != 0 {
		t.Fatalf("calls = %v while another instance owns the journal", pc.Calls())
	}
	if es, _ := freezer.Load(path); len(es) != 2 {
		t.Fatal("freezes.json changed while another instance owns it")
	}
}

// A stop (not a give-up) leaves frozen processes to the next start's Adopt.
func TestSupervisorStopLeavesFreezes(t *testing.T) {
	c := newChild(t)
	j, r := pendingJournal(t)
	path, marker := frozenJournal(t)
	pc := &fakeControl{}
	ctx, cancel := context.WithCancel(context.Background())
	ch := run(ctx, c.factory(0, "run"), j, r, newClock(),
		supervisor.WithFreezes(supervisor.Freezes{Journal: path, Marker: marker, Control: pc,
			KeepFrozen: func() bool { return false }}))
	waitFor(t, "the child", func() bool { return c.starts() == 1 })
	cancel()
	if err := wait(t, ch); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if len(pc.Calls()) != 0 {
		t.Fatalf("calls = %v on a clean stop", pc.Calls())
	}
}
