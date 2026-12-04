package protect

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// TestUnknownProbesKeepTroubleCadence (T9-3): probes that fail at once
// (offline) are re-run on the trouble cadence, 2 s for the first minute and
// 10 s after it, never back to back.
func TestUnknownProbesKeepTroubleCadence(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	delete(h.pr.ip4, PathSystem) // every IP check comes back unknown at once
	h.tbl.set(proc(100, claudeExe))
	h.startNoSettle()
	time.Sleep(300 * time.Millisecond) // real time; the fake clock stands still
	if n := h.pr.calls(); n > 2 {
		t.Fatalf("%d IP probes while the clock stood still, want one round (2)", n)
	}
	h.settle()
	n := h.roundsDone()
	h.run(time.Minute)
	if got := h.roundsDone() - n; got < 28 || got > 32 {
		t.Fatalf("%d rounds in the first minute of trouble, want about 30 (every 2 s)", got)
	}
	if g := h.group("claude"); g.State == fsm.StateOK {
		t.Fatal("unknown became ok")
	}
	n = h.roundsDone()
	h.run(time.Minute)
	if got := h.roundsDone() - n; got < 5 || got > 7 {
		t.Fatalf("%d rounds in the second minute of trouble, want about 6 (every 10 s)", got)
	}
}

// TestTraceFailureRetriedOnTroubleCadence (T9-3): one failed route trace is
// not evidence held; it is re-run in the next trouble round, so a single
// blip never freezes or closes the app.
func TestTraceFailureRetriedOnTroubleCadence(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	g := settings.Group{ID: "claude", Name: "Claude", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(g))
	h.tbl.set(proc(100, `C:\Users\u\AppData\Local\AnthropicClaude\claude.exe`))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.pr.setTrace("claude.ai", &probe.TraceResult{Status: probe.StatusUnknown})
	n := h.roundsDone()
	h.net <- netwatch.Event{Kind: netwatch.KindNet}
	h.waitRounds(n + 1) // the round after the event saw the failed trace
	h.settle()
	h.pr.setTrace("claude.ai", nil)
	h.run(5 * time.Second)
	if g := h.group("claude"); g.State != fsm.StateOK {
		t.Fatalf("5 s after one failed trace: %+v, want ok", g)
	}
	h.run(70 * time.Second)
	if h.ctl.get(h.ctl.suspends, 100) != 0 || h.ctl.get(h.ctl.closes, 100) != 0 {
		t.Fatalf("one failed trace: suspends %d closes %d, want none",
			h.ctl.get(h.ctl.suspends, 100), h.ctl.get(h.ctl.closes, 100))
	}
}

// TestProcessSeenAfterCloseIsFrozen: after a close, a process of the group
// seen at the next scan (relaunched, or one that could not be ended) is
// frozen within one scan while the verdict is bad; the closed one is not
// acted on again.
func TestProcessSeenAfterCloseIsFrozen(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.run(scanFast)
	h.run(61 * time.Second)
	if g := h.group("claude"); g.State != fsm.StateClosed || h.ctl.get(h.ctl.closes, 100) != 1 {
		t.Fatalf("setup: %+v", g)
	}
	h.tbl.add(proc(101, claudeExe)) // 100 is still listed while it exits
	h.run(scanFast)
	if n := h.ctl.get(h.ctl.suspends, 101); n != 1 {
		t.Fatalf("a process seen after the close: suspends %d, want 1", n)
	}
	if n := h.ctl.get(h.ctl.suspends, 100); n != 1 {
		t.Fatalf("the closed process was suspended again (%d)", n)
	}
	if g := h.group("claude"); g.State != fsm.StateSuspect {
		t.Fatalf("group %+v, want frozen", g)
	}
}

