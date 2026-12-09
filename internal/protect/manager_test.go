package protect

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

func tunnelMode(groups ...settings.Group) settings.Protection {
	p := protOnly(groups...)
	p.Mode = settings.ModeTunnel
	return p
}

// okState brings the harness to all groups ok and returns it.
func (h *harness) waitState(id string, want fsm.State, within time.Duration) {
	h.t.Helper()
	for left := within; ; left -= 50 * time.Millisecond {
		if h.group(id).State == want {
			return
		}
		if left <= 0 {
			h.t.Fatalf("group %s: state %s, want %s", id, h.group(id).State, want)
		}
		h.run(50 * time.Millisecond)
	}
}

func TestTunnelDownFreezesWithinOneScan(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatal("frozen while ok")
	}
	h.eng.set(func(s *engine.State) { s.Phase = engine.Degraded })
	h.run(scanSlow) // one scan period while ok
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Reason != "tunnel_down" {
		t.Fatalf("after one scan: %+v", g)
	}
	if h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("suspends %d, want 1", h.ctl.get(h.ctl.suspends, 100))
	}
	if fr := h.history("frozen"); len(fr) != 1 || len(fr[0].Apps) == 0 {
		t.Fatalf("frozen history %+v, want one event with apps", fr)
	}
}

// Spec §7 (our modes): tunnel loss freezes without polling. The daemon
// passes every engine event on (EngineChanged); the manager scans at once,
// so the freeze comes with the event, not with the next 2 s scan.
func TestEngineChangedFreezesAtOnce(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(3 * time.Second) // the slow cadence: the next scan is up to 2 s away
	h.eng.set(func(s *engine.State) { s.Phase = engine.Disconnected })
	h.m.EngineChanged()
	h.settle() // no time passes
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Reason != "tunnel_down" {
		t.Fatalf("after the engine event: %+v", g)
	}
	if n := h.ctl.get(h.ctl.suspends, 100); n != 1 {
		t.Fatalf("suspends %d at the engine event, want 1", n)
	}
}

func TestNewProcessFrozenWithin250ms(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.run(scanFast)
	if h.group("claude").State != fsm.StateSuspect || h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("setup: %+v", h.group("claude"))
	}
	child := proc(101, claudeExe)
	h.tbl.add(child)
	h.run(scanFast)
	if n := h.ctl.get(h.ctl.suspends, 101); n != 1 {
		t.Fatalf("new process suspends %d after 250 ms, want 1", n)
	}
	if n := h.ctl.get(h.ctl.suspends, 100); n != 1 {
		t.Fatalf("old process suspended %d times, want 1", n)
	}
}

func TestScanCadence(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(3 * time.Second) // settle into the slow cadence
	n := h.tbl.count()
	h.run(10 * time.Second)
	if got := h.tbl.count() - n; got < 4 || got > 6 {
		t.Fatalf("all ok: %d snapshots in 10 s, want 5 (every 2 s)", got)
	}
	h.pr.setIP(PathSystem, homeIP) // the group goes bad
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
	n = h.tbl.count()
	h.run(10 * time.Second)
	if got := h.tbl.count() - n; got < 38 || got > 42 {
		t.Fatalf("not ok: %d snapshots in 10 s, want 40 (every 250 ms)", got)
	}
}

