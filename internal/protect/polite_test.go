package protect

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	hrules "github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// waitPolite waits (real time) until n polite closes were asked and none
// of group id is waiting any more, then lets the loop settle.
func (h *harness) waitPolite(id string, n int) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(h.polite.calls()) < n || h.group(id).Closing {
		if time.Now().After(deadline) {
			h.t.Fatalf("polite closes %d (want %d), closing %v", len(h.polite.calls()), n, h.group(id).Closing)
		}
		time.Sleep(time.Millisecond)
	}
	h.settle()
}

func askedPIDs(ids []sysapi.ProcID) []int {
	var out []int
	for _, id := range ids {
		out = append(out, id.PID)
	}
	slices.Sort(out)
	return out
}

// D6, ruling P3: a close is polite exactly when the confirmed cut covers
// every process of the group; otherwise it is the stage 2 one (terminate
// while frozen). That holds for "Закрыть сейчас" and the close timer.
func TestPoliteCloseOnlyWhenCut(t *testing.T) {
	t.Run("block: close now", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := blockCut(t, blk)
		if err := h.m.CloseNow("claude"); err != nil {
			t.Fatal(err)
		}
		h.waitPolite("claude", 1)
		if got := askedPIDs(h.polite.calls()[0]); !slices.Equal(got, []int{100}) {
			t.Fatalf("asked %v", got)
		}
		h.polite.mu.Lock()
		grace := h.polite.grace
		h.polite.mu.Unlock()
		if grace != 30*time.Second {
			t.Fatalf("grace %s", grace)
		}
		if h.ctl.get(h.ctl.closes, 100) != 0 || h.ctl.get(h.ctl.suspends, 100) != 0 {
			t.Fatalf("terminated %d suspended %d", h.ctl.get(h.ctl.closes, 100), h.ctl.get(h.ctl.suspends, 100))
		}
		if g := h.group("claude"); g.State != fsm.StateClosed || len(h.history("closed")) != 1 {
			t.Fatalf("view %+v history %v", g, h.history("closed"))
		}
	})
	t.Run("block+freeze: close timer", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze), withBlocker(blk))
		h.tbl.set(proc(100, claudeExe))
		cutByTunnelLoss(t, h)
		if h.ctl.get(h.ctl.suspends, 100) != 1 {
			t.Fatal("setup: not frozen")
		}
		h.run(61 * time.Second) // CloseAfterSec 60
		h.waitPolite("claude", 1)
		if h.ctl.get(h.ctl.resumes, 100) != 1 || h.ctl.get(h.ctl.closes, 100) != 0 {
			t.Fatalf("resumes %d closes %d: want resumed for the polite close, never terminated",
				h.ctl.get(h.ctl.resumes, 100), h.ctl.get(h.ctl.closes, 100))
		}
		calls := h.ctl.callLog()
		if i := slices.Index(calls, "resume"); i < 0 || slices.ContainsFunc(calls[i:], func(c string) bool { return c == "set:claude=proxy-only" || c == "set:" }) {
			t.Fatalf("calls %v: the cut was lifted around the polite close", calls)
		}
	})
	t.Run("no helper: stage 2", func(t *testing.T) {
		h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
		h.tbl.set(proc(100, claudeExe))
		cutByTunnelLoss(t, h)
		if err := h.m.CloseNow("claude"); err != nil {
			t.Fatal(err)
		}
		h.settle()
		if h.ctl.get(h.ctl.closes, 100) != 1 || len(h.polite.calls()) != 0 {
			t.Fatalf("closes %d polite %v", h.ctl.get(h.ctl.closes, 100), h.polite.calls())
		}
	})
	t.Run("cut incomplete: stage 2", func(t *testing.T) {
		blk := &fakeBlocker{}
		// git.exe lies outside claude's install directory: not in the cut,
		// frozen instead (R6-1), so the group is not fully cut.
		h := blockCut(t, blk, kid(101, `C:\Tools\git.exe`))
		if h.ctl.get(h.ctl.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 100) != 0 {
			t.Fatalf("setup: suspends %d/%d", h.ctl.get(h.ctl.suspends, 100), h.ctl.get(h.ctl.suspends, 101))
		}
		if err := h.m.CloseNow("claude"); err != nil {
			t.Fatal(err)
		}
		h.settle()
		if h.ctl.get(h.ctl.closes, 100) != 1 || h.ctl.get(h.ctl.closes, 101) != 1 || len(h.polite.calls()) != 0 {
			t.Fatalf("closes %d/%d polite %v", h.ctl.get(h.ctl.closes, 100), h.ctl.get(h.ctl.closes, 101), h.polite.calls())
		}
	})
	t.Run("quit close: stage 2 when incomplete", func(t *testing.T) {
		blk := &fakeBlocker{}
		p := tunnelMode(pathGroup("claude", claudeExe))
		p.OnQuit = settings.OnQuitClose
		h := newHarness(t, p, withBlocker(blk))
		h.tbl.set(proc(100, claudeExe), kid(101, `C:\Tools\git.exe`))
		cutByTunnelLoss(t, h)
		h.m.QuitBlocks()
		if h.ctl.get(h.ctl.closes, 100) != 1 || h.ctl.get(h.ctl.closes, 101) != 1 || len(h.polite.calls()) != 0 {
			t.Fatalf("closes %d/%d polite %v", h.ctl.get(h.ctl.closes, 100), h.ctl.get(h.ctl.closes, 101), h.polite.calls())
		}
	})
}