// TestDNSConfigVerdictClearedOnModeSwitch: a D5 verdict of the tunnel's
// config never counts in protection-only mode, which has no Xray config.
func TestDNSConfigVerdictClearedOnModeSwitch(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	g := settings.Group{ID: "claude", Name: "Claude", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	h := newHarness(t, tunnelMode(g))
	h.eng.set(func(s *engine.State) { s.Ports.Mixed = 20800 })
	h.eng.cfg = cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"domain":["domain:chatgpt.com"],"outboundTag":"proxy"},{"network":"tcp,udp","outboundTag":"direct"}]}`, "")
	h.tbl.set(proc(100, `C:\Users\u\AppData\Local\AnthropicClaude\claude.exe`))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
	if err := h.m.Configure(protOnly(g)); err != nil {
		t.Fatal(err)
	}
	h.waitState("claude", fsm.StateOK, 30*time.Second)
	if v := h.m.View(); v.Checks.DNSConfig.Status != "" {
		t.Fatalf("dns config check in protection-only mode: %+v", v.Checks.DNSConfig)
	}
}

// TestIPv6UnknownIsNotOK (T9-2): only "none" (no IPv6 route) is ignored; an
// IPv6 check that stays unknown is unknown for the verdict, never ok.
func TestIPv6UnknownIsNotOK(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h.pr.direct = map[PathKind]bool{PathSystem: true} // no system proxy: a direct path
	h.pr.ip6 = probe.StatusUnknown
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
	if g := h.group("claude"); g.Reason != "unknown_twice" {
		t.Fatalf("group %+v, want frozen after two unknowns", g)
	}
	h.pr.mu.Lock()
	h.pr.ip6 = probe.StatusNone
	h.pr.mu.Unlock()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
}

// TestFrozenWinsOverBypass: a frozen process that still has an old
// connection shows frozen, with bypass as a second flag.
func TestFrozenWinsOverBypass(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.bypass = map[int]bool{100: true}
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.run(bypassEvery)
	if a := h.group("claude").Apps; len(a) != 1 || a[0].Status != StatusFrozen || !a[0].Bypass {
		t.Fatalf("apps %+v, want frozen with the bypass flag", a)
	}
}

// TestAdoptUnverifiedLeftAlone (T9-4): a journal entry whose process shows
// no creation time in the snapshot is not verified alive: it stays in the
// journal and nothing is done to it, not even when its group goes away.
func TestAdoptUnverifiedLeftAlone(t *testing.T) {
	dir := t.TempDir()
	jpath := filepath.Join(dir, "freezes.json")
	a := proc(100, claudeExe)
	prev, err := freezer.New(newControl(), jpath)
	if err != nil {
		t.Fatal(err)
	}
	if fr, _ := prev.Freeze("claude", []ptable.Proc{a}); len(fr) != 1 {
		t.Fatal("setup freeze")
	}
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)), func(h *harness, d *Deps) {
		fz, err := freezer.New(h.ctl, jpath)
		if err != nil {
			t.Fatal(err)
		}
		d.Freezer = fz
	})
	seen := a
	seen.ID.Created = time.Time{} // the creation time could not be read
	h.tbl.set(seen)
	h.start()
	if g := h.group("claude"); g.Reason == "restart" {
		t.Fatalf("adopted on an unverified entry: %+v", g)
	}
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if err := h.m.Configure(protOnly()); err != nil { // the group goes away
		t.Fatal(err)
	}
	h.run(time.Second)
	if n := h.ctl.get(h.ctl.resumes, 100) + h.ctl.get(h.ctl.closes, 100) + h.ctl.get(h.ctl.suspends, 100); n != 0 {
		t.Fatalf("%d actions on an unverified entry", n)
	}
	es, err := freezer.Load(jpath)
	if err != nil || len(es) != 1 || es[0].ID.PID != 100 || !es[0].ID.Created.Equal(a.ID.Created) {
		t.Fatalf("journal %+v %v, want the entry kept", es, err)
	}
}

// TestIPv4OnlyExitKeepsAppsRunning (T9-5): behind a VPN exit without IPv6
// the IPv6 probe through our proxy has no answers; with IPv4 ok on that
// path there is no IPv6 egress to leak, so the group stays ok.
func TestIPv4OnlyExitKeepsAppsRunning(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(2 * time.Minute)
	if g := h.group("claude"); g.State != fsm.StateOK {
		t.Fatalf("IPv4-only exit: %+v, want ok", g)
	}
	if n := h.ctl.get(h.ctl.suspends, 100); n != 0 {
		t.Fatalf("suspends %d, want none", n)
	}
	// Protection-only behind an HTTP proxy: the same.
	h2 := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h2.tbl.set(proc(100, claudeExe))
	h2.start()
	h2.waitState("claude", fsm.StateOK, 15*time.Second)
	h2.run(30 * time.Second)
	if g := h2.group("claude"); g.State != fsm.StateOK || h2.ctl.get(h2.ctl.suspends, 100) != 0 {
		t.Fatalf("protection-only behind a proxy: %+v", g)
	}
	if v := h2.m.View(); v.Checks.IPv6.Status != "none" {
		t.Fatalf("ipv6 check %+v, want none", v.Checks.IPv6)
	}
}

// TestUnknownInOKGroupRetriesFast (T9-6.1): one unknown verdict in a group
// that is still ok is looked at again on the trouble cadence (2 s), not the
// mode's 60 s.
func TestUnknownInOKGroupRetriesFast(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(5 * time.Second)
	n := h.roundsDone()
	h.pr.mu.Lock()
	delete(h.pr.ip4, PathSystem) // the next IP check is unknown
	h.pr.mu.Unlock()
	for i := 0; h.roundsDone() == n; i++ {
		if i > 300 {
			t.Fatal("no round in 75 s")
		}
		h.run(scanFast)
	}
	if g := h.group("claude"); g.State != fsm.StateOK {
		t.Fatalf("after one unknown: %+v, want still ok", g)
	}
	h.run(troubleFast + scanFast)
	if got := h.roundsDone(); got < n+2 {
		t.Fatalf("rounds %d 2.25 s after the first unknown, want the second look (%d)", got, n+2)
	}
}

// TestAdoptRetriedAfterFailedSnapshot (T9-6.2): when the first process
// table read fails, the journal is adopted at the next good scan; the View
// says so meanwhile, and the adopted processes are resumed after an ok.
func TestAdoptRetriedAfterFailedSnapshot(t *testing.T) {
	dir := t.TempDir()
	jpath := filepath.Join(dir, "freezes.json")
	a := proc(100, claudeExe)
	prev, err := freezer.New(newControl(), jpath)
	if err != nil {
		t.Fatal(err)
	}
	prev.Freeze("claude", []ptable.Proc{a})
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)), func(h *harness, d *Deps) {
		fz, err := freezer.New(h.ctl, jpath)
		if err != nil {
			t.Fatal(err)
		}
		d.Freezer = fz
	})
	gate := make(chan struct{})
	h.setGate(gate)
	h.tbl.set(a)
	h.tbl.fail = 1
	h.startNoSettle()
	h.settle()
	h.run(scanFast)
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Reason != "restart" {
		t.Fatalf("after the retried adoption: %+v", g)
	}
	h.setGate(nil)
	close(gate)
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if n := h.ctl.get(h.ctl.resumes, 100); n != 1 {
		t.Fatalf("adopted process resumed %d times, want 1", n)
	}
	h.tbl.fail = 0
	// Shown while pending.
	h2 := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h2.tbl.fail = 1 << 30
	h2.start()
	if v := h2.m.View(); !slices.Contains(v.Warnings, "adopt_pending") {
		t.Fatalf("warnings %v, want adopt_pending", v.Warnings)
	}
}

// TestFreezeRetriedAfterJournalWriteFailure (T9-7): a freeze that failed
// because the journal could not be written is tried again at the next
// scan, so the app is frozen as soon as the write works.
func TestFreezeRetriedAfterJournalWriteFailure(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	jpath := filepath.Join(h.dir, "freezes.json")
	// A non-empty folder holds the journal's name: every write fails.
	if err := os.MkdirAll(filepath.Join(jpath, "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(proc(100, claudeExe))
	h.start()
	if a := h.group("claude").Apps; h.ctl.get(h.ctl.suspends, 100) != 0 || a[0].Status != StatusFreezeFailed {
		t.Fatalf("setup: suspends %d apps %+v", h.ctl.get(h.ctl.suspends, 100), a)
	}
	if err := os.RemoveAll(jpath); err != nil {
		t.Fatal(err)
	}
	h.run(time.Second)
	if n := h.ctl.get(h.ctl.suspends, 100); n != 1 {
		t.Fatalf("suspends %d within 1 s of the journal coming back, want 1", n)
	}
	if a := h.group("claude").Apps; a[0].Status != StatusFrozen {
		t.Fatalf("apps %+v, want frozen", a)
	}
	if ff, fr := h.history("freeze_failed"), h.history("frozen"); len(ff) != 1 || len(fr) != 0 {
		t.Fatalf("history: %d freeze_failed, %d frozen; want one freeze_failed", len(ff), len(fr))
	}
}

// TestPersistentFreezeFailureBacksOff (T9-7): a suspend that keeps failing
// is tried again with backoff (next scan, 1 s, 2 s, then at most every
// 5 s) while the group is not ok; it is announced once, as failed, and the
// group does not loop through freeze and close.
func TestPersistentFreezeFailureBacksOff(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.ctl.failSuspend = map[int]error{100: errors.New("suspend failed")}
	h.eng.set(func(s *engine.State) { *s = engine.State{Phase: engine.Degraded} })
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.run(10 * time.Second)
	// t = 0, 0.25, 1.25, 3.25, 7.25
	if n := h.ctl.get(h.ctl.suspends, 100); n != 5 {
		t.Fatalf("%d attempts in the first 10 s, want 5", n)
	}
	h.run(290 * time.Second)
	if n := h.ctl.get(h.ctl.suspends, 100); n < 58 || n > 64 {
		t.Fatalf("%d attempts in 5 min, want about 63 (every 5 s after the first ones)", n)
	}
	if g := h.group("claude"); g.State != fsm.StateClosed || g.Apps[0].Status != StatusFreezeFailed {
		t.Fatalf("group %+v, want closed with the app shown as freeze_failed", g)
	}
	ff, fr, cl := h.history("freeze_failed"), h.history("frozen"), h.history("closed")
	if len(ff) != 1 || len(fr) != 0 || len(cl) != 0 {
		t.Fatalf("history: %d freeze_failed, %d frozen, %d closed; want one freeze_failed", len(ff), len(fr), len(cl))
	}
	// Once it can be frozen, the retry freezes it and the group owns it again.
	h.ctl.mu.Lock()
	delete(h.ctl.failSuspend, 100)
	h.ctl.mu.Unlock()
	h.run(5 * time.Second)
	if g := h.group("claude"); g.State != fsm.StateSuspect || g.Apps[0].Status != StatusFrozen {
		t.Fatalf("after the suspend works: %+v, want frozen", g)
	}
}

// TestConfigureKeepsDNSConfigVerdict (T9-6.4): a configuration change
// re-runs the DNS config analysis at once, so no round in flight can see a
// cleared verdict and resume a dns_config group.
func TestConfigureKeepsDNSConfigVerdict(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	g := settings.Group{ID: "claude", Name: "Claude", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	p := tunnelMode(g)
	h := newHarness(t, p)
	h.eng.set(func(s *engine.State) { s.Ports.Mixed = 20800 })
	h.eng.cfg = cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"domain":["domain:chatgpt.com"],"outboundTag":"proxy"},{"network":"tcp,udp","outboundTag":"direct"}]}`, "")
	h.tbl.set(proc(100, `C:\Users\u\AppData\Local\AnthropicClaude\claude.exe`))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
	h.stop() // no loop pass between the change and the check
	p.CloseAfterSec = 120
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	h.m.mu.Lock()
	dns := h.m.groups[0].dns
	h.m.mu.Unlock()
	if dns != "bad" {
		t.Fatalf("after Configure the DNS verdict is %q, want bad at once", dns)
	}
}

func TestFreezeRetrySchedule(t *testing.T) {
	want := []time.Duration{0, 0, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	for tries, w := range want {
		if got := freezeRetry(tries); got != w {
			t.Errorf("freezeRetry(%d) = %v, want %v", tries, got, w)
		}
	}
	for _, tries := range []int{40, 64, 65, 1 << 20} {
		if got := freezeRetry(tries); got != freezeRetryMax {
			t.Errorf("freezeRetry(%d) = %v, want the cap", tries, got)
		}
	}
}
