package protect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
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
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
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

// T11-2: a command is allowed only while the rule's verdict is ok now.
func TestRunCheckNeedsCurrentOKVerdict(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.start() // the group is idle: no verdict yet
	d := h.m.RunCheck("claude")
	if d.Allowed || !d.Pending || d.Reason != "address_unverified" {
		t.Fatalf("idle group: %+v, want pending", d)
	}
	// The check asks for a probe of that group alone; a moment later it is ok.
	for i := 0; i < 20 && !h.m.RunCheck("claude").Allowed; i++ {
		h.run(250 * time.Millisecond)
	}
	if d := h.m.RunCheck("claude"); !d.Allowed {
		t.Fatalf("after the probe: %+v", d)
	}
	// A bad exit: not allowed, and not pending.
	h.tbl.set(proc(100, claudeExe))
	h.pr.setIP(PathSystem, homeIP)
	h.eng.set(func(s *engine.State) { s.Check.IPv4 = homeIP.String() })
	h.m.mu.Lock()
	h.m.stepAll(h.clk.Now(), fsm.Input{Kind: fsm.NetChange})
	h.m.mu.Unlock()
	h.waitState("claude", fsm.StateSuspect, 30*time.Second)
	if d := h.m.RunCheck("claude"); d.Allowed || d.Pending || d.Reason != "exit_not_allowed" {
		t.Fatalf("frozen group: %+v, want exit_not_allowed", d)
	}
	if _, err := h.m.StartRun(RunSpec{Group: "claude", Command: childExe, Root: proc(60, "").ID, CLI: proc(50, "").ID}); err == nil {
		t.Fatal("StartRun accepted a group whose exit is not allowed")
	}
}

func TestRunCheckTunnelOnlyNeedsTunnelCheckOK(t *testing.T) {
	h := runHarness(t)
	h.eng.set(func(s *engine.State) { s.Check.Status = engine.Unknown })
	h.run(scanSlow)
	if d := h.m.RunCheck(""); d.Allowed || !d.Pending {
		t.Fatalf("unknown tunnel check: %+v, want pending", d)
	}
	h.eng.set(func(s *engine.State) { s.Check.Status = engine.Bad })
	h.run(scanSlow)
	if d := h.m.RunCheck(""); d.Allowed || d.Pending || d.Reason != "exit_not_allowed" {
		t.Fatalf("bad tunnel check: %+v", d)
	}
}

// T11-3: a restarted daemon keeps a frozen run frozen until a fresh ok
// verdict, and keeps a running one protected.
func TestRunRestoredAfterRestartStaysFrozenUntilOK(t *testing.T) {
	dir := t.TempDir()
	jpath, rpath := filepath.Join(dir, "freezes.json"), filepath.Join(dir, "runs.json")
	files := func(ctl *fakeControl) hopt {
		return func(h *harness, d *Deps) {
			h.ctl, h.pc = ctl, ctl
			fz, err := freezer.New(ctl, jpath)
			if err != nil {
				t.Fatal(err)
			}
			d.Freezer, d.RunsPath = fz, rpath
		}
	}
	ctl1 := newControl()
	h := newHarness(t, tunnelMode(), files(ctl1))
	h.tbl.set(proc(50, cliExe), child(60, 50), child(61, 60))
	h.start()
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.waitState(hd.Group, fsm.StateSuspect, 15*time.Second)
	if ctl1.get(ctl1.suspends, 60) != 1 || ctl1.get(ctl1.suspends, 61) != 1 {
		t.Fatal("the run tree was not frozen")
	}
	h.stop() // the daemon goes away

	ctl2 := newControl()
	h2 := newHarness(t, tunnelMode(), files(ctl2))
	h2.tbl.set(proc(50, cliExe), child(60, 50), child(61, 60))
	gate := make(chan struct{})
	h2.setGate(gate)
	h2.start()
	g := h2.group(hd.Group)
	if g.State != fsm.StateSuspect {
		t.Fatalf("restored run %+v, want suspect", g)
	}
	h2.run(5 * time.Second)
	if n := ctl2.get(ctl2.resumes, 60) + ctl2.get(ctl2.resumes, 61); n != 0 {
		t.Fatalf("resumed %d without a verdict", n)
	}
	if st, err := h2.m.RunStatus(hd.ID); err != nil || st.Done {
		t.Fatalf("status after restart %+v %v", st, err)
	}
	h2.setGate(nil)
	close(gate)
	h2.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h2.run(time.Second)
	if ctl2.get(ctl2.resumes, 60) != 1 {
		t.Fatalf("resumes %d, want 1 after the ok verdict", ctl2.get(ctl2.resumes, 60))
	}
}