// D6: what does not close within the grace keeps running with its network
// cut and is shown as close_pending; nothing terminates it, not even the
// close timer later. A second "Закрыть сейчас" while one waits does
// nothing, and the view says the group is closing.
func TestPoliteCloseNeverTerminates(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk, kid(101, `C:\Apps\Claude\resources\helper.exe`))
	gate := make(chan struct{})
	h.polite.mu.Lock()
	h.polite.gate = gate
	h.polite.remain[100] = true // waits on a "save?" prompt
	h.polite.mu.Unlock()
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if g := h.group("claude"); !g.Closing || g.Apps[0].Status != StatusCut {
		t.Fatalf("while waiting: %+v", g)
	}
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.run(5 * time.Second)
	close(gate)
	h.waitPolite("claude", 1)
	if n := len(h.polite.calls()); n != 1 {
		t.Fatalf("%d polite closes, want 1", n)
	}
	if got := askedPIDs(h.polite.calls()[0]); !slices.Equal(got, []int{100, 101}) {
		t.Fatalf("asked %v", got)
	}
	h.tbl.set(proc(100, claudeExe)) // the helper exited, claude waits
	h.run(10 * time.Minute)
	if h.ctl.get(h.ctl.closes, 100) != 0 || h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatalf("terminated %d suspended %d", h.ctl.get(h.ctl.closes, 100), h.ctl.get(h.ctl.suspends, 100))
	}
	g := h.group("claude")
	if g.Closing || g.State != fsm.StateClosed || g.Apps[0].Status != StatusClosePending || g.Isolation != "cut" {
		t.Fatalf("view %+v", g)
	}
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut {
		t.Fatalf("the cut was lifted over a process that did not close: %+v", bs)
	}
	// Once it exits the group is simply closed.
	h.tbl.set()
	h.run(time.Second)
	if g := h.group("claude"); g.Apps[0].Status != StatusClosed {
		t.Fatalf("after exit: %+v", g)
	}
}

// D6: the cut stays the whole time a polite close waits, even when a fresh
// ok verdict comes meanwhile; it may go only after the processes answered.
func TestPoliteCloseKeepsCutWhileWaiting(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk)
	gate := make(chan struct{})
	h.polite.mu.Lock()
	h.polite.gate = gate
	h.polite.mu.Unlock()
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Connected })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(2 * time.Second) // scans that would lift the cut of an ok group
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut {
		t.Fatalf("the cut was lifted while the polite close waits: %+v", bs)
	}
	close(gate)
	h.waitPolite("claude", 1)
	h.tbl.set()
	h.run(time.Second)
	if bs, _ := blk.last(); levelIn(bs, "claude") == hrules.LevelCut {
		t.Fatalf("the cut stayed after everything closed and the verdict is ok: %+v", bs)
	}
}

// R3.8: with the helper ok, a process our own handle may not freeze (or
// that the table marks elevated) is frozen through the helper and counts as
// protected: frozen, not "elevated".
func TestElevatedViaHelper(t *testing.T) {
	elev := newControl()
	blk := &fakeBlocker{elev: elev}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemFreeze), withBlocker(blk))
	h.ctl.failSuspend = map[int]error{100: fmt.Errorf("OpenProcess: %w", sysapi.ErrAccessDenied)}
	marked := kid(101, `C:\Apps\Claude\resources\helper.exe`)
	marked.Elevated = true
	h.tbl.set(proc(100, claudeExe), marked)
	cutByTunnelLoss(t, h)
	if elev.get(elev.suspends, 100) != 1 || elev.get(elev.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 101) != 0 {
		t.Fatalf("helper suspends %d/%d, own of the marked one %d",
			elev.get(elev.suspends, 100), elev.get(elev.suspends, 101), h.ctl.get(h.ctl.suspends, 101))
	}
	if g := h.group("claude"); g.Apps[0].Status != StatusFrozen || g.Isolation != "frozen" {
		t.Fatalf("view %+v", g)
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Connected })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if elev.get(elev.resumes, 100) != 1 || elev.get(elev.resumes, 101) != 1 {
		t.Fatalf("helper resumes %d/%d", elev.get(elev.resumes, 100), elev.get(elev.resumes, 101))
	}
}

