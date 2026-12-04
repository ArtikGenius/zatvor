package protect

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/probe"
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

// T11-10: the CLI vanishing does not end a run: it is protected until its
// processes are gone.
func TestRunGroupRemovedWhenCLIGone(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h.tbl.set(child(60, 50)) // the CLI is gone, the child runs on
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); st.Done {
		t.Fatalf("the run ended with its CLI while its process runs: %+v", st)
	}
	// Still protected: a bad exit now freezes it.
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.waitState(hd.Group, fsm.StateSuspect, 15*time.Second)
	if h.ctl.get(h.ctl.suspends, 60) != 1 {
		t.Fatal("the orphaned run is not protected")
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Connected })
	h.waitState(hd.Group, fsm.StateOK, 30*time.Second)
	h.tbl.set() // the child exits: now the group is removed
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); !st.Done || st.Closed {
		t.Fatalf("status %+v", st)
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

// T11-6, T11-8: children of a launcher that exited stay held, when they were
// created before it exited; one created after is no child of it, and the
// handle of the exited process is released one scan after its exit.
func TestRunHoldsChildrenOfExitedLauncher(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	root := proc(60, "").ID
	exit := h.clk.Now().Add(time.Second)
	h.holds.exitAt(root, exit)
	// The root exits; its child, created before that, outlives it. A process
	// that names the root's PID as parent but was created after the exit is
	// a stranger (the PID was reused), and so are its children.
	kid := child(62, 60)
	kid.ID.Created = exit.Add(-500 * time.Millisecond)
	stranger := child(63, 60)
	stranger.ID.Created = exit.Add(time.Second)
	strangerKid := child(64, 63)
	strangerKid.ID.Created = exit.Add(2 * time.Second)
	h.tbl.set(proc(50, cliExe), kid, stranger, strangerKid)
	h.run(2 * scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); st.Done {
		t.Fatal("the run ended while an orphaned child of the launcher runs")
	}
	if g := h.group(hd.Group); g.Apps[0].Procs != 1 {
		t.Fatalf("held processes %d, want 1 (the stranger and its child are not the run's)", g.Apps[0].Procs)
	}
	opened, closed := h.holds.counts()
	if opened < 2 || closed < 1 {
		t.Fatalf("holds opened %d, closed %d: the exited root's handle was not released", opened, closed)
	}
	h.tbl.set(proc(50, cliExe))
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); !st.Done {
		t.Fatal("the run did not end when nothing was left")
	}
	if o, c := h.holds.counts(); o != c {
		t.Fatalf("holds opened %d, closed %d: a handle leaked", o, c)
	}
}

// Without a hold nothing is adopted from an exited process (fail closed to
// strangers): the OS cannot prove the PID was not reused.
func TestRunAdoptsNothingWithoutHold(t *testing.T) {
	h := runHarness(t)
	h.holds.denied = true
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	kid := child(62, 60)
	kid.ID.Created = h.clk.Now().Add(-time.Second)
	h.tbl.set(proc(50, cliExe), kid)
	h.run(scanSlow)
	if st, _ := h.m.RunStatus(hd.ID); !st.Done {
		t.Fatal("a child of a process that could not be held was adopted")
	}
}

