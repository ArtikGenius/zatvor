package protect

import (
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// orderResult is a finished round of seq for the groups ids (their current
// generations and paths), every IPv4 answer a, every trace of the groups' hosts tr.
func orderResult(m *Manager, scoped bool, seq uint64, a netip.Addr, tr probe.Status, ids ...string) roundResult {
	r := round{scoped: scoped, seq: seq, gens: map[string]uint64{}, groupPaths: map[string][]PathSpec{}, groupTraces: map[string][]traceKey{}}
	res := roundResult{ip: map[PathSpec]ipPair{}, tr: map[traceKey]probe.TraceResult{}}
	for _, id := range ids {
		g := m.find(id)
		r.gens[id] = g.fsm.View().Gen
		paths := m.groupPaths(g, g.evidenceApps(scoped))
		r.groupPaths[id] = paths
		r.paths = append(r.paths, paths...)
		for _, p := range paths {
			res.ip[p] = ipPair{v4: probe.Result{Gen: seq, Status: probe.StatusOK, Answers: []rules.Answer{{Service: "a", Addr: a}, {Service: "b", Addr: a}, {Service: "c", Addr: a}}}, v6: probe.Result{Gen: seq, Status: probe.StatusNone}}
		}
		for _, ai := range g.evidenceApps(scoped) {
			ref := g.cfg.Apps[ai]
			for _, host := range m.cat[ref.Catalog].Services {
				k := traceKey{m.appPath(ref), host}
				r.groupTraces[id] = append(r.groupTraces[id], k)
				r.traces = append(r.traces, k)
				res.tr[k] = probe.TraceResult{Gen: seq, Status: tr, IP: a, Loc: countryOf(a)}
			}
		}
	}
	res.round = r
	return res
}

// T11-12: an older round's ok, delivered after a newer round found the
// exit bad in the same generation, never resumes the group (rounds are
// applied in start order, not delivery order).
func TestOlderRoundNeverUndoesNewerVerdict(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("x", cursorExe)))
	h.tbl.set(proc(100, cursorExe))
	h.start()
	h.waitState("x", fsm.StateOK, 15*time.Second)
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	g := h.m.find("x")
	now := h.clk.Now()
	h.m.scopedLive++ // S (scoped, seq 1000) started first
	h.m.inflight++   // G (regular, seq 1001) started while S ran
	h.m.onResult(now, orderResult(h.m, false, 1001, homeIP, probe.StatusOK, "x"))
	if s := g.fsm.View().State; s != fsm.StateSuspect {
		t.Fatalf("after the newer bad round: %v", s)
	}
	h.m.onResult(now, orderResult(h.m, true, 1000, nlIP, probe.StatusOK, "x"))
	if s := g.fsm.View().State; s != fsm.StateSuspect {
		t.Fatalf("an older round's ok resumed the group after a newer bad: state %v", s)
	}
}

// T11-12: the system proxy and the checks are those of the newest round
// started, whatever order the rounds finish in.
func TestOlderRoundNeverOverwritesNewerChecks(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("x", cursorExe)))
	h.tbl.set(proc(100, cursorExe))
	h.start()
	h.waitState("x", fsm.StateOK, 15*time.Second)
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	now := h.clk.Now()
	newer := orderResult(h.m, false, 1001, homeIP, probe.StatusOK, "x")
	newer.sysProxy = "http://127.0.0.1:2"
	older := orderResult(h.m, true, 1000, nlIP, probe.StatusOK, "x")
	older.sysProxy = "http://127.0.0.1:1"
	h.m.scopedLive++
	h.m.inflight++
	h.m.onResult(now, newer)
	h.m.onResult(now, older)
	if h.m.sysProxy != newer.sysProxy {
		t.Fatalf("system proxy %q from the older round, want %q", h.m.sysProxy, newer.sysProxy)
	}
	if v := h.m.checks.Tunnel.Value; v != homeIP.String() {
		t.Fatalf("tunnel check %q from the older round, want %s", v, homeIP)
	}
}