func TestGroupsIndependent(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	claude := settings.Group{ID: "claude", Name: "Claude", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	cursor := settings.Group{ID: "cursor", Name: "Cursor", Apps: []settings.AppRef{{Catalog: "cursor"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(claude, cursor))
	h.pr.trace["claude.ai"] = probe.TraceResult{IP: homeIP, Loc: "RU", Status: probe.StatusOK}
	h.tbl.set(proc(100, `C:\Users\u\AppData\Local\AnthropicClaude\app-1\claude.exe`), proc(200, `C:\Users\u\AppData\Local\Programs\cursor\Cursor.exe`))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
	h.waitState("cursor", fsm.StateOK, 15*time.Second)
	if h.ctl.get(h.ctl.suspends, 200) != 0 || h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatal("the cursor group was touched by the claude group's trace")
	}
}

func TestRestartAdoptsAndWaits(t *testing.T) {
	dir := t.TempDir()
	jpath := filepath.Join(dir, "freezes.json")
	ctl := newControl()
	a, b := proc(100, claudeExe), proc(101, claudeExe)
	b.PPID = 100
	// The previous run froze both processes and crashed.
	prev, err := freezer.New(ctl, jpath)
	if err != nil {
		t.Fatal(err)
	}
	if fr, _ := prev.Freeze("claude", []ptable.Proc{a, b}); len(fr) != 2 {
		t.Fatalf("setup freeze: %v", fr)
	}
	// A third entry names a PID that is now another process (creation time
	// differs): alive must drop it, never resume it.
	reused := proc(102, `C:\Other\other.exe`)
	stale := reused
	stale.ID.Created = stale.ID.Created.Add(-time.Minute)
	if fr, _ := prev.Freeze("claude", []ptable.Proc{stale}); len(fr) != 1 {
		t.Fatal("setup stale")
	}
	ctl2 := newControl()
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)), func(h *harness, d *Deps) {
		h.ctl, h.pc = ctl2, ctl2
		fz, err := freezer.New(ctl2, jpath)
		if err != nil {
			t.Fatal(err)
		}
		d.Freezer = fz
	})
	gate := make(chan struct{})
	h.setGate(gate) // the first probe hangs
	h.tbl.set(a, b, reused)
	h.start()
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Reason != "restart" {
		t.Fatalf("after adopt: %+v", g)
	}
	h.run(5 * time.Second)
	if ctl2.get(ctl2.resumes, 100)+ctl2.get(ctl2.resumes, 101) != 0 {
		t.Fatal("resumed before a probe of the new generation")
	}
	if ctl2.get(ctl2.suspends, 100)+ctl2.get(ctl2.suspends, 101) != 0 {
		t.Fatal("an adopted process was suspended a second time")
	}
	h.setGate(nil)
	close(gate) // probes answer ok now
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(5 * time.Second)
	for _, pid := range []int{100, 101} {
		if n := ctl2.get(ctl2.resumes, pid); n != 1 {
			t.Fatalf("pid %d resumed %d times, want exactly 1", pid, n)
		}
	}
	if n := ctl2.get(ctl2.resumes, 102); n != 0 {
		t.Fatalf("a reused PID was resumed %d times", n)
	}
}

func TestSleepFreezesWakeWaits(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	// Probes are held from now on: the machine is asleep.
	g1 := make(chan struct{})
	h.setGate(g1)
	h.net <- netwatch.Event{Kind: netwatch.KindSleep}
	h.settle()
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Reason != "sleep" || h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatalf("after sleep: %+v", g)
	}
	// A probe started before the wake must not resume the group.
	h.run(3 * time.Second) // a trouble probe is now in flight, held
	h.m.mu.Lock()
	inflight, rounds := h.m.inflight, h.m.rounds
	h.m.mu.Unlock()
	if inflight == 0 {
		t.Fatal("setup: no probe in flight across the wake")
	}
	h.net <- netwatch.Event{Kind: netwatch.KindWake}
	h.settle()
	g2 := make(chan struct{})
	h.setGate(g2) // the probe the wake asks for is held too
	close(g1)     // the old probe answers ok
	h.waitRounds(rounds + 1)
	h.settle()
	if g := h.group("claude"); g.State != fsm.StateSuspect {
		t.Fatalf("an old-generation probe resumed the group: %+v", g)
	}
	if h.ctl.get(h.ctl.resumes, 100) != 0 {
		t.Fatal("resumed by a stale probe")
	}
	h.setGate(nil)
	close(g2)
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if h.ctl.get(h.ctl.resumes, 100) != 1 {
		t.Fatal("not resumed once after the fresh probe")
	}
}

func TestElevatedShownNotProtected(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	el := proc(100, claudeExe)
	el.Elevated = true
	h.tbl.set(el)
	h.start()
	h.run(scanFast)
	g := h.group("claude")
	if len(g.Apps) != 1 || g.Apps[0].Status != StatusElevated {
		t.Fatalf("apps %+v, want elevated", g.Apps)
	}
	if h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatal("an elevated process was acted on")
	}
}

