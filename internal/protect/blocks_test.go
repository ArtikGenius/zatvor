package protect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	hrules "github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ---- the pure part ----

func TestDesiredBlocks(t *testing.T) {
	got := desiredBlocks([]blockGroup{
		{ID: "a", Level: hrules.LevelCut, Paths: []string{`C:\B\x.exe`, `c:\b\X.EXE`, `C:\A\y.exe`, `/usr/bin/z`, `C:\A\..\w.exe`, ""}},
		{ID: "b", Level: hrules.LevelNone, Paths: []string{`C:\n.exe`}},
		{ID: "c", Level: hrules.LevelProxyOnly, Paths: nil},
	}, []uint16{10801, 0, 10803, 10801})
	want := []sysapi.BlockRule{
		{Group: "a", Level: hrules.LevelCut, Paths: []string{`C:\A\y.exe`, `C:\B\x.exe`}, DenyLoopbackPorts: []uint16{10801, 10803}},
		{Group: "c", Level: hrules.LevelProxyOnly, Paths: []string{}},
	}
	if !equalBlocks(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if err := hrules.Validate(got); err != nil {
		t.Fatalf("the helper would refuse it: %v", err)
	}
	if got := desiredBlocks(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("empty: %#v, want an empty set (never nil)", got)
	}
	many := make([]string, hrules.MaxPathsPerGroup+5)
	for i := range many {
		many[i] = fmt.Sprintf(`C:\p\%03d.exe`, i)
	}
	if got := desiredBlocks([]blockGroup{{ID: "m", Level: hrules.LevelCut, Paths: many}}, nil); len(got[0].Paths) != hrules.MaxPathsPerGroup {
		t.Fatalf("%d paths, want the cap", len(got[0].Paths))
	}
}

func TestCatalogExePaths(t *testing.T) {
	a := catalog.App{Paths: []string{`%LOCALAPPDATA%\AnthropicClaude`, `%USERPROFILE%\.local\bin\claude.exe`, `%ProgramFiles%\WindowsApps\X_*\x.exe`, `%NOPE%\y.exe`}}
	env := func(k string) string {
		return map[string]string{"LOCALAPPDATA": `C:\U\AppData\Local`, "USERPROFILE": `C:\U`, "ProgramFiles": `C:\PF`}[k]
	}
	var asked []string
	got := catalogExePaths(a, env, func(p string) bool { asked = append(asked, p); return true })
	if len(got) != 1 || got[0] != `C:\U\.local\bin\claude.exe` {
		t.Fatalf("got %v (asked %v)", got, asked)
	}
	if got := catalogExePaths(a, env, func(string) bool { return false }); len(got) != 0 {
		t.Fatalf("a missing file was kept: %v", got)
	}
}

// ---- fake helper ----

type setCall struct {
	at time.Time
	bs []sysapi.BlockRule
}

type fakeBlocker struct {
	mu        sync.Mutex
	h         *harness
	state     string
	sets      []setCall
	resets    [][]int
	failSet   error
	failReset error
	unreset   []int // what ResetConns reports as not fully reset (IPv6)
	held      []sysapi.BlockRule
	readErr   error
	reads     int
	elev      sysapi.ProcessControl // Elevated(); nil: none
}

func (f *fakeBlocker) SetBlocks(_ context.Context, bs []sysapi.BlockRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, setCall{at: f.h.clk.Now(), bs: slices.Clone(bs)})
	var parts []string
	for _, r := range bs {
		parts = append(parts, r.Group+"="+string(r.Level))
	}
	f.h.ctl.log("set:" + strings.Join(parts, ","))
	return f.failSet
}

func (f *fakeBlocker) ResetConns(_ context.Context, pids []int) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resets = append(f.resets, slices.Clone(pids))
	f.h.ctl.log("reset")
	if f.failReset != nil {
		return nil, f.failReset
	}
	var left []int
	for _, p := range f.unreset {
		if slices.Contains(pids, p) {
			left = append(left, p)
		}
	}
	return left, nil
}

func (f *fakeBlocker) HeldBlocks(context.Context) ([]sysapi.BlockRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return slices.Clone(f.held), f.readErr
}

func (f *fakeBlocker) Elevated() sysapi.ProcessControl {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.elev == nil {
		return nil
	}
	return f.elev
}

func (f *fakeBlocker) Status() sysapi.HelperStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sysapi.HelperStatus{State: f.state}
}

func (f *fakeBlocker) set(fn func(*fakeBlocker)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

// last is the last set sent; ok false when none was.
func (f *fakeBlocker) last() ([]sysapi.BlockRule, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) == 0 {
		return nil, false
	}
	return f.sets[len(f.sets)-1].bs, true
}

func (f *fakeBlocker) allSets() []setCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sets)
}

// levelIn is group id's level in bs ("none" when absent).
func levelIn(bs []sysapi.BlockRule, id string) hrules.Level {
	return ruleOf(bs, id).Level
}

func (c *fakeControl) log(s string) { c.mu.Lock(); c.calls = append(c.calls, s); c.mu.Unlock() }
func (c *fakeControl) callLog() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func withBlocker(f *fakeBlocker) hopt {
	return func(h *harness, d *Deps) {
		f.h = h
		if f.state == "" {
			f.state = sysapi.StatusOK
		}
		d.Blocker = f
	}
}

func onProblem(p settings.Protection, v string) settings.Protection { p.OnProblem = v; return p }

// cutByTunnelLoss brings claude (pid 100) to ok in tunnel mode, then drops
// the tunnel: the group goes suspect at once.
func cutByTunnelLoss(t *testing.T, h *harness) {
	t.Helper()
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.m.EngineChanged()
	h.settle()
	if g := h.group("claude"); g.State != fsm.StateSuspect {
		t.Fatalf("not suspect after the tunnel loss: %+v", g)
	}
}

func indexOf(calls []string, pred func(string) bool) int { return slices.IndexFunc(calls, pred) }

// ---- the manager ----

