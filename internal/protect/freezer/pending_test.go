package freezer_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// D6 (findings r1 I1): a process a polite close asked (frozen again with
// FreezePending because the cut was in doubt) is never terminated, by any
// path: Close, a supervisor give-up, a quit settle (a second Freezer on the
// same journal) or the uninstaller's CloseAll, which resumes it instead.
func TestPendingNeverTerminated(t *testing.T) {
	setup := func(t *testing.T) (*fakePC, string) {
		pc := newFake()
		f, path := newFreezer(t, pc)
		frozen, np := f.FreezePending("g", []ptable.Proc{proc(100, 4)})
		if len(frozen) != 1 || len(np) != 0 {
			t.Fatalf("FreezePending = %v, %v", frozen, np)
		}
		f.Freeze("g", []ptable.Proc{proc(101, 4)})
		es := journal(t, path)
		if i := slices.IndexFunc(es, func(e freezer.Entry) bool { return e.ID.PID == 100 }); i < 0 || !es[i].Pending {
			t.Fatalf("journal %+v: the asked entry is not marked pending", es)
		}
		return pc, path
	}
	t.Run("Close", func(t *testing.T) {
		pc, path := setup(t)
		f, err := freezer.New(pc, path) // as settleFrozenOnQuit does
		if err != nil {
			t.Fatal(err)
		}
		n, err := f.Close("g")
		if n != 1 || err != nil {
			t.Fatalf("Close = %d, %v", n, err)
		}
		if got := pc.callsString(); got != "suspend 100, suspend 101, terminate 101" {
			t.Fatalf("calls %s", got)
		}
		if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100}) {
			t.Fatalf("journal %v, want the asked process kept frozen", got)
		}
	})
	t.Run("GiveUp", func(t *testing.T) {
		pc, path := setup(t)
		marker := filepath.Join(filepath.Dir(path), freezer.GiveUpFile)
		res, err := freezer.GiveUp(pc, path, marker, false, t0)
		if err != nil || res.Closed != 1 || res.Kept != 1 {
			t.Fatalf("GiveUp = %+v, %v", res, err)
		}
		if pc.count("terminate") != 1 || slices.Contains(pc.Calls(), call{"terminate", 100}) {
			t.Fatalf("calls %s", pc.callsString())
		}
		mk, err := freezer.LoadGiveUp(marker)
		if err != nil || !slices.Equal(pids(mk.Groups["g"]), []int{100}) {
			t.Fatalf("marker %+v, %v", mk, err)
		}
	})
	t.Run("CloseAll", func(t *testing.T) {
		pc, path := setup(t)
		n, err := freezer.CloseAll(pc, path)
		if n != 1 || err != nil {
			t.Fatalf("CloseAll = %d, %v", n, err)
		}
		if got := pc.callsString(); got != "suspend 100, suspend 101, terminate 101, resume 100" {
			t.Fatalf("calls %s: the asked process must be resumed, never terminated", got)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("journal still there: %v", err)
		}
	})
	t.Run("ResumeOnly drops the mark", func(t *testing.T) {
		pc, path := setup(t)
		f, _ := freezer.New(pc, path)
		if err := f.ResumeOnly("g", id(100)); err != nil {
			t.Fatal(err)
		}
		f.Freeze("g", []ptable.Proc{proc(100, 4)}) // a later ordinary freeze
		if n, _ := f.Close("g"); n != 2 {
			t.Fatalf("Close = %d after the mark was dropped", n)
		}
	})
}

// Findings r1 I2: ClosePolitely resumes and asks exactly the ids it is
// given (the ones the caller checked against the cut); another entry of the
// group, frozen meanwhile because the cut does not cover it, stays frozen.
func TestClosePolitelyOnlyGivenIDs(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 4)})
	var asked []sysapi.ProcID
	f.SetPoliteClose(func(ids []sysapi.ProcID, _ time.Duration) (closed, remaining []sysapi.ProcID) {
		asked = slices.Clone(ids)
		return ids, nil
	})
	closed, remaining, notAsked, err := f.ClosePolitely("g", []sysapi.ProcID{id(100), id(102)})
	if err != nil || len(remaining) != 0 || len(notAsked) != 0 {
		t.Fatalf("ClosePolitely = %v, %v, %v, %v", closed, remaining, notAsked, err)
	}
	if got := pids(asked); !slices.Equal(got, []int{100, 102}) {
		t.Fatalf("asked %v", got)
	}
	if slices.Contains(pc.Calls(), call{"resume", 101}) {
		t.Fatalf("calls %s: a process outside the checked set was resumed", pc.callsString())
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{101}) {
		t.Fatalf("journal %v", got)
	}
}

// Findings r1 M1: a process whose resume failed is not asked (a frozen
// process cannot answer WM_CLOSE); it is reported in notAsked and stays
// frozen and journaled.
func TestClosePolitelyFailedResumeNotAsked(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 4)})
	pc.failOn("resume", 101, errors.New("boom"))
	f.Hold(id(103)) // held entries are never acted on either
	var asked []sysapi.ProcID
	f.SetPoliteClose(func(ids []sysapi.ProcID, _ time.Duration) (closed, remaining []sysapi.ProcID) {
		asked = slices.Clone(ids)
		return ids, nil
	})
	closed, remaining, notAsked, err := f.ClosePolitely("g", []sysapi.ProcID{id(100), id(101), id(103)})
	if err == nil {
		t.Fatal("the failed resume is not reported")
	}
	if got := pids(asked); !slices.Equal(got, []int{100}) {
		t.Fatalf("asked %v", got)
	}
	if !slices.Equal(pids(closed), []int{100}) || len(remaining) != 0 || !slices.Equal(pids(notAsked), []int{101, 103}) {
		t.Fatalf("closed %v remaining %v notAsked %v", closed, remaining, notAsked)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{101}) {
		t.Fatalf("journal %v", got)
	}
}