func TestBypassShownNotProtected(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe)))
	h.bypass = map[int]bool{100: true}
	h.tbl.set(proc(100, claudeExe), proc(200, cursorExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(bypassEvery)
	if a := h.group("claude").Apps; len(a) != 1 || a[0].Status != StatusBypass {
		t.Fatalf("claude apps %+v, want bypass", a)
	}
	if a := h.group("cursor").Apps; len(a) != 1 || a[0].Status != StatusRunning {
		t.Fatalf("cursor apps %+v, want running", a)
	}
	if lk := h.history("leak"); len(lk) != 1 || lk[0].Reason != "bypass" {
		t.Fatalf("leak history %+v", lk)
	}
	// Not in system-proxy mode: never shown.
	h2 := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h2.bypass = map[int]bool{100: true}
	h2.tbl.set(proc(100, claudeExe))
	h2.start()
	h2.waitState("claude", fsm.StateOK, 15*time.Second)
	h2.run(bypassEvery)
	if a := h2.group("claude").Apps; a[0].Status != StatusRunning {
		t.Fatalf("protection-only without a loopback proxy: %+v", a)
	}
}

func TestProtectionOnlyUsesClaudeSettingsProxy(t *testing.T) {
	cc := settings.Group{ID: "cc", Name: "Claude Code", Apps: []settings.AppRef{{Catalog: "claude-code"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(cc))
	cdir := filepath.Join(h.dir, ".claude")
	if err := os.MkdirAll(cdir, 0o700); err != nil {
		t.Fatal(err)
	}
	sp := filepath.Join(cdir, "settings.json")
	body := []byte(`{"env":{"HTTPS_PROXY":"http://127.0.0.1:18443"},"model":"x"}`)
	if err := os.WriteFile(sp, body, 0o600); err != nil {
		t.Fatal(err)
	}
	st0, _ := os.Stat(sp)
	node := proc(300, `C:\Program Files\nodejs\node.exe`)
	node.Cmdline = `node C:\Users\u\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`
	h.tbl.set(node)
	h.start()
	h.waitState("cc", fsm.StateOK, 15*time.Second)
	found := false
	for _, p := range h.pr.usedPaths() {
		if p.Kind == PathEnv && p.URL == "http://127.0.0.1:18443" {
			found = true
		}
		if p.Kind != PathEnv {
			t.Fatalf("a %s path was used for Claude Code", p.Kind)
		}
	}
	if !found {
		t.Fatalf("paths %+v: the settings proxy was not used", h.pr.usedPaths())
	}
	got, _ := os.ReadFile(sp)
	st1, _ := os.Stat(sp)
	if !bytes.Equal(got, body) || !st1.ModTime().Equal(st0.ModTime()) {
		t.Fatal("~/.claude/settings.json was written")
	}
	// Without the file: the user environment, else direct.
	if p := envPath("claude-code", t.TempDir(), func(k string) string {
		if k == "HTTPS_PROXY" {
			return "http://127.0.0.1:9"
		}
		return ""
	}, PathSpec{Kind: PathDirect}); p != (PathSpec{Kind: PathEnv, URL: "http://127.0.0.1:9"}) {
		t.Fatalf("user env: %+v", p)
	}
	if p := envPath("codex", t.TempDir(), func(string) string { return "" }, PathSpec{Kind: PathDirect}); p.Kind != PathDirect {
		t.Fatalf("nothing set: %+v", p)
	}
}

// syncBuf is a goroutine-safe log buffer for the Recorder.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestSafeModeFreezesNothing(t *testing.T) {
	var log syncBuf
	rec := sysapi.NewRecorder(&log)
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), func(h *harness, _ *Deps) { h.pc = rec })
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	// A PID that exists nowhere: the Recorder never opens it anyway.
	h.tbl.set(proc(999999, claudeExe))
	h.start()
	h.run(scanFast)
	if g := h.group("claude"); g.State != fsm.StateSuspect {
		t.Fatalf("view %+v, want suspect", g)
	}
	if !strings.Contains(log.String(), `"op":"proc.suspend"`) {
		t.Fatalf("recorder log %q lacks proc.suspend", log.String())
	}
}

