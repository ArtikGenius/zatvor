package fsm

import (
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func has(acts []Action, k ActionKind) bool {
	for _, a := range acts {
		if a.Kind == k {
			return true
		}
	}
	return false
}

// run feeds inputs and returns the actions of the last one.
func run(g *Group, ins ...Input) []Action {
	var last []Action
	for _, in := range ins {
		last = g.Step(in)
	}
	return last
}

func running(s int) Input { return Input{Kind: AppsRunning, At: at(s)} }
func verdict(s int, gen uint64, v rules.Verdict) Input {
	return Input{Kind: Verdict, At: at(s), Gen: gen, Verdict: v}
}

// okGroup returns a group in state ok, generation 0.
func okGroup(t *testing.T) *Group {
	t.Helper()
	g := New(60*time.Second, false)
	run(g, running(0), verdict(1, g.View().Gen, rules.OK))
	if g.View().State != StateOK {
		t.Fatalf("setup: state %s", g.View().State)
	}
	return g
}

// frozenGroup returns a group in suspect (frozen by a bad verdict) at second 10.
func frozenGroup(t *testing.T, keep bool) *Group {
	t.Helper()
	g := New(60*time.Second, keep)
	run(g, running(0), verdict(1, g.View().Gen, rules.OK))
	acts := g.Step(verdict(10, g.View().Gen, rules.Bad))
	if g.View().State != StateSuspect || !has(acts, Freeze) {
		t.Fatalf("setup: state %s acts %v", g.View().State, acts)
	}
	return g
}

func TestOKBadFreezes(t *testing.T) {
	g := okGroup(t)
	acts := g.Step(verdict(5, g.View().Gen, rules.Bad))
	v := g.View()
	if v.State != StateSuspect || !has(acts, Freeze) || !has(acts, Notify) || v.Reason != "not_allowed" {
		t.Fatalf("state %s reason %q acts %v", v.State, v.Reason, acts)
	}
	if v.CloseAt == nil || !v.CloseAt.Equal(at(65)) {
		t.Fatalf("CloseAt %v", v.CloseAt)
	}
	// suspect + ok of the current generation resumes
	acts = g.Step(verdict(6, v.Gen, rules.OK))
	if g.View().State != StateOK || !has(acts, Resume) || g.View().CloseAt != nil {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
	// checking + ok -> ok without Resume
	h := New(time.Minute, false)
	run(h, running(0))
	if h.View().State != StateChecking {
		t.Fatalf("want checking, got %s", h.View().State)
	}
	acts = h.Step(verdict(1, h.View().Gen, rules.OK))
	if h.View().State != StateOK || has(acts, Resume) {
		t.Fatalf("state %s acts %v", h.View().State, acts)
	}
}

func TestUnknownTwiceFreezes(t *testing.T) {
	g := okGroup(t)
	gen := g.View().Gen
	acts := g.Step(verdict(5, gen, rules.Unknown))
	if g.View().State != StateOK || !has(acts, WantProbe) || has(acts, Freeze) {
		t.Fatalf("first unknown: state %s acts %v", g.View().State, acts)
	}
	acts = g.Step(verdict(6, gen, rules.Unknown))
	if g.View().State != StateSuspect || !has(acts, Freeze) || g.View().Reason != "unknown_twice" {
		t.Fatalf("second unknown: state %s acts %v", g.View().State, acts)
	}
	// an ok in between resets the counter
	h := okGroup(t)
	run(h, verdict(5, h.View().Gen, rules.Unknown), verdict(6, h.View().Gen, rules.OK))
	h.Step(verdict(7, h.View().Gen, rules.Unknown))
	if h.View().State != StateOK {
		t.Fatalf("counter not reset: %s", h.View().State)
	}
	// tunnel down and sleep freeze at once
	for _, k := range []InputKind{TunnelDown, Sleep} {
		x := okGroup(t)
		acts := x.Step(Input{Kind: k, At: at(5)})
		if x.View().State != StateSuspect || !has(acts, Freeze) {
			t.Fatalf("kind %v: state %s", k, x.View().State)
		}
	}
}

func TestStaleVerdictIgnored(t *testing.T) {
	g := frozenGroup(t, false)
	old := g.View().Gen
	g.Step(Input{Kind: NetChange, At: at(11)})
	if g.View().Gen <= old {
		t.Fatal("generation not bumped")
	}
	acts := g.Step(verdict(12, old, rules.OK))
	if g.View().State != StateSuspect || has(acts, Resume) {
		t.Fatalf("stale ok accepted: %s %v", g.View().State, acts)
	}
	g.Step(verdict(13, g.View().Gen, rules.OK))
	if g.View().State != StateOK {
		t.Fatalf("fresh ok rejected: %s", g.View().State)
	}
}

func TestWakeNeedsFreshProbe(t *testing.T) {
	g := okGroup(t)
	old := g.View().Gen
	acts := g.Step(Input{Kind: Wake, At: at(5)})
	if g.View().State != StateChecking || has(acts, Freeze) || !has(acts, WantProbe) || g.View().Gen == old {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
	g.Step(verdict(6, old, rules.OK))
	if g.View().State != StateChecking {
		t.Fatal("pre-wake ok accepted")
	}
	// NetChange behaves the same
	h := okGroup(t)
	h.Step(Input{Kind: NetChange, At: at(5)})
	if h.View().State != StateChecking {
		t.Fatalf("netchange: %s", h.View().State)
	}
	// a frozen group stays frozen
	f := frozenGroup(t, false)
	acts = f.Step(Input{Kind: Wake, At: at(20)})
	if f.View().State != StateSuspect || has(acts, Resume) || has(acts, Freeze) {
		t.Fatalf("frozen: %s %v", f.View().State, acts)
	}
}

func TestCloseAfter60s(t *testing.T) {
	g := frozenGroup(t, false) // frozen at 10
	if acts := g.Step(Input{Kind: Tick, At: at(69)}); len(acts) != 0 || g.View().State != StateSuspect {
		t.Fatalf("early close: %v", acts)
	}
	acts := g.Step(Input{Kind: Tick, At: at(70)})
	if g.View().State != StateClosed || !has(acts, Close) || has(acts, Resume) || g.View().Reason != "closed_timeout" || g.View().CloseAt != nil {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
	// CloseNow
	h := frozenGroup(t, true)
	acts = h.Step(Input{Kind: CloseNow, At: at(11)})
	if h.View().State != StateClosed || !has(acts, Close) || h.View().Reason != "closed_by_user" {
		t.Fatalf("closenow: %s %v", h.View().State, acts)
	}
	// Close kills the processes: AppsGone keeps closed; a restart after a
	// network change (no verdict of the new generation) freezes again.
	h.Step(Input{Kind: AppsGone, At: at(12)})
	if h.View().State != StateClosed {
		t.Fatalf("want closed, got %s", h.View().State)
	}
	h.Step(Input{Kind: NetChange, At: at(13)})
	acts = h.Step(running(14))
	if h.View().State != StateSuspect || !has(acts, Freeze) {
		t.Fatalf("closed+gone+netchange+restart: %s %v", h.View().State, acts)
	}
	c := frozenGroup(t, false)
	run(c, Input{Kind: Tick, At: at(70)})
	acts = c.Step(running(80))
	if c.View().State != StateSuspect || !has(acts, Freeze) || c.View().CloseAt == nil || !c.View().CloseAt.Equal(at(140)) {
		t.Fatalf("restart: %s %v %v", c.View().State, acts, c.View().CloseAt)
	}
	// closed + restart with ok verdict of this generation -> ok
	d := frozenGroup(t, false)
	run(d, Input{Kind: Tick, At: at(70)}, verdict(71, d.View().Gen, rules.OK))
	d.Step(running(72))
	if d.View().State != StateOK {
		t.Fatalf("closed+ok restart: %s", d.View().State)
	}
}

func TestKeepFrozenNeverCloses(t *testing.T) {
	g := frozenGroup(t, true)
	acts := g.Step(Input{Kind: Tick, At: at(100000)})
	if g.View().State != StateSuspect || len(acts) != 0 || g.View().CloseAt != nil {
		t.Fatalf("state %s acts %v closeAt %v", g.View().State, acts, g.View().CloseAt)
	}
}

func TestPauseResumesAndIgnoresTunnel(t *testing.T) {
	g := frozenGroup(t, false)
	until := at(900)
	acts := g.Step(Input{Kind: UserPause, At: at(20), Until: until})
	if g.View().State != StatePaused || !has(acts, Resume) || g.View().CloseAt != nil {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
	for _, in := range []Input{
		{Kind: TunnelDown, At: at(21)}, {Kind: Sleep, At: at(22)},
		verdict(23, g.View().Gen, rules.Bad), verdict(24, g.View().Gen, rules.Unknown),
		{Kind: Tick, At: at(500)}, {Kind: CloseNow, At: at(501)},
	} {
		if acts := g.Step(in); g.View().State != StatePaused || len(acts) != 0 {
			t.Fatalf("input %v: state %s acts %v", in.Kind, g.View().State, acts)
		}
	}
	// pause from ok too
	h := okGroup(t)
	if acts := h.Step(Input{Kind: UserPause, At: at(5), Until: until}); h.View().State != StatePaused || has(acts, Resume) {
		t.Fatalf("%s %v", h.View().State, acts)
	}
	// off ignores pause
	o := New(time.Minute, false)
	o.Step(Input{Kind: Disable, At: at(1)})
	o.Step(Input{Kind: UserPause, At: at(2), Until: until})
	if o.View().State != StateOff {
		t.Fatalf("off: %s", o.View().State)
	}
}

func TestPauseEndsInChecking(t *testing.T) {
	until := at(900)
	// by Tick
	g := okGroup(t)
	g.Step(Input{Kind: UserPause, At: at(5), Until: until})
	genBefore := g.View().Gen
	run(g, Input{Kind: NetChange, At: at(6)}) // ignored in state, gen still moves
	if g.View().State != StatePaused {
		t.Fatal("netchange left pause")
	}
	if acts := g.Step(Input{Kind: Tick, At: at(899)}); g.View().State != StatePaused || len(acts) != 0 {
		t.Fatalf("early end: %v", acts)
	}
	acts := g.Step(Input{Kind: Tick, At: until})
	if g.View().State != StateChecking || !has(acts, WantProbe) || !has(acts, Notify) || g.View().Gen <= genBefore {
		t.Fatalf("state %s acts %v gen %d->%d", g.View().State, acts, genBefore, g.View().Gen)
	}
	// by UserResume, no app running -> idle, no notify
	h := okGroup(t)
	run(h, Input{Kind: UserPause, At: at(5), Until: until}, Input{Kind: AppsGone, At: at(6)})
	acts = h.Step(Input{Kind: UserResume, At: at(7)})
	if h.View().State != StateIdle || has(acts, Notify) {
		t.Fatalf("state %s acts %v", h.View().State, acts)
	}
}

func TestPauseEndBadFreezes(t *testing.T) {
	g := okGroup(t)
	g.Step(Input{Kind: UserPause, At: at(5), Until: at(100)})
	g.Step(Input{Kind: Tick, At: at(100)})
	// a verdict from before the pause end is stale
	g.Step(verdict(101, g.View().Gen-1, rules.OK))
	if g.View().State != StateChecking {
		t.Fatalf("stale ok after pause: %s", g.View().State)
	}
	acts := g.Step(verdict(102, g.View().Gen, rules.Bad))
	if g.View().State != StateSuspect || !has(acts, Freeze) {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
}

func TestAppsGoneNoNotify(t *testing.T) {
	for _, g := range []*Group{okGroup(t), frozenGroup(t, false)} {
		acts := g.Step(Input{Kind: AppsGone, At: at(20)})
		if g.View().State != StateIdle || has(acts, Notify) || has(acts, Freeze) || has(acts, Close) {
			t.Fatalf("state %s acts %v", g.View().State, acts)
		}
	}
	// nothing running: tunnel down and sleep neither notify nor freeze (K7)
	g := New(time.Minute, false)
	for _, k := range []InputKind{TunnelDown, Sleep, NetChange, Wake} {
		if acts := g.Step(Input{Kind: k, At: at(1)}); len(acts) != 0 || g.View().State != StateIdle {
			t.Fatalf("kind %v: %v %s", k, acts, g.View().State)
		}
	}
}

func TestNewProcessWhileFrozen(t *testing.T) {
	g := frozenGroup(t, false)
	gen := g.View().Gen
	run(g, Input{Kind: AppsGone, At: at(20)})
	acts := g.Step(running(21))
	if g.View().State != StateSuspect || !has(acts, Freeze) || !has(acts, Notify) {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
	if g.View().Gen != gen {
		t.Fatal("generation changed")
	}
	// without a bad verdict a new process just starts checking
	h := New(time.Minute, false)
	h.Step(running(1))
	if h.View().State != StateChecking {
		t.Fatalf("state %s", h.View().State)
	}
	// still running in suspect: no second Freeze (manager freezes new pids)
	if acts := g.Step(running(22)); len(acts) != 0 {
		t.Fatalf("repeat: %v", acts)
	}
}

func TestOffAndTrusted(t *testing.T) {
	g := frozenGroup(t, false)
	acts := g.Step(Input{Kind: Trusted, At: at(20)})
	if g.View().State != StateOff || !has(acts, Resume) || g.View().Reason != "trusted" {
		t.Fatalf("state %s acts %v", g.View().State, acts)
	}
	g.Step(Input{Kind: TunnelDown, At: at(21)})
	if g.View().State != StateOff {
		t.Fatal("off changed")
	}
	old := g.View().Gen
	g.Step(Input{Kind: Untrusted, At: at(22)})
	if g.View().State != StateChecking || g.View().Gen <= old {
		t.Fatalf("state %s", g.View().State)
	}
	g.Step(Input{Kind: Disable, At: at(23)})
	g.Step(Input{Kind: AppsGone, At: at(24)})
	g.Step(Input{Kind: Enable, At: at(25)})
	if g.View().State != StateIdle {
		t.Fatalf("state %s", g.View().State)
	}
}

func TestTunnelLossBumpsGeneration(t *testing.T) {
	for _, k := range []InputKind{TunnelDown, Sleep} {
		g := okGroup(t)
		old := g.View().Gen
		g.Step(Input{Kind: k, At: at(5)})
		if g.View().Gen <= old {
			t.Fatalf("kind %v: generation not bumped", k)
		}
		acts := g.Step(verdict(6, old, rules.OK))
		if g.View().State != StateSuspect || has(acts, Resume) {
			t.Fatalf("kind %v: in-flight ok resumed: %s %v", k, g.View().State, acts)
		}
	}
}

func TestIdleRestartVerdictAge(t *testing.T) {
	mk := func() *Group {
		g := New(time.Minute, false)
		g.Step(verdict(0, g.View().Gen, rules.OK))
		return g
	}
	g := mk()
	acts := g.Step(running(120)) // exactly 2 minutes old
	if g.View().State != StateOK || !has(acts, WantProbe) {
		t.Fatalf("edge: %s %v", g.View().State, acts)
	}
	g = mk()
	acts = g.Step(running(121))
	if g.View().State != StateChecking || !has(acts, WantProbe) {
		t.Fatalf("too old: %s %v", g.View().State, acts)
	}
}

func TestIdleSingleUnknownFreezesOnStart(t *testing.T) {
	g := New(time.Minute, false)
	g.Step(verdict(0, g.View().Gen, rules.Unknown))
	acts := g.Step(running(1))
	if g.View().State != StateSuspect || !has(acts, Freeze) || g.View().Reason != "unknown" {
		t.Fatalf("%s %q %v", g.View().State, g.View().Reason, acts)
	}
}

func TestAdoptFreezesUntilFreshOK(t *testing.T) {
	g := New(60*time.Second, false)
	old := g.View().Gen
	acts := g.Step(Input{Kind: Adopt, At: at(0)})
	if g.View().State != StateSuspect || !has(acts, Freeze) || g.View().Reason != reasonRestart {
		t.Fatalf("adopt: state %s reason %s acts %v", g.View().State, g.View().Reason, acts)
	}
	if g.View().Gen == old {
		t.Fatal("adopt must bump the generation")
	}
	if acts := g.Step(verdict(1, old, rules.OK)); has(acts, Resume) {
		t.Fatal("a verdict of the old generation resumed an adopted group")
	}
	acts = g.Step(verdict(2, g.View().Gen, rules.OK))
	if g.View().State != StateOK || !has(acts, Resume) {
		t.Fatalf("fresh ok: state %s acts %v", g.View().State, acts)
	}
}

func TestKeepCancelsCloseForEpisode(t *testing.T) {
	g := frozenGroup(t, false)
	if g.View().CloseAt == nil {
		t.Fatal("setup: no close timer")
	}
	g.Step(Input{Kind: Keep, At: at(11)})
	if g.View().CloseAt != nil {
		t.Fatal("Keep left the close timer")
	}
	if acts := g.Step(Input{Kind: Tick, At: at(200)}); has(acts, Close) {
		t.Fatal("kept group closed on the timer")
	}
	// The episode ends with an ok verdict; the next freeze closes again.
	g.Step(verdict(201, g.View().Gen, rules.OK))
	g.Step(verdict(202, g.View().Gen, rules.Bad))
	if g.View().CloseAt == nil {
		t.Fatal("Keep outlived its episode")
	}
}

func TestConfigureKeepsState(t *testing.T) {
	g := frozenGroup(t, false)
	g.Configure(30*time.Second, true)
	if g.View().State != StateSuspect || g.View().CloseAt != nil {
		t.Fatalf("configure changed the state or kept the timer: %+v", g.View())
	}
	g.Configure(30*time.Second, false)
	if acts := g.Step(Input{Kind: Tick, At: at(41)}); !has(acts, Close) {
		t.Fatal("the new close timer was not used")
	}
}

// A bad verdict's own reason (D5) names the freeze, also when apps start
// later on the remembered verdict.
func TestBadVerdictReason(t *testing.T) {
	g := okGroup(t)
	in := verdict(5, g.View().Gen, rules.Bad)
	in.Reason = ReasonDNSConfig
	if acts := g.Step(in); !has(acts, Freeze) || g.View().Reason != "dns_config" {
		t.Fatalf("reason %q acts %v", g.View().Reason, acts)
	}
	g.Step(Input{Kind: AppsGone, At: at(6)})
	if acts := g.Step(Input{Kind: AppsRunning, At: at(7)}); !has(acts, Freeze) || g.View().Reason != "dns_config" {
		t.Fatalf("restart on the remembered verdict: reason %q acts %v", g.View().Reason, acts)
	}
}
