package protect

import (
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
)

// childOf is a process started by parent a moment after it.
func childOf(pid int, parent int, image string) (p ptable.Proc) {
	p = proc(pid, image)
	p.PPID = parent
	return p
}

// I1: the user ends a frozen app's main process; its frozen child is no
// longer matched (no live root), yet it stays frozen and a member of the
// group until a positive verdict, and is closed by the timer otherwise.
func TestRootKilledWhileFrozenKeepsChildFrozen(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe), childOf(101, 100, `C:\Windows\curl.exe`))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Disconnected })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateSuspect, time.Second)
	if h.ctl.get(h.ctl.suspends, 101) != 1 {
		t.Fatal("the child was not frozen")
	}
	h.tbl.set(childOf(101, 100, `C:\Windows\curl.exe`)) // the root was ended in Task Manager
	h.run(5 * time.Second)
	if g := h.group("claude"); g.State != fsm.StateSuspect {
		t.Fatalf("group %+v, want still frozen", g)
	}
	if h.ctl.get(h.ctl.resumes, 101) != 0 {
		t.Fatal("the orphaned child was resumed with the tunnel down")
	}
	if p := h.group("claude").Apps[0].Procs; p != 1 {
		t.Fatalf("the survivor is not shown in its app (procs %d)", p)
	}
	h.run(60 * time.Second)
	if h.ctl.get(h.ctl.closes, 101) != 1 || h.ctl.get(h.ctl.resumes, 101) != 0 {
		t.Fatalf("closes %d resumes %d, want closed while frozen", h.ctl.get(h.ctl.closes, 101), h.ctl.get(h.ctl.resumes, 101))
	}
}

// I1: the survivor is resumed by a fresh ok verdict, and then the group,
// which matches nothing any more, goes idle.
func TestSurvivorResumedOnlyByOKVerdict(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe), childOf(101, 100, `C:\Windows\curl.exe`))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.eng.set(func(s *engine.State) { s.Phase = engine.Disconnected })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateSuspect, time.Second)
	h.tbl.set(childOf(101, 100, `C:\Windows\curl.exe`))
	h.run(5 * time.Second)
	if h.ctl.get(h.ctl.resumes, 101) != 0 {
		t.Fatal("resumed without a verdict")
	}
	h.eng.set(func(s *engine.State) { *s = connected("p1", nlIP.String(), "NL") })
	h.m.EngineChanged()
	h.waitState("claude", fsm.StateIdle, 15*time.Second)
	if h.ctl.get(h.ctl.resumes, 101) != 1 {
		t.Fatalf("resumes %d, want 1 after the ok verdict", h.ctl.get(h.ctl.resumes, 101))
	}
}

// I3: connections the system proxy's own bypass list sends direct (LAN,
// link-local) are not a leak.
func TestLANIsNotBypass(t *testing.T) {
	var conns []tcpConn
	pid := 10
	for _, a := range []string{"192.168.1.5", "10.0.0.8", "172.16.4.4", "172.31.255.1", "169.254.10.10", "fe80::1", "fd12:3456::1", "127.0.0.1", "::1"} {
		conns = append(conns, tcpConn{pid: pid, remote: netip.MustParseAddr(a), state: tcpEstablished})
		pid++
	}
	conns = append(conns, tcpConn{pid: 50, remote: netip.MustParseAddr("172.32.0.1"), state: tcpEstablished},
		tcpConn{pid: 51, remote: netip.MustParseAddr("::ffff:192.168.0.1"), state: tcpEstablished})
	pids := []int{50, 51}
	for p := 10; p < pid; p++ {
		pids = append(pids, p)
	}
	got := bypassing(conns, pids)
	if len(got) != 1 || !got[50] {
		t.Fatalf("bypass %v, want only 50 (172.32.0.1 is public)", got)
	}
}

// M4: while the user paused protection nothing is checked, so no leak is
// recorded either.
func TestNoLeakRecordedWhilePaused(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if err := h.m.Pause(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	h.bypass = map[int]bool{100: true}
	h.run(20 * time.Second)
	if l := h.history("leak"); len(l) != 0 {
		t.Fatalf("leak events while paused: %+v", l)
	}
	if a := h.group("claude").Apps[0]; a.Bypass {
		t.Fatalf("bypass shown while paused: %+v", a)
	}
}

// M5: the bypass flag belongs to the process, not to its PID: a new
// process under a reused PID does not inherit it.
func TestBypassKeyedByProcID(t *testing.T) {
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)))
	h.bypass = map[int]bool{100: true}
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(6 * time.Second)
	if a := h.group("claude").Apps[0]; a.Status != StatusBypass {
		t.Fatalf("app %+v, want bypass", a)
	}
	h.m.mu.Lock()
	h.m.nextBypass = h.clk.Now().Add(time.Hour) // no TCP-table read from here on
	h.m.mu.Unlock()
	reused := proc(100, claudeExe)
	reused.ID.Created = reused.ID.Created.Add(time.Minute)
	h.tbl.set(reused)
	h.run(3 * time.Second) // scans see the new process
	if a := h.group("claude").Apps[0]; a.Status == StatusBypass || a.Bypass {
		t.Fatalf("a reused PID inherited the bypass flag: %+v", a)
	}
}

// M1: turning protection off ends a pause; on again, the view no longer
// says paused while the groups check.
func TestDisableEndsPause(t *testing.T) {
	p := tunnelMode(pathGroup("claude", claudeExe))
	h := newHarness(t, p)
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	if err := h.m.Pause(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	off := p
	off.Enabled = false
	if err := h.m.Configure(off); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Configure(p); err != nil {
		t.Fatal(err)
	}
	h.run(time.Second)
	v := h.m.View()
	if v.PausedUntil != nil {
		t.Fatalf("still paused until %v after off and on", v.PausedUntil)
	}
	if s := h.group("claude").State; s == fsm.StatePaused {
		t.Fatal("group still paused")
	}
}

// I6: a netwatch that did not start is a warning of the view.
func TestNetwatchUnavailableWarned(t *testing.T) {
	var up atomic.Bool
	h := newHarness(t, tunnelMode(pathGroup("claude", claudeExe)), func(_ *harness, d *Deps) {
		d.NetwatchOK = up.Load
	})
	h.start()
	if w := h.m.View().Warnings; !slices.Contains(w, "netwatch_unavailable") {
		t.Fatalf("warnings %v, want netwatch_unavailable", w)
	}
	up.Store(true)
	if w := h.m.View().Warnings; slices.Contains(w, "netwatch_unavailable") {
		t.Fatalf("warnings %v after netwatch started", w)
	}
}