func TestUndoRestoresPrevious(t *testing.T) {
	p1 := protOnly(pathGroup("claude", claudeExe))
	h := newHarness(t, p1)
	h.start()
	if h.m.View().CanUndo {
		t.Fatal("undo offered before any change")
	}
	p2 := protOnly(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe))
	if err := h.m.Configure(p2); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if len(h.m.View().Groups) != 2 || !h.m.View().CanUndo {
		t.Fatalf("after configure: %+v", h.m.View())
	}
	if err := h.m.Undo(); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if v := h.m.View(); len(v.Groups) != 1 || v.CanUndo {
		t.Fatalf("after undo: %+v", v)
	}
	if last := h.saved[len(h.saved)-1]; len(last.Groups) != 1 || last.Groups[0].ID != "claude" {
		t.Fatalf("saved after undo: %+v", last)
	}
	if err := h.m.Undo(); !errors.Is(err, ErrNothingToUndo) {
		t.Fatalf("second undo: %v", err)
	}
}

func TestConfigureValidates(t *testing.T) {
	h := newHarness(t, protOnly())
	bad := []settings.Protection{
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Catalog: "no-such-app"}}, Rule: nlRule()}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Catalog: "claude", Exe: "x.exe"}}, Rule: nlRule()}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Path: `C:\a.exe`, Exe: "a.exe"}}, Rule: nlRule()}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{}}, Rule: nlRule()}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Exe: "a.exe", Args: "--x"}}, Rule: nlRule()}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Path: `C:\a.exe`, Args: "--x"}}, Rule: nlRule()}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Exe: "a.exe"}}, Rule: settings.Rule{CIDRs: []string{"10.0.0.0/33"}}}),
		protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Exe: "a.exe"}}, Rule: settings.Rule{Countries: []string{"Netherlands"}}}),
	}
	codes := []string{CodeBadApp, CodeBadApp, CodeBadApp, CodeBadApp, CodeBadApp, CodeBadApp, CodeBadRule, CodeBadRule}
	for i, p := range bad {
		err := h.m.Configure(p)
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != codes[i] {
			t.Errorf("case %d: %v, want %s", i, err, codes[i])
		}
	}
	if len(h.saved) != 0 {
		t.Fatal("an invalid configuration was saved")
	}
	ok := protOnly(settings.Group{ID: "g", Apps: []settings.AppRef{{Exe: "a.exe"}, {Path: `C:\b.exe`}, {Args: "serve"}},
		Rule: settings.Rule{Countries: []string{"nl"}, CIDRs: []string{"203.0.113.0/24", "2001:db8::/32"}}})
	if err := Validate(ok); err != nil {
		t.Fatalf("valid: %v", err)
	}
}

func TestValidateOnQuit(t *testing.T) {
	for _, v := range []string{"", "close", "keep", "resume"} {
		p := protOnly()
		p.OnQuit = v
		if err := Validate(p); err != nil {
			t.Errorf("onQuit %q: %v", v, err)
		}
	}
	p := protOnly()
	p.OnQuit = "explode"
	var pe *Error
	if err := Validate(p); !errors.As(err, &pe) || pe.Code != codeBadRequest {
		t.Fatalf("onQuit explode: %v", err)
	}
}

func TestValidateOnProblem(t *testing.T) {
	for _, v := range []string{"", "block", "block+freeze", "freeze"} {
		p := protOnly()
		p.OnProblem = v
		if err := Validate(p); err != nil {
			t.Errorf("onProblem %q: %v", v, err)
		}
	}
	p := protOnly()
	p.OnProblem = "cut"
	var pe *Error
	if err := Validate(p); !errors.As(err, &pe) || pe.Code != codeBadRequest {
		t.Fatalf("onProblem cut: %v", err)
	}
}

