package protect

import (
	"errors"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
)

const (
	cliExe   = `C:\Tools\zatvor.exe`
	childExe = `C:\Tools\curl.exe`
)

func child(pid, ppid int) ptable.Proc {
	p := proc(pid, childExe)
	p.PPID = ppid
	return p
}

// runHarness has a CLI (pid 50) and its child (pid 60) in the table, in
// tunnel mode and connected.
func runHarness(t *testing.T) *harness {
	h := newHarness(t, tunnelMode())
	h.tbl.set(proc(50, cliExe), child(60, 50))
	h.start()
	return h
}

func spec(h *harness, group string) RunSpec {
	return RunSpec{Group: group, Command: childExe, Root: proc(60, "").ID, CLI: proc(50, "").ID}
}

func TestStartRunProtectsTreeAndFinishesWhenChildExits(t *testing.T) {
	h := runHarness(t)
	if d := h.m.RunCheck(""); !d.Allowed {
		t.Fatalf("check: %+v", d)
	}
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	if hd.Group != "run:"+hd.ID {
		t.Fatalf("handle %+v", hd)
	}
	h.tbl.add(child(61, 60)) // a grandchild
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	if g := h.group(hd.Group); len(g.Apps) != 1 || g.Apps[0].Procs != 2 || g.Name != "run: curl.exe" {
		t.Fatalf("group %+v", g)
	}
	// Not in settings: nothing was saved, the configured list is empty.
	if len(h.saved) != 0 {
		t.Fatal("a run group was persisted")
	}
	h.tbl.set(proc(50, cliExe)) // the whole tree exits
	h.run(scanSlow)
	st, err := h.m.RunStatus(hd.ID)
	if err != nil || !st.Done || st.Closed {
		t.Fatalf("status %+v %v", st, err)
	}
	for _, g := range h.m.View().Groups {
		if g.ID == hd.Group {
			t.Fatal("the group is still listed")
		}
	}
}

func TestRunGroupRemovedWhenCLIGone(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h.tbl.set(child(60, 50)) // the CLI is gone, the child runs on
	h.run(scanSlow)
	st, _ := h.m.RunStatus(hd.ID)
	if !st.Done || st.Closed {
		t.Fatalf("status %+v", st)
	}
	if h.ctl.get(h.ctl.suspends, 60) != 0 {
		t.Fatal("the child was frozen")
	}
}

func TestRunFrozenGroupNotResumedWhenCLIGoneThenClosed(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.waitState(hd.Group, fsm.StateSuspect, 15*time.Second)
	h.tbl.set(child(60, 50)) // the CLI vanishes while the child is frozen
	h.run(10 * time.Second)
	if h.ctl.get(h.ctl.resumes, 60) != 0 {
		t.Fatal("a frozen run was resumed because its CLI vanished")
	}
	if st, _ := h.m.RunStatus(hd.ID); st.Done {
		t.Fatalf("finished while frozen: %+v", st)
	}
	h.run(60 * time.Second) // the close timer
	if h.ctl.get(h.ctl.closes, 60) != 1 {
		t.Fatalf("closes %d, want 1", h.ctl.get(h.ctl.closes, 60))
	}
	h.tbl.set() // closed: gone
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); !st.Done || !st.Closed {
		t.Fatalf("status %+v, want done and closed", st)
	}
}

func TestStartRunRefuses(t *testing.T) {
	h := runHarness(t)
	var pe *Error
	// Not a child of the CLI.
	s := spec(h, "")
	s.CLI = proc(40, "").ID
	h.tbl.add(proc(40, cliExe))
	if _, err := h.m.StartRun(s); !errors.As(err, &pe) || pe.Code != CodeBadRun {
		t.Fatalf("not a child: %v", err)
	}
	// Creation time differs (PID reuse).
	s = spec(h, "")
	s.Root.Created = s.Root.Created.Add(time.Second)
	if _, err := h.m.StartRun(s); !errors.As(err, &pe) || pe.Code != CodeBadRun {
		t.Fatalf("reused pid: %v", err)
	}
	// Unknown group; tunnel down without a group.
	if _, err := h.m.StartRun(spec(h, "nope")); !errors.As(err, &pe) || pe.Code != CodeRunNotAllowed {
		t.Fatalf("unknown group: %v", err)
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.run(scanSlow)
	if d := h.m.RunCheck(""); d.Allowed || d.Reason != "tunnel_only_needs_tunnel" {
		t.Fatalf("tunnel down: %+v", d)
	}
}

func TestRunCheckNamedGroupAndPause(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe))).start()
	if d := h.m.RunCheck("claude"); !d.Allowed {
		t.Fatalf("by id: %+v", d)
	}
	if d := h.m.RunCheck("CLAUDE"); !d.Allowed {
		t.Fatalf("by name: %+v", d)
	}
	if err := h.m.Pause(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if d := h.m.RunCheck("claude"); d.Allowed || d.Reason != "protection_paused" {
		t.Fatalf("paused: %+v", d)
	}
}