// D1 block+freeze: the cut is confirmed (set, then reset) before anything
// is suspended.
func TestBadVerdictCutsBeforeFreeze(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze), withBlocker(blk))
	h.eng.set(func(s *engine.State) { s.Ports.Mixed, s.Ports.DevTools = 10801, 10803 })
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	calls := h.ctl.callLog()
	set := indexOf(calls, func(c string) bool { return c == "set:claude=cut" })
	reset := -1 // the first reset after the cut (proxy-only reset earlier)
	if set >= 0 {
		if i := indexOf(calls[set:], func(c string) bool { return c == "reset" }); i >= 0 {
			reset = set + i
		}
	}
	susp := indexOf(calls, func(c string) bool { return c == "suspend" })
	if set < 0 || reset < 0 || susp < 0 || !(set < reset && reset < susp) {
		t.Fatalf("calls %v: want set(cut) < reset < suspend", calls)
	}
	bs, _ := blk.last()
	r := ruleOf(bs, "claude")
	if !slices.Equal(r.Paths, []string{claudeExe}) || !slices.Equal(r.DenyLoopbackPorts, []uint16{10801, 10803}) {
		t.Fatalf("cut rule %+v", r)
	}
	if blk.resets[0][0] != 100 {
		t.Fatalf("resets %v", blk.resets)
	}
	if g := h.group("claude"); g.Isolation != "cut+frozen" || g.Level != "cut" || g.CloseAt == nil {
		t.Fatalf("view %+v: want cut+frozen with the close timer", g)
	}
}

// D1 block: the network is cut, nothing is frozen or closed.
func TestBlockModeNoFreezeNoClose(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk)) // OnProblem "" reads "block"
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	h.run(10 * time.Minute)
	if n := h.ctl.get(h.ctl.suspends, 100); n != 0 {
		t.Fatalf("suspended %d times in block mode", n)
	}
	if n := h.ctl.get(h.ctl.closes, 100); n != 0 {
		t.Fatalf("terminated %d times in block mode", n)
	}
	g := h.group("claude")
	if g.State != fsm.StateSuspect || g.Isolation != "cut" || g.CloseAt != nil || g.Kept || g.Apps[0].Status != StatusCut {
		t.Fatalf("view %+v", g)
	}
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut {
		t.Fatalf("last set %+v", bs)
	}
	if len(h.history("cut")) != 1 || len(h.history("frozen")) != 0 {
		t.Fatalf("history: cut %v frozen %v", h.history("cut"), h.history("frozen"))
	}
}

// D1 step 3: a cut that fails freezes at once, and the view says why.
func TestHelperFailFallsBackToFreeze(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	blk.set(func(f *fakeBlocker) { f.failSet = errors.New("wfp: no") })
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.m.EngineChanged()
	h.settle() // no time passes
	if n := h.ctl.get(h.ctl.suspends, 100); n != 1 {
		t.Fatalf("suspends %d, want 1 at once", n)
	}
	g := h.group("claude")
	if g.CutError != cutErrFailed || g.Isolation != "frozen" || g.CloseAt == nil {
		t.Fatalf("view %+v", g)
	}
	// A reset that fails counts the same.
	blk2 := &fakeBlocker{failReset: sysapi.ErrHelperUnavailable}
	h2 := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk2))
	h2.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h2)
	if n := h2.ctl.get(h2.ctl.suspends, 100); n != 1 || h2.group("claude").CutError != cutErrUnavailable {
		t.Fatalf("reset failure: suspends %d view %+v", n, h2.group("claude"))
	}
	// A helper that is not running: frozen too, and said so.
	blk3 := &fakeBlocker{state: sysapi.StatusStopped}
	h3 := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk3))
	h3.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h3)
	if n := h3.ctl.get(h3.ctl.suspends, 100); n != 1 || h3.group("claude").CutError != cutErrUnavailable || len(blk3.allSets()) != 0 {
		t.Fatalf("stopped helper: suspends %d view %+v sets %d", n, h3.group("claude"), len(blk3.allSets()))
	}
}

// D2: proxy-only for every group while protection is on in our proxy mode;
// none in the protection-only mode.
func TestProxyOnlyInTunnelMode(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	bs, _ := blk.last()
	if levelIn(bs, "claude") != hrules.LevelProxyOnly || levelIn(bs, "cursor") != hrules.LevelProxyOnly {
		t.Fatalf("tunnel mode: %+v", bs)
	}
	if r := ruleOf(bs, "cursor"); !slices.Equal(r.Paths, []string{cursorExe}) || len(r.DenyLoopbackPorts) != 0 {
		t.Fatalf("cursor rule %+v", r)
	}
	if g := h.group("claude"); g.Level != "proxy-only" || g.Apps[0].Status != StatusProxyOnly || g.Isolation != "" {
		t.Fatalf("view %+v", g)
	}
	n := len(blk.allSets())
	h.run(10 * time.Second)
	if len(blk.allSets()) != n {
		t.Fatal("an unchanged set was sent again")
	}
	p := protOnly(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe))
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if bs, _ := blk.last(); len(bs) != 0 {
		t.Fatalf("protection-only: %+v, want nothing blocked", bs)
	}
}

// D3: an image seen in a cut group's tree is in the cut by the next scan.
func TestNewTreePathAddedNextScan(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	const helperExe = `C:\Apps\Claude\resources\helper.exe`
	child := proc(101, helperExe)
	child.PPID = 100
	h.tbl.add(child)
	resets := len(blk.resets)
	h.run(scanFast)
	bs, _ := blk.last()
	if r := ruleOf(bs, "claude"); r.Level != hrules.LevelCut || !slices.Contains(r.Paths, helperExe) {
		t.Fatalf("after one scan: %+v", r)
	}
	if len(blk.resets) != resets+1 || !slices.Contains(blk.resets[len(blk.resets)-1], 101) {
		t.Fatalf("resets %v: the grown cut resets its connections", blk.resets)
	}
	if h.ctl.get(h.ctl.suspends, 101) != 0 {
		t.Fatal("the child was frozen in block mode")
	}
}

// D3: a tree matched only through its command line cannot be blocked by
// path; it is frozen even in block mode and the view says so.
func TestArgsOnlyFrozen(t *testing.T) {
	blk := &fakeBlocker{}
	grp := settings.Group{ID: "claude", Name: "claude", Rule: nlRule(),
		Apps: []settings.AppRef{{Path: claudeExe}, {Args: "claude-code"}}}
	h := newHarness(t, tunnelMode(grp), withBlocker(blk))
	node := proc(200, `C:\node\node.exe`)
	node.Cmdline = `node C:\npm\claude-code\cli.js`
	h.tbl.set(proc(100, claudeExe), node)
	cutByTunnelLoss(t, h)
	if h.ctl.get(h.ctl.suspends, 200) != 1 || h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatalf("suspends: node %d claude %d", h.ctl.get(h.ctl.suspends, 200), h.ctl.get(h.ctl.suspends, 100))
	}
	bs, _ := blk.last()
	if r := ruleOf(bs, "claude"); slices.Contains(r.Paths, `C:\node\node.exe`) {
		t.Fatalf("node.exe was blocked by path: %+v", r)
	}
	g := h.group("claude")
	if g.Apps[1].Status != StatusNotBlockableArgs || g.Apps[0].Status != StatusCut || g.Isolation != "cut+frozen" {
		t.Fatalf("view %+v", g)
	}
	h.run(10 * time.Minute)
	if h.ctl.get(h.ctl.closes, 200) != 0 {
		t.Fatal("block mode closed the args-only process")
	}
}