// T11-3: a run that was not frozen is still held after a restart.
func TestRunRestoredWhileRunningStaysProtected(t *testing.T) {
	dir := t.TempDir()
	rpath := filepath.Join(dir, "runs.json")
	with := func(h *harness, d *Deps) { d.RunsPath = rpath }
	h := newHarness(t, tunnelMode(), with)
	h.tbl.set(proc(50, cliExe), child(60, 50))
	h.start()
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h.stop()
	h2 := newHarness(t, tunnelMode(), with)
	h2.tbl.set(proc(50, cliExe), child(60, 50))
	h2.start()
	h2.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	if st, err := h2.m.RunStatus(hd.ID); err != nil || st.Done {
		t.Fatalf("status %+v %v", st, err)
	}
	h2.tbl.set(proc(50, cliExe)) // the command ends
	h2.run(scanSlow)
	if st, _ := h2.m.RunStatus(hd.ID); !st.Done {
		t.Fatalf("not finished: %+v", st)
	}
	if b, _ := os.ReadFile(rpath); strings.Contains(string(b), hd.ID) {
		t.Fatalf("a finished run is still in runs.json: %s", b)
	}
}

// T11-4: a run started from a protected terminal belongs to its run group.
func TestRunTreeBelongsToRunGroupOnly(t *testing.T) {
	term := proc(40, claudeExe)
	h := newHarness(t, tunnelMode(pathGroup("term", claudeExe)))
	cli := proc(50, cliExe)
	cli.PPID = 40
	kid := child(60, 50)
	h.own = match.Own{PIDs: []sysapi.ProcID{cli.ID}} // the CLI is Zatvor's own
	h.tbl.set(term, cli, kid)
	h.start()
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	if n := h.group("term").Apps[0].Procs; n != 1 {
		t.Fatalf("the terminal group holds %d processes, want 1 (the run child is not its)", n)
	}
	// The tunnel drops: the run child is frozen under its run group, and
	// closed by it (so the CLI exits 75), not by the terminal's group.
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.waitState(hd.Group, fsm.StateSuspect, 15*time.Second)
	h.run(61 * time.Second)
	if h.ctl.get(h.ctl.closes, 60) != 1 {
		t.Fatalf("closes of the child: %d", h.ctl.get(h.ctl.closes, 60))
	}
	h.tbl.set(term, cli)
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); !st.Done || !st.Closed {
		t.Fatalf("status %+v, want closed by the run group", st)
	}
}

// T11-6: children of a launcher that exited stay held.
func TestRunHoldsChildrenOfExitedLauncher(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	// The root exits; its child (created just before) is now an orphan whose
	// parent is gone, and a grandchild follows.
	kid := child(62, 60)
	kid.ID.Created = h.clk.Now().Add(-time.Second)
	h.tbl.set(proc(50, cliExe), kid)
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); st.Done {
		t.Fatal("the run ended while an orphaned child of the launcher runs")
	}
	if g := h.group(hd.Group); g.Apps[0].Procs != 1 {
		t.Fatalf("held processes %d, want 1", g.Apps[0].Procs)
	}
	// A process that reuses the exited root's PID long after is no child.
	late := child(63, 60)
	late.ID.Created = h.clk.Now().Add(time.Minute)
	h.tbl.set(proc(50, cliExe), kid, late)
	h.run(scanSlow)
	if g := h.group(hd.Group); g.Apps[0].Procs != 1 {
		t.Fatalf("held processes %d, want 1 (a late process is not a child)", g.Apps[0].Procs)
	}
	h.tbl.set(proc(50, cliExe))
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); !st.Done {
		t.Fatal("the run did not end when nothing was left")
	}
}

// M5: a run follows rule changes of its group.
func TestRunFollowsGroupRuleUpdate(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe), proc(50, cliExe), child(60, 50))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	hd, err := h.m.StartRun(spec(h, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	p := tunnelMode(pathGroup("claude", claudeExe))
	p.Groups[0].Rule = settings.Rule{Countries: []string{"DE"}} // the exit (NL) is no longer allowed
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateSuspect, 30*time.Second)
}

// M12: ids never collide.
func TestRunIDsAreUnique(t *testing.T) {
	h := runHarness(t)
	seen := map[string]bool{}
	for range 200 {
		id := h.m.newRunID()
		if seen[id] {
			t.Fatal("duplicate run id")
		}
		seen[id] = true
		h.m.runs[id] = &runRec{id: id}
	}
}