// R3.8 without a working helper: stage 2, the app is "elevated" (not
// protected) and nothing goes to the helper.
func TestElevatedWithoutHelperNotProtected(t *testing.T) {
	for _, state := range []string{"", sysapi.StatusStopped} {
		t.Run("helper="+state, func(t *testing.T) {
			elev := newControl()
			var opts []hopt
			if state != "" {
				opts = append(opts, withBlocker(&fakeBlocker{elev: elev, state: state}))
			}
			h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), opts...)
			h.ctl.failSuspend = map[int]error{100: fmt.Errorf("OpenProcess: %w", sysapi.ErrAccessDenied)}
			marked := kid(101, `C:\Apps\Claude\resources\helper.exe`)
			marked.Elevated = true
			h.tbl.set(proc(100, claudeExe), marked)
			cutByTunnelLoss(t, h)
			if g := h.group("claude"); g.Apps[0].Status != StatusElevated {
				t.Fatalf("view %+v", g)
			}
			if h.ctl.get(h.ctl.suspends, 101) != 0 || len(elev.callLog()) != 0 {
				t.Fatalf("own suspends of the marked one %d, helper calls %v", h.ctl.get(h.ctl.suspends, 101), elev.callLog())
			}
		})
	}
}

// R3.8: a process our own handle could not touch while the helper was down
// is tried again through the helper once it is back.
func TestElevatedRetriedWhenHelperReturns(t *testing.T) {
	elev := newControl()
	blk := &fakeBlocker{elev: elev, state: sysapi.StatusStopped}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemFreeze), withBlocker(blk))
	h.ctl.failSuspend = map[int]error{100: fmt.Errorf("OpenProcess: %w", sysapi.ErrAccessDenied)}
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	if g := h.group("claude"); g.Apps[0].Status != StatusElevated {
		t.Fatalf("setup: %+v", g)
	}
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusOK })
	h.run(time.Second)
	if elev.get(elev.suspends, 100) != 1 {
		t.Fatalf("helper suspends %d", elev.get(elev.suspends, 100))
	}
	if g := h.group("claude"); g.Apps[0].Status != StatusFrozen {
		t.Fatalf("view %+v", g)
	}
}

// D6, fail closed: what a polite close left runs only under the confirmed
// cut. When the helper stops it is frozen; when the cut is back it runs
// again. It is never terminated.
func TestPoliteLeftoverFrozenWithoutCut(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk)
	h.polite.remain[100] = true
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.waitPolite("claude", 1)
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusStopped })
	h.run(scanFast)
	if h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("suspends %d: the leftover runs without a confirmed cut", h.ctl.get(h.ctl.suspends, 100))
	}
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusOK })
	h.run(2 * time.Second)
	if h.ctl.get(h.ctl.resumes, 100) != 1 || h.ctl.get(h.ctl.closes, 100) != 0 {
		t.Fatalf("resumes %d closes %d", h.ctl.get(h.ctl.resumes, 100), h.ctl.get(h.ctl.closes, 100))
	}
	if g := h.group("claude"); g.Apps[0].Status != StatusClosePending || g.Isolation != "cut" {
		t.Fatalf("view %+v", g)
	}
}

// D6: once a fresh ok verdict ends the episode, what a polite close left is
// an ordinary process again: the next problem freezes it like any other.
func TestPoliteLeftoverProtectedAgain(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	h.polite.remain[100] = true
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.waitPolite("claude", 1)
	if h.ctl.get(h.ctl.suspends, 100) != 1 || h.ctl.get(h.ctl.resumes, 100) != 1 {
		t.Fatalf("setup: suspends %d resumes %d", h.ctl.get(h.ctl.suspends, 100), h.ctl.get(h.ctl.resumes, 100))
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Connected })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if g := h.group("claude"); g.Apps[0].Status == StatusClosePending {
		t.Fatalf("still close_pending after an ok verdict: %+v", g)
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.m.EngineChanged()
	h.settle()
	if h.ctl.get(h.ctl.suspends, 100) != 2 {
		t.Fatalf("suspends %d: the leftover was not frozen on the next problem", h.ctl.get(h.ctl.suspends, 100))
	}
}