// The cut is lifted before anything is resumed.
func TestResumeLiftsCutFirst(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Connected })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	calls := h.ctl.callLog()
	susp := indexOf(calls, func(c string) bool { return c == "suspend" })
	lift, resume := -1, indexOf(calls, func(c string) bool { return c == "resume" })
	for i := susp + 1; susp >= 0 && i < len(calls); i++ {
		if calls[i] == "set:claude=proxy-only" {
			lift = i
			break
		}
	}
	if lift < 0 || resume < 0 || lift > resume {
		t.Fatalf("calls %v: want the lift before the resume", calls)
	}
	if g := h.group("claude"); g.Isolation != "" || g.Level != "proxy-only" {
		t.Fatalf("view %+v", g)
	}
}

// D4: on the user's quit OnQuit decides for the cut groups; every other
// block is lifted.
func TestQuitPolicies(t *testing.T) {
	for _, tc := range []struct {
		policy  string
		keep    bool // KeepFrozen
		cut     bool // claude still cut afterwards
		closed  int
		suspend int
	}{
		{settings.OnQuitKeep, false, true, 0, 0},
		{settings.OnQuitResume, false, false, 0, 0},
		{settings.OnQuitClose, false, false, 0, 0}, // polite (D6): nothing frozen or terminated
		{settings.OnQuitClose, true, true, 0, 0},
	} {
		t.Run(fmt.Sprintf("%s keep=%v", tc.policy, tc.keep), func(t *testing.T) {
			blk := &fakeBlocker{}
			p := tunnelMode(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe))
			p.OnQuit, p.KeepFrozen = tc.policy, tc.keep
			h := newHarness(t, p, withBlocker(blk))
			h.tbl.set(proc(100, claudeExe))
			cutByTunnelLoss(t, h)
			if bs, _ := blk.last(); levelIn(bs, "cursor") != hrules.LevelProxyOnly {
				t.Fatalf("setup: %+v", bs)
			}
			h.m.QuitBlocks()
			bs, _ := blk.last()
			if got := levelIn(bs, "claude") == hrules.LevelCut; got != tc.cut || levelIn(bs, "cursor") != hrules.LevelNone {
				t.Fatalf("after quit: %+v", bs)
			}
			if h.ctl.get(h.ctl.closes, 100) != tc.closed || h.ctl.get(h.ctl.suspends, 100) != tc.suspend {
				t.Fatalf("closes %d suspends %d", h.ctl.get(h.ctl.closes, 100), h.ctl.get(h.ctl.suspends, 100))
			}
			if asked := len(h.polite.calls()) > 0; asked != (tc.policy == settings.OnQuitClose && !tc.keep) {
				t.Fatalf("polite close asked %v", h.polite.calls())
			}
			n := len(blk.allSets())
			h.run(5 * time.Second)
			if len(blk.allSets()) != n {
				t.Fatal("a set was sent after the quit")
			}
		})
	}
}

// D4, K11: a cut the helper still holds from before a crash stays until a
// fresh ok verdict.
func TestAdoptKeepsCut(t *testing.T) {
	blk := &fakeBlocker{held: []sysapi.BlockRule{{Group: "claude", Paths: []string{claudeExe}, Level: hrules.LevelCut}}}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	gate := make(chan struct{})
	h.setGate(gate)
	h.start()
	h.run(5 * time.Second)
	if blk.reads == 0 {
		t.Fatal("the held blocks were not read")
	}
	for _, c := range blk.allSets() {
		if levelIn(c.bs, "claude") != hrules.LevelCut {
			t.Fatalf("lifted before a fresh check: %+v", c.bs)
		}
	}
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Reason != "restart" || g.Isolation != "cut" {
		t.Fatalf("view %+v", g)
	}
	if h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatal("frozen in block mode")
	}
	h.setGate(nil)
	close(gate)
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelProxyOnly {
		t.Fatalf("after the fresh ok: %+v", bs)
	}
}

// Nothing is sent before the held blocks could be read.
func TestNoSetBeforeHeldRead(t *testing.T) {
	blk := &fakeBlocker{readErr: sysapi.ErrHelperUnavailable}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if n := len(blk.allSets()); n != 0 {
		t.Fatalf("%d sets sent before the read", n)
	}
	blk.set(func(f *fakeBlocker) { f.readErr = nil })
	h.run(3 * time.Second)
	if bs, ok := blk.last(); !ok || levelIn(bs, "claude") != hrules.LevelProxyOnly {
		t.Fatalf("after the read: %+v", bs)
	}
}

// K14: a verdict of an older generation never lifts a cut.
func TestOldGenerationDoesNotLift(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	g1 := make(chan struct{})
	h.setGate(g1)
	h.net <- netwatch.Event{Kind: netwatch.KindSleep}
	h.settle()
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Isolation != "cut" {
		t.Fatalf("after sleep: %+v", g)
	}
	h.run(3 * time.Second) // a trouble probe is in flight, held
	h.m.mu.Lock()
	rounds := h.m.rounds
	h.m.mu.Unlock()
	h.net <- netwatch.Event{Kind: netwatch.KindWake}
	h.settle()
	g2 := make(chan struct{})
	h.setGate(g2)
	close(g1) // the old probe answers ok
	h.waitRounds(rounds + 1)
	h.settle()
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut || h.group("claude").Isolation != "cut" {
		t.Fatalf("an old-generation verdict lifted the cut: %+v", bs)
	}
	h.setGate(nil)
	close(g2)
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if bs, _ := blk.last(); len(bs) != 0 {
		t.Fatalf("after the fresh ok: %+v", bs)
	}
}

// Pausing protection lifts every block, proxy-only included.
func TestPausedOrOffLiftsAll(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe)), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	if err := h.m.Pause(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if bs, _ := blk.last(); len(bs) != 0 {
		t.Fatalf("paused: %+v", bs)
	}
	if g := h.group("claude"); g.Isolation != "" {
		t.Fatalf("view %+v", g)
	}
	h.m.Resume()
	h.settle()
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut || levelIn(bs, "cursor") != hrules.LevelProxyOnly {
		t.Fatalf("after the pause (tunnel still down): %+v", bs)
	}
	p := tunnelMode(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe))
	p.Enabled = false
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if bs, _ := blk.last(); len(bs) != 0 {
		t.Fatalf("off: %+v", bs)
	}
}