// T11-12: a scoped result that is unknown moves only its own group's
// schedule: the regular cadence of every group stays where it was, and a
// group the regular rounds probe gets its own second look on the trouble
// cadence.
func TestScopedResultMovesOnlyItsOwnGroup(t *testing.T) {
	h := slowScopedHarness(t, false) // "slow": idle, traces unknown
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	now := h.clk.Now()
	due := now.Add(ipEveryOnly)
	h.m.nextProbe = due
	h.m.scopedLive++
	h.m.onResult(now, orderResult(h.m, true, 1000, nlIP, probe.StatusUnknown, "slow"))
	if !h.m.nextProbe.Equal(due) {
		t.Fatalf("an idle group's scoped unknown moved the regular round by %v", h.m.nextProbe.Sub(due))
	}
	if h.m.wantGroups["slow"] {
		t.Fatal("an idle group's scoped unknown asked for another round with nobody waiting")
	}
	// A group with running apps: its own next round, on its own cadence.
	h.m.find("slow").fsm.Step(fsm.Input{Kind: fsm.AppsRunning, At: now})
	h.m.scopedLive++
	h.m.onResult(now, orderResult(h.m, true, 1001, nlIP, probe.StatusUnknown, "slow"))
	if !h.m.nextProbe.Equal(due) {
		t.Fatalf("a scoped unknown moved the regular round by %v", h.m.nextProbe.Sub(due))
	}
	if !h.m.wantGroups["slow"] {
		t.Fatal("a running group's scoped unknown got no second look of its own")
	}
}

// T11-12: a group has at most one round in flight, regular or scoped. A
// regular round that falls due answers a waiting request of its group; a
// request waits while the group's regular round runs.
func TestOneRoundPerGroupOfAnyKind(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("x", cursorExe)))
	h.tbl.set(proc(100, cursorExe))
	h.start()
	h.waitState("x", fsm.StateOK, 15*time.Second)
	h.settle()
	h.m.mu.Lock()
	g := h.m.find("x")
	now := h.clk.Now()
	reg0, sc0 := h.m.regularRounds, h.m.scopedRounds
	h.m.wantGroups["x"], g.scopedAt, h.m.wantProbe = true, now.Add(-time.Hour), true
	h.m.maybeProbe(now)
	if reg, sc := h.m.regularRounds-reg0, h.m.scopedRounds-sc0; reg != 1 || sc != 0 {
		t.Fatalf("%d regular and %d scoped rounds of one group started together, want 1 and 0", reg, sc)
	}
	if h.m.wantGroups["x"] {
		t.Fatal("the regular round did not answer the group's request")
	}
	h.m.wantGroups["x"], g.scopedAt = true, now.Add(-time.Hour)
	h.m.maybeProbe(now)
	if sc := h.m.scopedRounds - sc0; sc != 0 {
		t.Fatal("a scoped round started while the group's regular round ran")
	}
	h.m.mu.Unlock()
	h.settle() // the request is answered once the regular round is in
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if sc := h.m.scopedRounds - sc0; sc != 1 || h.m.wantGroups["x"] {
		t.Fatalf("%d scoped rounds after the regular one, want 1 (request pending: %v)", sc, h.m.wantGroups["x"])
	}
}