// leftoverFrozen: claude (100) did not close politely, then the helper
// stopped, so the leftover was frozen (fail closed).
func leftoverFrozen(t *testing.T, h *harness, blk *fakeBlocker) {
	t.Helper()
	h.polite.mu.Lock()
	h.polite.remain[100] = true
	h.polite.mu.Unlock()
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.waitPolite("claude", 1)
	before := h.ctl.get(h.ctl.suspends, 100)
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusStopped })
	h.run(scanFast)
	if n := h.ctl.get(h.ctl.suspends, 100); n != before+1 {
		t.Fatalf("setup: suspends %d, want %d", n, before+1)
	}
}

// D6 (findings r1 I1): what a polite close asked is never terminated, also
// once it was frozen again because the cut was in doubt: not by a quit
// "close", not by a later close of the group (the close timer), not by the
// quit settle of the freeze journal.
func TestPoliteLeftoverNeverTerminated(t *testing.T) {
	t.Run("quit close", func(t *testing.T) {
		blk := &fakeBlocker{}
		p := tunnelMode(pathGroup("claude", claudeExe))
		p.OnQuit = settings.OnQuitClose
		h := newHarness(t, p, withBlocker(blk))
		h.tbl.set(proc(100, claudeExe))
		cutByTunnelLoss(t, h)
		leftoverFrozen(t, h, blk)
		blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusOK })
		h.m.QuitBlocks()
		if n := h.ctl.get(h.ctl.closes, 100); n != 0 {
			t.Fatalf("terminated %d times after it was asked to close", n)
		}
	})
	t.Run("close timer", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze), withBlocker(blk))
		h.tbl.set(proc(100, claudeExe))
		cutByTunnelLoss(t, h)
		leftoverFrozen(t, h, blk)
		// A new process re-arms the group; without a cut its close is the
		// stage 2 one.
		h.tbl.add(kid(102, `C:\Apps\Claude\resources\helper.exe`))
		h.run(2 * time.Minute)
		if h.ctl.get(h.ctl.closes, 102) != 1 {
			t.Fatalf("setup: the new process was not closed (closes %d)", h.ctl.get(h.ctl.closes, 102))
		}
		if n := h.ctl.get(h.ctl.closes, 100); n != 0 {
			t.Fatalf("terminated %d times after it was asked to close", n)
		}
	})
}

// Findings r1 M1: a process whose resume failed is not asked to close and
// is not shown as asked (close_pending): it stays frozen and cut, and the
// next close of the group tries it again.
func TestPoliteFailedResumeNotAsked(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	if h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatal("setup: not frozen")
	}
	h.ctl.mu.Lock()
	h.ctl.failResume = map[int]error{100: errors.New("boom")}
	h.ctl.mu.Unlock()
	if err := h.m.CloseNow("claude"); err != nil {
		t.Fatal(err)
	}
	h.waitPolite("claude", 0)
	if n := len(h.polite.calls()); n != 0 {
		t.Fatalf("asked %v though its resume failed", h.polite.calls())
	}
	if frozen := h.m.d.Freezer.Frozen()["claude"]; len(frozen) != 1 {
		t.Fatalf("frozen %v, want it to stay frozen", frozen)
	}
	if g := h.group("claude"); g.Apps[0].Status == StatusClosePending || g.Apps[0].Status == StatusClosed {
		t.Fatalf("shown as asked: %+v", g)
	}
	h.ctl.mu.Lock()
	h.ctl.failResume = nil
	h.ctl.mu.Unlock()
	h.run(2 * time.Minute) // the close timer of the re-armed group
	h.waitPolite("claude", 1)
	if got := askedPIDs(h.polite.calls()[0]); !slices.Equal(got, []int{100}) {
		t.Fatalf("asked %v", got)
	}
	if h.ctl.get(h.ctl.closes, 100) != 0 {
		t.Fatal("terminated")
	}
}

// Findings r1 M1, quit: a process the quit's polite close could not resume
// is not asked, stays frozen and keeps the group's cut.
func TestQuitPoliteNotAskedKeepsCut(t *testing.T) {
	blk := &fakeBlocker{}
	p := onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze)
	p.OnQuit = settings.OnQuitClose
	h := newHarness(t, p, withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	h.ctl.mu.Lock()
	h.ctl.failResume = map[int]error{100: errors.New("boom")}
	h.ctl.mu.Unlock()
	h.m.QuitBlocks()
	if n := len(h.polite.calls()); n != 0 || h.ctl.get(h.ctl.closes, 100) != 0 {
		t.Fatalf("asked %v, terminated %d", h.polite.calls(), h.ctl.get(h.ctl.closes, 100))
	}
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut {
		t.Fatalf("the cut was lifted over a frozen process: %+v", bs)
	}
}