// Freeze (OnProblem "freeze") keeps stage 2: nothing is cut, but proxy-only
// stays (D2 does not depend on OnProblem).
func TestFreezeModeDoesNotCut(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemFreeze), withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	for _, c := range blk.allSets() {
		if levelIn(c.bs, "claude") == hrules.LevelCut {
			t.Fatalf("cut in freeze mode: %+v", c.bs)
		}
	}
	// The only reset is proxy-only's, when the group first got it: the
	// failed check resets nothing.
	calls := h.ctl.callLog()
	susp := indexOf(calls, func(c string) bool { return c == "suspend" })
	if h.ctl.get(h.ctl.suspends, 100) != 1 || len(blk.resets) > 1 || susp < 0 || slices.Contains(calls[susp:], "reset") {
		t.Fatalf("not frozen as in stage 2: calls %v resets %v", calls, blk.resets)
	}
	if g := h.group("claude"); g.CutError != "" || g.Isolation != "frozen" {
		t.Fatalf("view %+v", g)
	}
}

// Bypass detection (§7.8) is quiet for a process the kernel already holds
// at proxy-only.
func TestNoBypassUnderProxyOnly(t *testing.T) {
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.bypass = map[int]bool{100: true}
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(2 * bypassEvery)
	if g := h.group("claude"); g.Apps[0].Bypass || g.Apps[0].Status != StatusProxyOnly || len(h.history("leak")) != 0 {
		t.Fatalf("view %+v leaks %v", g, h.history("leak"))
	}
}

// D5: under proxy-only an env tool has no network unless dev-tool routing
// hands it our inbound; the view says so.
func TestNeedsDevToolsUnderProxyOnly(t *testing.T) {
	blk := &fakeBlocker{}
	cat := []catalog.App{{ID: "cli", Name: "CLI", Exe: []string{"cli.exe"}, Proxy: "env"}}
	grp := settings.Group{ID: "cli", Name: "cli", Rule: nlRule(), Apps: []settings.AppRef{{Catalog: "cli"}}}
	h := newHarness(t, tunnelMode(grp), withBlocker(blk), func(_ *harness, d *Deps) { d.Catalog = cat })
	h.tbl.set(proc(100, `C:\Tools\cli.exe`))
	h.start()
	h.waitState("cli", fsm.StateOK, 15*time.Second)
	if g := h.group("cli"); g.Apps[0].Status != StatusNeedsDevTools {
		t.Fatalf("dev tools off: %+v", g)
	}
	if bs, _ := blk.last(); !slices.Equal(ruleOf(bs, "cli").Paths, []string{`C:\Tools\cli.exe`}) {
		t.Fatalf("set %+v: the seen image is blocked", bs)
	}
	h.devOn.Store(true)
	h.run(3 * time.Second)
	if g := h.group("cli"); g.Apps[0].Status != StatusProxyOnly {
		t.Fatalf("dev tools on: %+v", g)
	}
}

// ---- coverage is per process and confirmed by the helper (fix round 1) ----

// kid is a process of image started by pid 100 (claude).
func kid(pid int, image string) ptable.Proc {
	p := proc(pid, image)
	p.PPID = 100
	return p
}

// blockCut brings claude (pid 100, plus extra) to a confirmed cut in block
// mode.
func blockCut(t *testing.T, blk *fakeBlocker, extra ...ptable.Proc) *harness {
	t.Helper()
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.tbl.set(append([]ptable.Proc{proc(100, claudeExe)}, extra...)...)
	cutByTunnelLoss(t, h)
	return h
}

// C1: once the helper fails after a confirmed cut, nothing is covered any
// more: a new child (and the rest of the group) is frozen at once, and the
// view no longer says "cut".
func TestHelperFailAfterCutFreezes(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk)
	if h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatal("setup: frozen in block mode")
	}
	blk.set(func(f *fakeBlocker) { f.failSet = errors.New("wfp: no") })
	h.tbl.add(kid(101, `C:\Apps\Claude\resources\helper.exe`))
	h.run(scanFast)
	if h.ctl.get(h.ctl.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("suspends: child %d claude %d, want both frozen", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 100))
	}
	g := h.group("claude")
	if g.CutError == "" || g.Isolation == "cut" || g.Apps[0].Status == StatusCut {
		t.Fatalf("view %+v", g)
	}
}

// C1: a helper that stops after the cut leaves nothing covered either.
func TestHelperStopAfterCutFreezes(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk)
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusStopped })
	h.run(scanFast)
	if h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("suspends %d, want frozen once the helper stopped", h.ctl.get(h.ctl.suspends, 100))
	}
	if g := h.group("claude"); g.Apps[0].Status == StatusCut || g.Isolation == "cut" {
		t.Fatalf("view %+v", g)
	}
}

// C1: a path cut off by the per-group cap is not covered: its process is
// frozen, and the view does not call it cut.
func TestTruncatedPathFrozen(t *testing.T) {
	blk := &fakeBlocker{}
	var kids []ptable.Proc
	for i := 0; i < hrules.MaxPathsPerGroup; i++ {
		kids = append(kids, kid(1000+i, fmt.Sprintf(`C:\Apps\Claude\a%03d.exe`, i))) // all sort before claude.exe
	}
	h := blockCut(t, blk, kids...)
	bs, _ := blk.last()
	if r := ruleOf(bs, "claude"); r.Level != hrules.LevelCut || slices.Contains(r.Paths, claudeExe) {
		t.Fatalf("setup: claude.exe should be past the cap: %d paths", len(r.Paths))
	}
	if h.ctl.get(h.ctl.suspends, 100) != 1 || h.ctl.get(h.ctl.suspends, 1000) != 0 {
		t.Fatalf("suspends: claude %d first child %d", h.ctl.get(h.ctl.suspends, 100), h.ctl.get(h.ctl.suspends, 1000))
	}
	if g := h.group("claude"); g.Apps[0].Status == StatusCut {
		t.Fatalf("view %+v", g)
	}
}

// C1: an image the helper cannot take (not a plain absolute path) or an
// unknown image is not covered: frozen in block mode.
func TestUnblockablePathFrozen(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk, kid(101, `C:\Apps\Claude\..\Claude\x.exe`), kid(102, ""))
	if h.ctl.get(h.ctl.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 102) != 1 || h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatalf("suspends: dotdot %d empty %d claude %d", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 102), h.ctl.get(h.ctl.suspends, 100))
	}
	if g := h.group("claude"); g.Apps[0].Status == StatusCut || g.Isolation != "cut+frozen" {
		t.Fatalf("view %+v", g)
	}
}

