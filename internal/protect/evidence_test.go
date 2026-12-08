package protect

import (
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// The final review's C1 and I4: evidence comes only from the apps that
// run, an env app's path in our tunnel mode is the dev-tools inbound, and
// nothing is probed while our tunnel is down.

const codexNode = `C:\Program Files\nodejs\node.exe`

func codexProc(pid int) (p ptable.Proc) {
	p = proc(pid, codexNode)
	p.Cmdline = `node C:\Users\u\AppData\Roaming\npm\node_modules\@openai\codex\bin\codex.js`
	return p
}

// aiGroup is first run's one group: Claude (here by path) and Codex, only
// through the tunnel.
func aiGroup() settings.Group {
	return settings.Group{ID: "ai", Name: "ai", Apps: []settings.AppRef{{Path: claudeExe}, {Catalog: "codex"}},
		Rule: settings.Rule{TunnelOnly: true}}
}

func (h *harness) usedKinds() map[PathKind]int {
	out := map[PathKind]int{}
	for _, p := range h.pr.usedPaths() {
		out[p.Kind]++
	}
	return out
}

// C1: Codex installed but not running is no evidence: its path (direct,
// from the home address here) is never probed, and Claude keeps working.
func TestNotRunningEnvAppIsNoEvidence(t *testing.T) {
	h := newHarness(t, tunnelMode(aiGroup()))
	h.pr.setIP(PathDirect, homeIP)
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("ai", fsm.StateOK, 15*time.Second)
	h.run(90 * time.Second)
	if g := h.group("ai"); g.State != fsm.StateOK {
		t.Fatalf("group %+v, want ok", g)
	}
	if n := h.ctl.get(h.ctl.closes, 100) + h.ctl.get(h.ctl.suspends, 100); n != 0 {
		t.Fatalf("Claude was frozen or closed (%d actions)", n)
	}
	if k := h.usedKinds(); k[PathDirect] != 0 || k[PathEnv] != 0 {
		t.Fatalf("paths of a non-running app probed: %v", k)
	}
	if n := h.pr.traces("chatgpt.com") + h.pr.traces("api.openai.com"); n != 0 {
		t.Fatalf("%d route traces to the services of a non-running app", n)
	}
}

// C1 (b): in our tunnel mode with dev-tools routing on, an env app without
// a proxy of its own goes through the dev-tools inbound (the shell blocks
// and wrappers set it), so that is the path its probe takes; never direct.
func TestTunnelModeEnvAppProbedThroughDevTools(t *testing.T) {
	h := newHarness(t, tunnelMode(aiGroup()))
	h.devOn.Store(true)
	h.eng.set(func(s *engine.State) { s.Ports.DevTools = 10809 })
	h.pr.setIP(PathDirect, homeIP)
	h.tbl.set(proc(100, claudeExe), codexProc(200))
	h.start()
	h.waitState("ai", fsm.StateOK, 15*time.Second)
	h.run(30 * time.Second)
	if g := h.group("ai"); g.State != fsm.StateOK {
		t.Fatalf("group %+v, want ok", g)
	}
	dev := false
	for _, p := range h.pr.usedPaths() {
		if p.Kind == PathDirect {
			t.Fatal("an env app was probed direct in tunnel mode")
		}
		if p == (PathSpec{Kind: PathEnv, URL: "http://127.0.0.1:10809"}) {
			dev = true
		}
	}
	if !dev {
		t.Fatalf("paths %+v: the dev-tools inbound was not probed", h.pr.usedPaths())
	}
	if h.pr.traces("chatgpt.com") == 0 {
		t.Fatal("the running env app's services were not traced")
	}
}

// Final re-review C1: with dev-tools routing off (the default) nothing
// hands the dev-tools inbound to Codex, so in our tunnel mode it really
// goes direct. The probe takes that path too: the home address freezes
// the group as not allowed, though the engine still has a dev-tools port.
func TestTunnelModeDevToolsOffEnvAppProbedDirect(t *testing.T) {
	h := newHarness(t, tunnelMode(aiGroup()))
	h.eng.set(func(s *engine.State) { s.Ports.DevTools = 10809 })
	h.pr.setIP(PathDirect, homeIP)
	h.tbl.set(proc(100, claudeExe), codexProc(200))
	h.start()
	h.waitState("ai", fsm.StateSuspect, 15*time.Second)
	if r := h.group("ai").Reason; r != "not_allowed" {
		t.Fatalf("reason %q, want not_allowed", r)
	}
	if h.ctl.get(h.ctl.suspends, 200) != 1 {
		t.Fatal("Codex was not frozen")
	}
	for _, p := range h.pr.usedPaths() {
		if p.Kind == PathEnv {
			t.Fatalf("the dev-tools inbound was probed with dev-tools routing off: %+v", p)
		}
	}
}

// Turning dev-tools routing off while Codex runs judges its path again at
// once (direct now), not at the next 60 s tunnel check; turning it back on
// gives the dev-tools inbound again.
func TestDevToolsToggleReprobes(t *testing.T) {
	h := newHarness(t, tunnelMode(aiGroup()))
	h.devOn.Store(true)
	h.eng.set(func(s *engine.State) { s.Ports.DevTools = 10809 })
	h.pr.setIP(PathDirect, homeIP)
	h.tbl.set(proc(100, claudeExe), codexProc(200))
	h.start()
	h.waitState("ai", fsm.StateOK, 15*time.Second)
	h.run(5 * time.Second)
	h.devOn.Store(false)
	h.waitState("ai", fsm.StateSuspect, 5*time.Second)
	h.devOn.Store(true)
	h.waitState("ai", fsm.StateOK, 5*time.Second)
}

// Without the engine's dev-tools port the env app follows the system path.
func TestEnvPathFallback(t *testing.T) {
	none := func(string) string { return "" }
	if p := envPath("codex", t.TempDir(), none, PathSpec{Kind: PathSystem}); p.Kind != PathSystem {
		t.Fatalf("tunnel mode without a dev-tools port: %+v", p)
	}
	set := func(k string) string {
		if k == "HTTPS_PROXY" {
			return "http://127.0.0.1:9"
		}
		return ""
	}
	if p := envPath("codex", t.TempDir(), set, PathSpec{Kind: PathSystem}); p != (PathSpec{Kind: PathEnv, URL: "http://127.0.0.1:9"}) {
		t.Fatalf("the user's own proxy comes first: %+v", p)
	}
}

// Protection-only: Codex running without a proxy really goes direct, so
// that path is probed and the group freezes on the home address.
func TestProtectionOnlyEnvAppProbedDirect(t *testing.T) {
	g := settings.Group{ID: "ai", Name: "ai", Apps: []settings.AppRef{{Path: claudeExe}, {Catalog: "codex"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(g))
	h.pr.setIP(PathDirect, homeIP)
	h.tbl.set(proc(100, claudeExe), codexProc(200))
	h.start()
	h.waitState("ai", fsm.StateSuspect, 15*time.Second)
	if h.group("ai").Reason != "not_allowed" {
		t.Fatalf("reason %q", h.group("ai").Reason)
	}
}

// An app of an ok group that starts later is probed at once, not at the
// next 60 s tunnel check: its path was no evidence while it was not running.
func TestAppStartingInOKGroupProbedAtOnce(t *testing.T) {
	g := settings.Group{ID: "ai", Name: "ai", Apps: []settings.AppRef{{Path: claudeExe}, {Catalog: "codex"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(g))
	h.pr.setIP(PathDirect, homeIP)
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("ai", fsm.StateOK, 15*time.Second)
	h.run(time.Second)
	h.tbl.add(codexProc(200))
	h.waitState("ai", fsm.StateSuspect, 3*time.Second)
}

// I4: while our tunnel is down nothing is probed (the verdict is bad
// without a probe), and a closed group with nothing running is not probed
// either: no IP checks, no route traces from the home address.
func TestNoProbesWhileTunnelDown(t *testing.T) {
	chat := settings.Group{ID: "chat", Name: "chat", Apps: []settings.AppRef{{Catalog: "chatgpt"}}, Rule: settings.Rule{TunnelOnly: true}}
	h := newHarness(t, tunnelMode(chat))
	h.tbl.set(proc(100, `C:\Apps\ChatGPT\ChatGPT.exe`))
	h.start()
	h.waitState("chat", fsm.StateOK, 15*time.Second)
	ip, tr := h.pr.calls(), h.pr.traces("chatgpt.com")
	h.eng.set(func(s *engine.State) { s.Phase = engine.Disconnected })
	h.m.EngineChanged()
	h.waitState("chat", fsm.StateSuspect, time.Second)
	h.waitState("chat", fsm.StateClosed, 70*time.Second)
	h.tbl.set() // closed: gone
	h.run(10 * time.Minute)
	if d := h.pr.calls() - ip; d != 0 {
		t.Fatalf("%d IP probes while the tunnel was down", d)
	}
	if d := h.pr.traces("chatgpt.com") - tr; d != 0 {
		t.Fatalf("%d route traces while the tunnel was down", d)
	}
	// Up again: nothing runs, so still nothing to probe for a closed group.
	h.eng.set(func(s *engine.State) { *s = connected("p1", nlIP.String(), "NL") })
	h.m.EngineChanged()
	h.run(5 * time.Minute)
	if d := h.pr.traces("chatgpt.com") - tr; d != 0 {
		t.Fatalf("%d route traces for a closed group with nothing running", d)
	}
	// Relaunched: frozen (no ok verdict yet), probed, then ok.
	h.tbl.set(proc(101, `C:\Apps\ChatGPT\ChatGPT.exe`))
	h.waitState("chat", fsm.StateOK, 15*time.Second)
	if h.pr.traces("chatgpt.com") == tr {
		t.Fatal("the relaunched group was not traced")
	}
}

// I4: an app that starts while our tunnel is down after a network change
// (no verdict of the new generation) is frozen at once without a probe.
func TestAppStartingWhileTunnelDownFrozenWithoutProbe(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.start()
	h.eng.set(func(s *engine.State) { s.Phase = engine.Disconnected })
	h.m.EngineChanged()
	h.run(time.Second)
	h.net <- netwatch.Event{Kind: netwatch.KindNet}
	h.run(time.Second)
	ip := h.pr.calls()
	h.tbl.set(proc(100, claudeExe))
	h.waitState("claude", fsm.StateSuspect, scanSlow+time.Second) // the next scan sees it
	if h.ctl.get(h.ctl.suspends, 100) != 1 {
		t.Fatal("not frozen")
	}
	// The pause says why: the tunnel is down, not "address not allowed".
	if r := h.group("claude").Reason; r != "tunnel_down" {
		t.Fatalf("reason %q, want tunnel_down", r)
	}
	if ev := h.history(history.KindFrozen); len(ev) == 0 || ev[len(ev)-1].Reason != "tunnel_down" {
		t.Fatalf("frozen events %+v, want the reason tunnel_down", ev)
	}
	h.run(30 * time.Second)
	if d := h.pr.calls() - ip; d != 0 {
		t.Fatalf("%d IP probes while the tunnel was down", d)
	}
}