// T11-12: a regular round that falls due while a group's own round runs
// leaves that group out (and is not held back by it, T11-11); the route
// check and the probe at once it was for are owed to the group and come in
// its next round.
func TestRegularRoundLeavesOutGroupInFlight(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\u\AppData\Local`)
	b := settings.Group{ID: "b", Name: "b", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
	h := newHarness(t, protOnly(pathGroup("a", cursorExe), b))
	h.tbl.set(proc(100, cursorExe), proc(101, `C:\Users\u\AppData\Local\AnthropicClaude\claude.exe`))
	h.start()
	h.waitState("a", fsm.StateOK, 15*time.Second)
	h.waitState("b", fsm.StateOK, 15*time.Second)
	h.settle()
	h.m.mu.Lock()
	ga, gb := h.m.find("a"), h.m.find("b")
	now := h.clk.Now()
	sc0 := h.m.scopedRounds
	h.m.nextProbe, h.m.nextRoute, h.m.wantProbe, h.m.routeDue = now.Add(time.Hour), now.Add(time.Hour), false, false
	h.m.wantGroups["b"], gb.scopedAt = true, now.Add(-time.Hour)
	h.m.maybeProbe(now) // b's own round
	scoped := gb.flight
	if scoped == 0 || ga.flight != 0 {
		t.Fatalf("flights a=%d b=%d after b's request, want only b", ga.flight, gb.flight)
	}
	h.m.wantProbe, h.m.routeDue = true, true // an event: a round and a route check at once
	h.m.maybeProbe(now)
	if ga.flight != h.m.seq || ga.flight == scoped {
		t.Fatalf("a's flight %d, want the regular round %d", ga.flight, h.m.seq)
	}
	if gb.flight != scoped {
		t.Fatalf("b is in round %d too, want only its own round %d", gb.flight, scoped)
	}
	if !gb.routeOwed || !gb.probeOwed {
		t.Fatalf("left-out b owes route=%v probe=%v, want both", gb.routeOwed, gb.probeOwed)
	}
	h.m.mu.Unlock()
	h.settle() // both rounds are in; b's owed round is asked for
	tr0 := h.pr.traces("claude.ai")
	h.run(scopedEvery)
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if sc := h.m.scopedRounds - sc0; sc != 2 {
		t.Fatalf("%d scoped rounds of b, want its own and the owed one", sc)
	}
	if gb.routeOwed || gb.probeOwed {
		t.Fatal("b still owes after its next round")
	}
	if h.pr.traces("claude.ai") == tr0 {
		t.Fatal("b's owed round did not check its route")
	}
}

// T11-12: while every group a due regular round would probe has its own
// round in flight, the loop neither starts the round nor wakes for it.
func TestDueRoundWaitsWhileEveryGroupIsInFlight(t *testing.T) {
	h := slowScopedHarness(t, false) // "fast" running, "slow" idle
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	g := h.m.find("fast")
	now := h.clk.Now()
	reg0 := h.m.regularRounds
	h.m.nextScan, h.m.nextProbe = now.Add(scanSlow), now
	g.flight = 1 << 40 // its own round runs
	defer func() { g.flight = 0 }()
	if w := h.m.nextWake(now); w.Sub(now) < scanSlow {
		t.Fatalf("woke in %v for a round no group can join, want %v", w.Sub(now), scanSlow)
	}
	h.m.maybeProbe(now)
	if h.m.regularRounds != reg0 {
		t.Fatal("a regular round started with every group in flight")
	}
}

// CI-4: the loop arms its timer for the wake it computed even when the
// clock moved during the iteration (a scan that took time, or a test that
// advanced the fake clock while a poked loop was still running). It used
// to arm the wait relative to the time read at the top of the iteration,
// so it slept that much past the wake (TestRunAdoptsNothingWithoutHold
// failed on a Windows runner: armed at now, never woken).
func TestLoopWakesOnTimeWhenClockMovesDuringIteration(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(3 * time.Second)
	var hooked atomic.Bool
	h.tbl.setOnSnap(func() {
		if hooked.CompareAndSwap(false, true) {
			h.clk.Advance(100 * time.Millisecond) // this scan took 100 ms
		}
	})
	for i := 0; i < 40 && !hooked.Load(); i++ {
		h.run(250 * time.Millisecond)
	}
	if !hooked.Load() {
		t.Fatal("no scan in 10 s")
	}
	h.m.mu.Lock()
	at := h.m.armedAt
	h.m.mu.Unlock()
	if d := at.Sub(h.clk.Now()); d > 0 {
		h.clk.Advance(d) // exactly the wake the loop armed for
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.m.mu.Lock()
		woke := h.m.armedAt.After(at) && h.m.blocked
		h.m.mu.Unlock()
		if woke {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the loop armed for %v did not wake when the clock reached it", at.Sub(t0))
		}
		time.Sleep(time.Millisecond)
	}
}