// I2: a grown cut whose reset fails does not cover the new process: it is
// frozen and the view says why; what was reset before stays covered.
func TestGrownCutResetFailFreezes(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk)
	blk.set(func(f *fakeBlocker) { f.failReset = errors.New("reset: no") })
	const helperExe = `C:\Apps\Claude\resources\helper.exe`
	h.tbl.add(kid(101, helperExe))
	h.run(scanFast)
	if bs, _ := blk.last(); !slices.Contains(ruleOf(bs, "claude").Paths, helperExe) {
		t.Fatalf("setup: the path was not added: %+v", bs)
	}
	if h.ctl.get(h.ctl.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatalf("suspends: child %d claude %d", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 100))
	}
	if g := h.group("claude"); g.CutError != cutErrFailed || g.Apps[0].Status == StatusCut {
		t.Fatalf("view %+v", g)
	}
}

// I1 (R6-1): a child whose image lies outside the root app's install
// directory never joins the paths; on a cut it is frozen even in block
// mode, and under proxy-only it is still checked for bypass.
func TestOutsideInstallDirNotBlocked(t *testing.T) {
	const gitExe = `C:\Program Files\Git\bin\git.exe`
	blk := &fakeBlocker{}
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
	h.bypass = map[int]bool{101: true}
	h.tbl.set(proc(100, claudeExe), kid(101, gitExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(2 * bypassEvery)
	bs, _ := blk.last()
	if r := ruleOf(bs, "claude"); r.Level != hrules.LevelProxyOnly || slices.Contains(r.Paths, gitExe) {
		t.Fatalf("proxy-only rule %+v", r)
	}
	if g := h.group("claude"); !g.Apps[0].Bypass || len(h.history("leak")) != 1 {
		t.Fatalf("git.exe was not bypass-checked: %+v leaks %v", g, h.history("leak"))
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.m.EngineChanged()
	h.settle()
	for _, c := range blk.allSets() {
		if slices.Contains(ruleOf(c.bs, "claude").Paths, gitExe) {
			t.Fatalf("git.exe sent to the helper: %+v", c.bs)
		}
	}
	if h.ctl.get(h.ctl.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatalf("suspends: git %d claude %d", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 100))
	}
	h.run(10 * time.Minute)
	if h.ctl.get(h.ctl.closes, 101) != 0 {
		t.Fatal("block mode closed the uncovered child")
	}
}

// I3: changing the group's apps during a cut keeps the paths of its running
// children in every set sent; nothing of it is frozen.
func TestAppChangeKeepsRunningPaths(t *testing.T) {
	const helperExe = `C:\Apps\Claude\resources\helper.exe`
	blk := &fakeBlocker{}
	h := blockCut(t, blk, kid(101, helperExe))
	n := len(blk.allSets())
	p := tunnelMode(settings.Group{ID: "claude", Name: "claude", Rule: nlRule(),
		Apps: []settings.AppRef{{Path: claudeExe}, {Path: cursorExe}}})
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	h.settle()
	h.run(scanFast)
	for _, c := range blk.allSets()[n:] {
		if r := ruleOf(c.bs, "claude"); r.Level == hrules.LevelCut && !slices.Contains(r.Paths, helperExe) {
			t.Fatalf("the child's path was dropped: %+v", r)
		}
	}
	if h.ctl.get(h.ctl.suspends, 101) != 0 || h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatalf("suspends: child %d claude %d", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 100))
	}
}

// M1: a command before the first scan sends nothing and reads nothing: a
// cut the helper holds is adopted with the group running, never lifted.
func TestNoPushBeforeBegin(t *testing.T) {
	blk := &fakeBlocker{held: []sysapi.BlockRule{{Group: "claude", Paths: []string{claudeExe}, Level: hrules.LevelCut}}}
	p := tunnelMode(pathGroup("claude", claudeExe))
	h := newHarness(t, p, withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	if blk.reads != 0 || len(blk.allSets()) != 0 {
		t.Fatalf("before begin: reads %d sets %d", blk.reads, len(blk.allSets()))
	}
	gate := make(chan struct{})
	h.setGate(gate)
	h.start()
	h.run(3 * time.Second)
	for _, c := range blk.allSets() {
		if levelIn(c.bs, "claude") != hrules.LevelCut {
			t.Fatalf("lifted before a fresh check: %+v", c.bs)
		}
	}
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Isolation != "cut" {
		t.Fatalf("view %+v", g)
	}
	h.setGate(nil)
	close(gate)
}

// M2: OnQuit "close" keeps the cut of a group a process of which survives
// the close: under a complete cut the polite close (D6) left it running,
// and nothing terminates it.
func TestQuitCloseKeepsCutForSurvivor(t *testing.T) {
	blk := &fakeBlocker{}
	p := tunnelMode(pathGroup("claude", claudeExe))
	p.OnQuit = settings.OnQuitClose
	h := newHarness(t, p, withBlocker(blk))
	h.polite.remain[100] = true // a "save?" prompt
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	h.m.QuitBlocks()
	if h.ctl.get(h.ctl.closes, 100) != 0 {
		t.Fatal("a process the polite close left was terminated")
	}
	if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelCut {
		t.Fatalf("the cut was lifted over a running process: %+v", bs)
	}
}

// ---- fix round 2 ----

// sameImage is a second claude.exe started at created (not a child).
func sameImage(pid int, created time.Time) ptable.Proc {
	p := proc(pid, claudeExe)
	p.ID.Created = created
	return p
}

func resetHas(blk *fakeBlocker, pid int) bool {
	blk.mu.Lock()
	defer blk.mu.Unlock()
	return slices.ContainsFunc(blk.resets, func(r []int) bool { return slices.Contains(r, pid) })
}

// Item 1: a process the cut's reset never reached is not covered by its
// path alone. One started before the cut was confirmed is reset on the scan
// that sees it (frozen if that reset fails); one started after the
// confirmation needs no reset.
func TestUnresetProcessNotCovered(t *testing.T) {
	t.Run("reset", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := blockCut(t, blk)
		h.tbl.add(sameImage(102, t0.Add(-time.Minute))) // older than the cut
		h.run(scanFast)
		if !resetHas(blk, 102) {
			t.Fatalf("resets %v: the old same-image process was never reset", blk.resets)
		}
		if h.ctl.get(h.ctl.suspends, 102) != 0 {
			t.Fatal("frozen although its reset succeeded")
		}
		if g := h.group("claude"); g.Apps[0].Status != StatusCut || g.CutError != "" {
			t.Fatalf("view %+v", g)
		}
	})
	t.Run("reset fails", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := blockCut(t, blk)
		blk.set(func(f *fakeBlocker) { f.failReset = errors.New("reset: no") })
		h.tbl.add(sameImage(102, t0.Add(-time.Minute)))
		h.run(scanFast)
		if h.ctl.get(h.ctl.suspends, 102) != 1 || h.ctl.get(h.ctl.suspends, 100) != 0 {
			t.Fatalf("suspends: new %d claude %d", h.ctl.get(h.ctl.suspends, 102), h.ctl.get(h.ctl.suspends, 100))
		}
		if g := h.group("claude"); g.CutError != cutErrFailed || g.Apps[0].Status == StatusCut {
			t.Fatalf("view %+v", g)
		}
	})
	t.Run("missed by the event's reset", func(t *testing.T) {
		// The cut comes from an event (sleep), on the last scan's picture: a
		// process that started after that scan is not in the reset. It is
		// never covered without a reset of its own.
		blk := &fakeBlocker{}
		h := newHarness(t, protOnly(pathGroup("claude", claudeExe)), withBlocker(blk))
		h.tbl.set(proc(100, claudeExe))
		h.start()
		h.waitState("claude", fsm.StateOK, 15*time.Second)
		h.setGate(make(chan struct{})) // no verdict ends the cut
		h.tbl.add(sameImage(102, h.clk.Now()))
		h.net <- netwatch.Event{Kind: netwatch.KindSleep}
		h.settle()
		if g := h.group("claude"); g.Isolation != "cut" {
			t.Fatalf("setup: %+v", g)
		}
		if resetHas(blk, 102) {
			t.Fatal("setup: the event's reset already saw it")
		}
		blk.set(func(f *fakeBlocker) { f.failReset = errors.New("reset: no") })
		h.run(scanFast)
		if h.ctl.get(h.ctl.suspends, 102) != 1 {
			t.Fatalf("suspends %d: a process never reset was covered", h.ctl.get(h.ctl.suspends, 102))
		}
	})
	t.Run("started after the cut", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := blockCut(t, blk)
		blk.set(func(f *fakeBlocker) { f.failReset = errors.New("reset: no") })
		h.clk.Advance(time.Second)
		h.tbl.add(sameImage(102, h.clk.Now()))
		h.run(scanFast)
		if h.ctl.get(h.ctl.suspends, 102) != 0 || resetHas(blk, 102) {
			t.Fatalf("suspends %d resets %v: a process started under the cut needs no reset", h.ctl.get(h.ctl.suspends, 102), blk.resets)
		}
		if g := h.group("claude"); g.Apps[0].Status != StatusCut {
			t.Fatalf("view %+v", g)
		}
	})
	t.Run("unknown creation time", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := blockCut(t, blk)
		blk.set(func(f *fakeBlocker) { f.failReset = errors.New("reset: no") })
		h.tbl.add(sameImage(102, time.Time{}))
		h.run(scanFast)
		if h.ctl.get(h.ctl.suspends, 102) != 1 {
			t.Fatalf("suspends %d: an unknown start time is no proof", h.ctl.get(h.ctl.suspends, 102))
		}
	})
}