// T11-9: a run's address checks (a --wait poll every 500 ms against a group
// whose verdict stays unknown) are throttled to one scoped round per group per
// scopedEvery and never reduce the other groups' regular rounds.
func TestScopedRoundsAreThrottledAndDoNotStarveRegularOnes(t *testing.T) {
	measure := func(poll bool) (regular, scoped int) {
		other := settings.Group{ID: "other", Name: "other", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
		h := newHarness(t, protOnly(pathGroup("busy", claudeExe), other))
		h.pr.setTrace("claude.ai", &probe.TraceResult{Status: probe.StatusUnknown}) // other: unknown for ever
		h.tbl.set(proc(100, claudeExe))
		h.start()
		h.waitState("busy", fsm.StateOK, 15*time.Second)
		h.m.mu.Lock()
		reg0, sc0 := h.m.regularRounds, h.m.scopedRounds
		h.m.mu.Unlock()
		for i := 0; i < 120; i++ { // 30 s of fake time
			if poll && i%2 == 0 {
				h.m.RunCheck("other") // pending: the group is idle and unknown
				h.settle()
			}
			h.run(250 * time.Millisecond)
		}
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.regularRounds - reg0, h.m.scopedRounds - sc0
	}
	quiet, _ := measure(false)
	busy, scoped := measure(true)
	if quiet < 4 {
		t.Fatalf("quiet baseline made only %d regular rounds", quiet)
	}
	if busy < quiet {
		t.Fatalf("regular rounds fell from %d to %d while a run polled", quiet, busy)
	}
	if scoped == 0 || scoped > 30/2+1 {
		t.Fatalf("%d scoped rounds in 30 s, want between 1 and %d (one per %v)", scoped, 30/2+1, scopedEvery)
	}
}

// T11-10 (N5): a run whose record is lost is adopted into an orphan group
// that stays frozen, is visible, and closes per the timer.
func TestLostRunRecordIsAdoptedIntoOrphanGroup(t *testing.T) {
	dir := t.TempDir()
	jpath := filepath.Join(dir, "freezes.json")
	ctl := newControl()
	a := child(60, 50)
	prev, err := freezer.New(ctl, jpath)
	if err != nil {
		t.Fatal(err)
	}
	if fr, _ := prev.Freeze("run:lost", []ptable.Proc{a}); len(fr) != 1 {
		t.Fatal("setup freeze")
	}
	ctl2 := newControl()
	h := newHarness(t, tunnelMode(), func(h *harness, d *Deps) {
		h.ctl, h.pc = ctl2, ctl2
		fz, err := freezer.New(ctl2, jpath)
		if err != nil {
			t.Fatal(err)
		}
		d.Freezer = fz
		d.RunsPath = filepath.Join(dir, "runs.json") // missing: the record is lost
	})
	h.tbl.set(proc(50, cliExe), a)
	h.start()
	g := h.group("run:lost")
	if g.State != fsm.StateSuspect || g.Apps[0].Procs != 1 {
		t.Fatalf("orphan group %+v, want suspect holding the process", g)
	}
	h.run(10 * time.Second)
	if ctl2.get(ctl2.resumes, 60) != 0 {
		t.Fatal("resumed without a verdict")
	}
	h.run(60 * time.Second)
	if ctl2.get(ctl2.closes, 60) != 1 {
		t.Fatalf("closes %d, want 1 after the close timer", ctl2.get(ctl2.closes, 60))
	}
}

// N6: the closed flag is in runs.json as soon as it is set.
func TestClosedFlagIsPersistedWhenSet(t *testing.T) {
	rpath := filepath.Join(t.TempDir(), "runs.json")
	h := newHarness(t, tunnelMode(), func(h *harness, d *Deps) { d.RunsPath = rpath })
	h.tbl.set(proc(50, cliExe), child(60, 50))
	h.start()
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.waitState(hd.Group, fsm.StateSuspect, 15*time.Second)
	h.run(61 * time.Second)
	b, _ := os.ReadFile(rpath)
	if !strings.Contains(string(b), `"closed": true`) {
		t.Fatalf("runs.json after the close: %s", b)
	}
}

// N7: trimming never drops a live process (the root included).
func TestTrackTrimmingKeepsLiveEntries(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	g := h.m.find(hd.Group)
	root := g.run.tracked[0]
	now := h.clk.Now()
	var procs []ptable.Proc
	for i := range maxTracked + 50 { // dead entries first, then live ones
		id := sysapi.ProcID{PID: 100000 + i, Created: t0.Add(-time.Hour)}
		g.run.tracked = append(g.run.tracked, match.Seen{ID: id, At: now})
		if i%2 == 1 {
			procs = append(procs, ptable.Proc{ID: id, PPID: 1})
		}
	}
	procs = append(procs, proc(60, childExe))
	procs[len(procs)-1].PPID = 50
	h.m.track(g, now, procs, nil)
	if !slices.ContainsFunc(g.run.tracked, func(s match.Seen) bool { return s.ID == root.ID }) {
		t.Fatal("the live root was trimmed away")
	}
	for _, p := range procs {
		if !slices.ContainsFunc(g.run.tracked, func(s match.Seen) bool { return s.ID == p.ID }) {
			t.Fatalf("live entry %d was trimmed", p.ID.PID)
		}
	}
	if len(g.run.tracked) > maxTracked+len(procs) {
		t.Fatalf("tracked %d, not trimmed", len(g.run.tracked))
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

// slowScopedHarness: "fast" is a running group, "slow" an idle catalog group
// whose traces never answer within 10 s, so every scoped round of it runs
// into the timeout (T11-11).
func slowScopedHarness(t *testing.T, slow bool) *harness {
	t.Helper()
	other := settings.Group{ID: "slow", Name: "slow", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(pathGroup("fast", cursorExe), other))
	h.pr.setTrace("claude.ai", &probe.TraceResult{Status: probe.StatusUnknown})
	if slow {
		h.slowTraces("claude.ai", 10*time.Second)
	}
	h.tbl.set(proc(100, cursorExe))
	h.start()
	h.waitState("fast", fsm.StateOK, 15*time.Second)
	return h
}

// T11-11: a scoped round that runs into the 10 s probe timeout does not hold
// another group's regular rounds back.
func TestSlowScopedRoundDoesNotDelayRegularRounds(t *testing.T) {
	measure := func(poll bool) int {
		h := slowScopedHarness(t, true)
		h.m.mu.Lock()
		reg0 := h.m.regularRounds
		h.m.mu.Unlock()
		for i := 0; i < 240; i++ { // 60 s of fake time
			if poll && i%2 == 0 {
				h.m.RunCheck("slow") // a --wait poll
				h.settle()
			}
			h.clk.Advance(250 * time.Millisecond)
			time.Sleep(3 * time.Millisecond) // the loop and the probe goroutines run
			h.settle()
		}
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.regularRounds - reg0
	}
	quiet := measure(false)
	busy := measure(true)
	if quiet < 8 {
		t.Fatalf("quiet baseline made only %d regular rounds in 60 s", quiet)
	}
	if busy < quiet-1 {
		t.Fatalf("regular rounds fell from %d to %d while a slow scoped round ran", quiet, busy)
	}
}

// T11-11: a scoped round in flight (and a request waiting) never makes the
// loop wake sooner than the floor.
func TestNextWakeDoesNotSpinWhileScopedRoundInFlight(t *testing.T) {
	h := slowScopedHarness(t, false)
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	now := h.clk.Now()
	h.m.nextScan = now.Add(scanSlow)
	h.m.nextProbe = now.Add(ipEveryOnly)
	g := h.m.find("slow")
	g.scopedFlight = true
	h.m.wantGroups["slow"] = true
	if w := h.m.nextWake(now); w.Sub(now) < scanSlow {
		t.Fatalf("woke in %v with a scoped round in flight, want %v", w.Sub(now), scanSlow)
	}
	// A request that is due, but a scan sooner than the floor away, still
	// cannot make the loop spin.
	g.scopedFlight = false
	g.scopedAt = now.Add(-time.Hour)
	h.m.nextScan = now
	if w := h.m.nextWake(now); w.Sub(now) < wakeFloor {
		t.Fatalf("woke in %v, floor is %v", w.Sub(now), wakeFloor)
	}
}

// T11-11: repeated requests follow the trouble cadence: 2 s for the first
// minute, then 10 s.
func TestScopedCadenceStepsToTroubleSlow(t *testing.T) {
	h := slowScopedHarness(t, false)
	count := func(d time.Duration) int {
		h.m.mu.Lock()
		s0 := h.m.scopedRounds
		h.m.mu.Unlock()
		for i := 0; i < int(d/(250*time.Millisecond)); i++ {
			h.m.RunCheck("slow")
			h.settle() // the loop has seen the request before the clock moves
			h.run(250 * time.Millisecond)
		}
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.scopedRounds - s0
	}
	first := count(troubleFastFor)
	if first < 20 || first > 31 {
		t.Fatalf("%d scoped rounds in the first minute, want about 30 (every %v)", first, scopedEvery)
	}
	later := count(100 * time.Second)
	if later < 8 || later > 12 {
		t.Fatalf("%d scoped rounds in the next 100 s, want about 10 (every %v)", later, troubleSlow)
	}
}

// T11-11: an exit is noticed only when the scan's own snapshot has lost the
// process too; otherwise its orphans would be looked for in a view that still
// lists the parent, and the handle released before they are collected.
func TestRunNoticesExitOnlyWhenSnapshotLostTheProcess(t *testing.T) {
	h := runHarness(t)
	hd, err := h.m.StartRun(spec(h, ""))
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(hd.Group, fsm.StateOK, 15*time.Second)
	root := proc(60, "")
	h.tbl.set(proc(50, cliExe)) // the root has exited now, the older snapshot below still lists it
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	g := h.m.find(hd.Group)
	now := h.clk.Now()
	if ex := h.m.syncHolds(g, now, []ptable.Proc{proc(50, cliExe), root}); len(ex) != 0 {
		t.Fatalf("exit noticed from a snapshot that still lists the process: %+v", ex)
	}
	if ex := h.m.syncHolds(g, now, []ptable.Proc{proc(50, cliExe)}); len(ex) != 1 || ex[0].ID != root.ID {
		t.Fatalf("exit not collected once the snapshot lost the process: %+v", ex)
	}
}