func TestPauseResumesAndEnds(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.run(scanFast)
	if err := h.m.Pause(10 * time.Minute); err == nil {
		t.Fatal("a 10 min pause was accepted")
	}
	if err := h.m.Pause(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	h.settle()
	v := h.m.View()
	if v.PausedUntil == nil || !v.PausedUntil.Equal(h.clk.Now().Add(15*time.Minute)) || h.group("claude").State != fsm.StatePaused {
		t.Fatalf("paused view %+v", v)
	}
	if h.ctl.get(h.ctl.resumes, 100) != 1 {
		t.Fatal("a pause did not resume the frozen app")
	}
	h.run(15*time.Minute + 3*time.Second)
	if g := h.group("claude"); g.State != fsm.StateSuspect {
		t.Fatalf("after the pause with the tunnel down: %+v", g)
	}
	if h.m.View().PausedUntil != nil {
		t.Fatal("pause still shown")
	}
}

func TestCloseAfterTimeoutAndKeep(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe), pathGroup("cursor", cursorExe)))
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(proc(100, claudeExe), proc(200, cursorExe))
	h.start()
	h.run(scanFast)
	if err := h.m.Keep("cursor"); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Keep("nope"); !errors.Is(err, ErrNoGroup) {
		t.Fatalf("keep unknown: %v", err)
	}
	h.run(61 * time.Second)
	if h.ctl.get(h.ctl.closes, 100) != 1 {
		t.Fatal("claude not closed after 60 s")
	}
	if h.ctl.get(h.ctl.resumes, 100) != 0 {
		t.Fatal("resumed before close")
	}
	if h.ctl.get(h.ctl.closes, 200) != 0 || h.group("cursor").State != fsm.StateSuspect {
		t.Fatal("the kept group was closed")
	}
	if err := h.m.CloseNow("cursor"); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if h.ctl.get(h.ctl.closes, 200) != 1 {
		t.Fatal("close now did not close")
	}
	if c := h.history("closed"); len(c) != 2 || len(c[0].Apps) == 0 {
		t.Fatalf("closed history %+v", c)
	}
}

func TestOwnProcessesNeverFrozen(t *testing.T) {
	ownExe := `C:\Program Files\Zatvor\zatvord.exe`
	h := newHarness(t, tunnelMode(pathGroup("z", ownExe), pathGroup("claude", claudeExe)))
	own, mine := proc(50, ownExe), proc(80, claudeExe)
	reused, unknown := proc(60, claudeExe), proc(70, claudeExe)
	// An own PID counts only with the creation time it had when it was
	// ours: one that differs, or none, never makes another process ours.
	h.own = match.Own{InstallDir: `C:\Program Files\Zatvor`, WebViewDataDir: `C:\Users\u\AppData\Local\dev.zatvor.ui\EBWebView`,
		PIDs: []sysapi.ProcID{{PID: 50}, {PID: 60, Created: reused.ID.Created.Add(-time.Minute)}, {PID: 70}, mine.ID}}
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(own, mine, reused, unknown)
	h.start()
	h.run(scanFast)
	for pid, want := range map[int]int{50: 0, 80: 0, 60: 1, 70: 1} {
		if n := h.ctl.get(h.ctl.suspends, pid); n != want {
			t.Errorf("pid %d: suspends %d, want %d", pid, n, want)
		}
	}
}

func TestNoGatewayIsNotTrustedNorAChange(t *testing.T) {
	p := protOnly(pathGroup("claude", claudeExe))
	p.Trusted = []settings.TrustedNet{{MAC: "aa:bb:cc:dd:ee:ff", Name: "home"}}
	h := newHarness(t, p)
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	gen := h.m.groupGen("claude")
	h.net <- netwatch.Event{Kind: netwatch.KindNet}
	h.settle()
	if h.m.View().Trusted {
		t.Fatal("no gateway counted as trusted")
	}
	if h.m.groupGen("claude") != gen+1 {
		t.Fatal("a net event must bump once; the missing gateway must not add a change")
	}
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.gateway, h.gwErr = "aa:bb:cc:dd:ee:ff", nil
	h.net <- netwatch.Event{Kind: netwatch.KindNet}
	h.settle()
	if v := h.m.View(); !v.Trusted || h.group("claude").State != fsm.StateOff || h.group("claude").Reason != "trusted" {
		t.Fatalf("trusted view %+v", v)
	}
}