// testEnv is a Windows environment for broadDir.
func testEnv(k string) string {
	return map[string]string{
		"ProgramFiles": `C:\Program Files`, "ProgramFiles(x86)": `C:\Program Files (x86)`, "ProgramW6432": `C:\Program Files`,
		"USERPROFILE": `C:\Users\artur`, "LOCALAPPDATA": `C:\Users\artur\AppData\Local`, "APPDATA": `C:\Users\artur\AppData\Roaming`,
		"TEMP": `C:\Users\artur\AppData\Local\Temp`, "TMP": `C:\Users\artur\AppData\Local\Temp`,
		"WINDIR": `C:\Windows`, "SystemDrive": `C:`,
	}[k]
}

// Item 2 (R6-4): the pure part.
func TestBroadDir(t *testing.T) {
	for dir, want := range map[string]bool{
		`c:\`: true, `d:\`: true, `\\srv\share\`: true, `\\?\c:\`: true,
		`c:\program files\`: true, `c:\program files (x86)\`: true, `c:\users\artur\`: true,
		`c:\users\artur\appdata\local\`: true, `c:\users\artur\appdata\roaming\`: true,
		`c:\users\artur\appdata\local\temp\`: true, `c:\users\`: true, `c:\program files\windowsapps\`: true,
		`c:\windows\`: true, `c:\windows\system32\`: true, `c:\windows\system32\wbem\`: true,
		`c:\program files\git\bin\`: false, `c:\users\artur\appdata\local\anthropicclaude\`: false,
		`\\srv\share\apps\`: false, `c:\apps\claude\`: false, `c:\tools\`: false,
	} {
		if got := broadDir(dir, testEnv); got != want {
			t.Errorf("broadDir(%q) = %v, want %v", dir, got, want)
		}
	}
	// Without the variables the users folder and Windows still count.
	none := func(string) string { return "" }
	if !broadDir(`c:\users\`, none) || !broadDir(`c:\windows\system32\`, none) || broadDir(`c:\apps\x\`, none) {
		t.Fatal("defaults without the environment")
	}
}

// Item 2 (R6-4): a root that lies directly in a broad folder admits only its
// own image to the paths; its other children are frozen on a cut in block
// mode. A narrow install folder still admits its children.
func TestBroadRootDirAdmitsOnlyRoot(t *testing.T) {
	for _, tc := range []struct {
		name     string
		app      settings.AppRef
		root     string
		child    string
		admitted bool
	}{
		{"exact path in Program Files", settings.AppRef{Path: `C:\Program Files\x.exe`}, `C:\Program Files\x.exe`, `C:\Program Files\Git\bin\git.exe`, false},
		{"exe in System32", settings.AppRef{Exe: "tool.exe"}, `C:\Windows\System32\tool.exe`, `C:\Windows\System32\conhost.exe`, false},
		{"drive root", settings.AppRef{Path: `C:\x.exe`}, `C:\x.exe`, `C:\tools\y.exe`, false},
		{"narrow folder", settings.AppRef{Path: claudeExe}, claudeExe, `C:\Apps\Claude\resources\helper.exe`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blk := &fakeBlocker{}
			grp := settings.Group{ID: "claude", Name: "claude", Rule: nlRule(), Apps: []settings.AppRef{tc.app}}
			h := newHarness(t, tunnelMode(grp), withBlocker(blk))
			h.m.sysEnv = testEnv
			h.tbl.set(proc(100, tc.root), kid(101, tc.child))
			cutByTunnelLoss(t, h)
			r := ruleOf(mustLast(t, blk), "claude")
			if r.Level != hrules.LevelCut || !slices.ContainsFunc(r.Paths, func(p string) bool { return strings.EqualFold(p, tc.root) }) {
				t.Fatalf("the root's image is not cut: %+v", r)
			}
			for _, c := range blk.allSets() {
				if got := slices.Contains(ruleOf(c.bs, "claude").Paths, tc.child); got && !tc.admitted {
					t.Fatalf("the child of a broad folder was sent: %+v", c.bs)
				}
			}
			if got := slices.Contains(r.Paths, tc.child); got != tc.admitted {
				t.Fatalf("child in paths %v, want %v: %+v", got, tc.admitted, r)
			}
			wantSusp := 1
			if tc.admitted {
				wantSusp = 0
			}
			if h.ctl.get(h.ctl.suspends, 101) != wantSusp || h.ctl.get(h.ctl.suspends, 100) != 0 {
				t.Fatalf("suspends: child %d root %d", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 100))
			}
		})
	}
}

func mustLast(t *testing.T, blk *fakeBlocker) []sysapi.BlockRule {
	t.Helper()
	bs, ok := blk.last()
	if !ok {
		t.Fatal("no set was sent")
	}
	return bs
}

// helperHiccup cuts claude in block mode, lets one set fail while a child
// appears (both freeze), then lets the helper work again.
func helperHiccup(t *testing.T, p settings.Protection) (*harness, *fakeBlocker) {
	t.Helper()
	blk := &fakeBlocker{}
	h := newHarness(t, p, withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	blk.set(func(f *fakeBlocker) { f.failSet = errors.New("wfp: no") })
	h.tbl.add(kid(101, `C:\Apps\Claude\resources\helper.exe`))
	h.run(scanFast)
	if h.ctl.get(h.ctl.suspends, 101) != 1 || h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("setup: suspends child %d claude %d", h.ctl.get(h.ctl.suspends, 101), h.ctl.get(h.ctl.suspends, 100))
	}
	if h.group("claude").CutError == "" {
		t.Fatal("setup: no cut error")
	}
	blk.set(func(f *fakeBlocker) { f.failSet = nil })
	h.run(2 * time.Second)
	return h, blk
}

// Item 3: with OnProblem "block", what was frozen while the cut was in
// doubt is resumed once the cut covers it again (its connections reset),
// and nothing is closed automatically.
func TestBlockModeThawsAfterHelperRecovers(t *testing.T) {
	h, blk := helperHiccup(t, tunnelMode(pathGroup("claude", claudeExe)))
	// After the doubt nothing the helper held is trusted: claude.exe, reset
	// at the first cut, is reset again before it is resumed.
	blk.mu.Lock()
	last := blk.resets[len(blk.resets)-1]
	n := len(blk.resets)
	blk.mu.Unlock()
	if n < 2 || !slices.Contains(last, 100) || !slices.Contains(last, 101) {
		t.Fatalf("resets %v", blk.resets)
	}
	if h.ctl.get(h.ctl.resumes, 100) != 1 || h.ctl.get(h.ctl.resumes, 101) != 1 {
		t.Fatalf("resumes: claude %d child %d", h.ctl.get(h.ctl.resumes, 100), h.ctl.get(h.ctl.resumes, 101))
	}
	g := h.group("claude")
	if g.State != fsm.StateSuspect || g.Isolation != "cut" || g.CloseAt != nil || g.Apps[0].Status != StatusCut {
		t.Fatalf("view %+v", g)
	}
	h.run(10 * time.Minute)
	if h.ctl.get(h.ctl.closes, 100) != 0 || h.ctl.get(h.ctl.closes, 101) != 0 {
		t.Fatal("closed in block mode after the helper recovered")
	}
}

// Item 3: an args-only process stays frozen after the recovery: no cut
// covers it.
func TestBlockModeThawKeepsArgsOnlyFrozen(t *testing.T) {
	blk := &fakeBlocker{}
	grp := settings.Group{ID: "claude", Name: "claude", Rule: nlRule(),
		Apps: []settings.AppRef{{Path: claudeExe}, {Args: "claude-code"}}}
	h := newHarness(t, tunnelMode(grp), withBlocker(blk))
	node := proc(200, `C:\node\node.exe`)
	node.Cmdline = `node C:\npm\claude-code\cli.js`
	h.tbl.set(proc(100, claudeExe), node)
	cutByTunnelLoss(t, h)
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusStopped })
	h.run(scanFast)
	blk.set(func(f *fakeBlocker) { f.state = sysapi.StatusOK })
	h.run(2 * time.Second)
	if h.ctl.get(h.ctl.resumes, 100) != 1 || h.ctl.get(h.ctl.resumes, 200) != 0 {
		t.Fatalf("resumes: claude %d node %d", h.ctl.get(h.ctl.resumes, 100), h.ctl.get(h.ctl.resumes, 200))
	}
	if g := h.group("claude"); g.Isolation != "cut+frozen" {
		t.Fatalf("view %+v", g)
	}
}

// Item 3: "block+freeze" keeps stage 2 after the recovery: frozen, with the
// close timer.
func TestBlockFreezeStaysFrozenAfterRecovery(t *testing.T) {
	h, _ := helperHiccup(t, onProblem(tunnelMode(pathGroup("claude", claudeExe)), settings.OnProblemBlockFreeze))
	if h.ctl.get(h.ctl.resumes, 100) != 0 || h.ctl.get(h.ctl.resumes, 101) != 0 {
		t.Fatal("resumed under block+freeze")
	}
	if g := h.group("claude"); g.Isolation != "cut+frozen" || g.CloseAt == nil {
		t.Fatalf("view %+v", g)
	}
}

// Item 4: the cut error goes once the cut is complete again.
func TestCutErrorClearsOnRecovery(t *testing.T) {
	blk := &fakeBlocker{}
	h := blockCut(t, blk)
	blk.set(func(f *fakeBlocker) { f.failReset = errors.New("reset: no") })
	h.tbl.add(kid(101, `C:\Apps\Claude\resources\helper.exe`))
	h.run(scanFast)
	if h.group("claude").CutError != cutErrFailed {
		t.Fatalf("setup: %+v", h.group("claude"))
	}
	blk.set(func(f *fakeBlocker) { f.failReset = nil })
	h.run(2 * time.Second)
	if g := h.group("claude"); g.CutError != "" || g.Isolation != "cut" {
		t.Fatalf("view %+v", g)
	}
}

// Item 5: OnQuit "close" looks at the processes as they are at the quit,
// not at the last scan: one started since is closed with the group (its
// path joins the cut and it is reset first, so the close is polite), and
// one that does not close keeps the cut.
func TestQuitCloseSeesLateProcess(t *testing.T) {
	for _, failing := range []bool{false, true} {
		t.Run(fmt.Sprintf("late stays %v", failing), func(t *testing.T) {
			blk := &fakeBlocker{}
			p := tunnelMode(pathGroup("claude", claudeExe))
			p.OnQuit = settings.OnQuitClose
			h := newHarness(t, p, withBlocker(blk))
			h.tbl.set(proc(100, claudeExe))
			cutByTunnelLoss(t, h)
			h.polite.remain[102] = failing
			h.tbl.add(kid(102, `C:\Apps\Claude\resources\late.exe`)) // no scan sees it
			h.m.QuitBlocks()
			if asked := h.polite.calls(); len(asked) != 1 || len(asked[0]) != 2 {
				t.Fatalf("polite close asked %v, want claude and the late process", asked)
			}
			cut := levelIn(mustLast(t, blk), "claude") == hrules.LevelCut
			if failing {
				if !cut {
					t.Fatal("the cut was lifted over a process that started after the last scan")
				}
				return
			}
			if cut || h.ctl.get(h.ctl.closes, 102) != 0 || h.ctl.get(h.ctl.closes, 100) != 0 {
				t.Fatalf("cut %v closes: late %d claude %d", cut, h.ctl.get(h.ctl.closes, 102), h.ctl.get(h.ctl.closes, 100))
			}
		})
	}
}

// Item 5: a failed snapshot at the quit proves nothing: the cut stays.
func TestQuitCloseSnapshotFailsKeepsCut(t *testing.T) {
	blk := &fakeBlocker{}
	p := tunnelMode(pathGroup("claude", claudeExe))
	p.OnQuit = settings.OnQuitClose
	h := newHarness(t, p, withBlocker(blk))
	h.tbl.set(proc(100, claudeExe))
	cutByTunnelLoss(t, h)
	h.tbl.mu.Lock()
	h.tbl.fail = 1
	h.tbl.mu.Unlock()
	h.m.QuitBlocks()
	if levelIn(mustLast(t, blk), "claude") != hrules.LevelCut {
		t.Fatal("the cut was lifted without a fresh look at the processes")
	}
}

// ---- final review ----

func resetCount(blk *fakeBlocker, pid int) int {
	blk.mu.Lock()
	defer blk.mu.Unlock()
	n := 0
	for _, r := range blk.resets {
		if slices.Contains(r, pid) {
			n++
		}
	}
	return n
}

// I2a: a process that keeps a connection the helper cannot reset (IPv6) is
// not covered by the cut: in block mode it is frozen, and it is covered
// (and thawed) only once a later reset reaches all of its connections.
func TestUnresetIPv6NotCovered(t *testing.T) {
	blk := &fakeBlocker{unreset: []int{100}}
	h := blockCut(t, blk)
	if !resetHas(blk, 100) {
		t.Fatalf("resets %v: never asked", blk.resets)
	}
	if h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("suspends %d: a process with an IPv6 connection was covered", h.ctl.get(h.ctl.suspends, 100))
	}
	if g := h.group("claude"); g.Apps[0].Status == StatusCut || g.Isolation != "cut+frozen" {
		t.Fatalf("view %+v", g)
	}
	n := resetCount(blk, 100)
	h.run(scanFast)
	if resetCount(blk, 100) > n+1 {
		t.Fatalf("reset %d times in one fast scan period: retries are spaced", resetCount(blk, 100)-n)
	}
	blk.set(func(f *fakeBlocker) { f.unreset = nil }) // the IPv6 connection ended
	h.run(2 * unresetRetry)
	if g := h.group("claude"); g.Apps[0].Status != StatusCut || g.Isolation != "cut" {
		t.Fatalf("after a full reset: view %+v", g)
	}
	if h.ctl.get(h.ctl.resumes, 100) == 0 {
		t.Fatal("not thawed once covered")
	}
}

// I2b: proxy-only, when first confirmed for a group, resets the existing
// connections of its processes, and covers (spares bypass detection) only
// a process whose connections were all reset.
func TestProxyOnlyResetsExisting(t *testing.T) {
	t.Run("reset", func(t *testing.T) {
		blk := &fakeBlocker{}
		h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
		h.tbl.set(proc(100, claudeExe))
		h.start()
		h.waitState("claude", fsm.StateOK, 15*time.Second)
		if bs, _ := blk.last(); levelIn(bs, "claude") != hrules.LevelProxyOnly {
			t.Fatalf("setup: %+v", bs)
		}
		if !resetHas(blk, 100) {
			t.Fatalf("resets %v: the connections from before proxy-only were kept", blk.resets)
		}
		n := resetCount(blk, 100)
		h.run(10 * time.Second)
		if resetCount(blk, 100) != n {
			t.Fatal("a covered process was reset again")
		}
		if g := h.group("claude"); g.Apps[0].Status != StatusProxyOnly {
			t.Fatalf("view %+v", g)
		}
	})
	t.Run("unreset is bypass-checked", func(t *testing.T) {
		blk := &fakeBlocker{unreset: []int{100}}
		h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), withBlocker(blk))
		h.bypass = map[int]bool{100: true}
		h.tbl.set(proc(100, claudeExe))
		h.start()
		h.run(2 * bypassEvery)
		if g := h.group("claude"); !g.Apps[0].Bypass || len(h.history("leak")) == 0 {
			t.Fatalf("an uncovered process escaped bypass detection: %+v leaks %v", g, h.history("leak"))
		}
	})
}

// I3: nothing in Zatvor's own install directory is ever sent to the helper,
// neither from the configuration nor from the processes seen.
func TestOwnInstallDirNeverBlocked(t *testing.T) {
	const ownDir = `C:\Program Files\Zatvor`
	const ownSub = ownDir + `\tools\tool.exe`
	blk := &fakeBlocker{}
	grp := settings.Group{ID: "claude", Name: "claude", Rule: nlRule(),
		Apps: []settings.AppRef{{Path: claudeExe}, {Path: ownDir + `\zatvord.exe`}, {Path: ownSub}}}
	h := newHarness(t, tunnelMode(grp), withBlocker(blk), func(h *harness, _ *Deps) { h.own.InstallDir = ownDir })
	h.tbl.set(proc(100, claudeExe), proc(200, ownSub))
	cutByTunnelLoss(t, h)
	sets := blk.allSets()
	if len(sets) == 0 {
		t.Fatal("setup: nothing sent")
	}
	for _, c := range sets {
		r := ruleOf(c.bs, "claude")
		for _, p := range r.Paths {
			if strings.HasPrefix(strings.ToLower(p), strings.ToLower(ownDir)+`\`) {
				t.Fatalf("own path sent to the helper: %+v", r)
			}
		}
	}
	if bs, _ := blk.last(); !slices.Equal(ruleOf(bs, "claude").Paths, []string{claudeExe}) {
		t.Fatalf("set %+v", bs)
	}
}