func TestGiveUpMarkerShownUntilResolved(t *testing.T) {
	a := proc(100, claudeExe)
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)), func(h *harness, _ *Deps) {
		m := freezer.GiveUpMarker{At: t0, Groups: map[string][]sysapi.ProcID{"claude": {a.ID}}}
		b, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(h.dir, "giveup.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		// The previous run's journal still holds it.
		fz, _ := freezer.New(h.ctl, filepath.Join(h.dir, "freezes.json"))
		fz.Freeze("claude", []ptable.Proc{a})
	})
	gate := make(chan struct{})
	h.setGate(gate)
	h.tbl.set(a)
	h.start()
	if v := h.m.View(); v.GiveUp == nil || v.GiveUp.Apps != 1 || !slices.Contains(v.Warnings, "giveup") {
		t.Fatalf("give-up not shown: %+v", v)
	}
	h.setGate(nil)
	close(gate)
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(time.Second)
	if h.m.View().GiveUp != nil {
		t.Fatal("give-up still shown after it resolved")
	}
	if _, err := os.Stat(filepath.Join(h.dir, "giveup.json")); !os.IsNotExist(err) {
		t.Fatal("marker not removed")
	}
}

func TestExitsAndFailover(t *testing.T) {
	p := tunnelMode(pathGroup("claude", claudeExe))
	p.Failover = settings.Failover{Enabled: true, Profiles: []string{"p1", "p2", "p3"}}
	h := newHarness(t, p)
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.run(time.Second)
	raw, err := os.ReadFile(filepath.Join(h.dir, "exits.json"))
	if err != nil || !strings.Contains(string(raw), `"p1"`) || !strings.Contains(string(raw), `"NL"`) {
		t.Fatalf("exits.json %q %v", raw, err)
	}
	h.m.mu.Lock()
	h.m.exits["p2"] = "RU"
	h.m.exits["p3"] = "NL"
	h.m.mu.Unlock()
	if id, ok := h.m.NextProfile("p1"); !ok || id != "p3" {
		t.Fatalf("failover %q %v, want p3 (p2 exits in RU)", id, ok)
	}
	p.Failover.Enabled = false
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.m.NextProfile("p1"); ok {
		t.Fatal("failover while off")
	}
}

func TestDNSConfigBadFreezes(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	g := settings.Group{ID: "claude", Name: "Claude", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	h := newHarness(t, tunnelMode(g))
	h.eng.set(func(s *engine.State) { s.Ports.Mixed = 20800 })
	h.eng.cfg = cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"domain":["domain:chatgpt.com"],"outboundTag":"proxy"},{"network":"tcp,udp","outboundTag":"direct"}]}`, "")
	h.tbl.set(proc(100, `C:\Users\u\AppData\Local\AnthropicClaude\claude.exe`))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
	if v := h.m.View(); v.Checks.DNSConfig.Status != "bad" {
		t.Fatalf("dns config check %+v", v.Checks.DNSConfig)
	}
	if g := h.group("claude"); g.Reason != "dns_config" {
		t.Fatalf("group %+v, want reason dns_config", g)
	}
	if fr := h.history("frozen"); len(fr) == 0 || fr[0].Reason != "dns_config" {
		t.Fatalf("frozen history %+v", fr)
	}
}

func TestNoScanWhileOff(t *testing.T) {
	p := protOnly(pathGroup("claude", claudeExe))
	p.Enabled = false
	h := newHarness(t, p)
	h.tbl.set(proc(100, claudeExe))
	h.start()
	n := h.tbl.count()
	h.run(10 * time.Second)
	if got := h.tbl.count() - n; got != 0 {
		t.Fatalf("%d snapshots while protection is off", got)
	}
	if g := h.group("claude"); g.State != fsm.StateOff || g.Reason != "disabled" {
		t.Fatalf("group %+v", g)
	}
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	h.tbl.add(proc(101, `C:\Users\u\AppData\Local\AnthropicClaude\claude.exe`))
	for _, a := range h.m.Apps() {
		if a.ID == "claude" && !a.Running {
			t.Fatal("GET /v1/apps: claude not running")
		}
		if a.ID == "cursor" && a.Running {
			t.Fatal("GET /v1/apps: cursor running")
		}
		if a.Terminal != (a.ID == "claude-code" || a.ID == "codex" || a.ID == "gemini-cli") {
			t.Fatalf("GET /v1/apps: %s terminal=%v", a.ID, a.Terminal)
		}
	}
}
