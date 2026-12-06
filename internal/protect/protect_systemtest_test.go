//go:build systemtest && windows

package protect

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/proc/testguard"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/systest"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

// The live protection tests (Task 15): the manager as the daemon runs it
// (the real process table, freezer and journal, TCP table and clock, real
// IP probes against two local echo services) with the live process
// control behind testguard, so that it acts on nothing this test did not
// spawn. Only the tunnel is the test's: an engine view it switches between
// connected and down, passing each change on as the daemon's event pump
// does (EngineChanged). Its exit is the address the echo services see.

func TestMain(m *testing.M) { systest.Main(m) }

// liveControl is the live process control behind testguard: anything this
// test did not spawn is refused before any OS call. It notes when each
// action on a process succeeded.
type liveControl struct {
	mu                        sync.Mutex
	suspends, resumes, closes map[int][]time.Time
}

func newLiveControl() *liveControl {
	return &liveControl{suspends: map[int][]time.Time{}, resumes: map[int][]time.Time{}, closes: map[int][]time.Time{}}
}

func (c *liveControl) act(id sysapi.ProcID, do func(sysapi.ProcID) error, log map[int][]time.Time) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	if err := do(id); err != nil {
		return err
	}
	c.mu.Lock()
	log[id.PID] = append(log[id.PID], time.Now())
	c.mu.Unlock()
	return nil
}

func (c *liveControl) Suspend(id sysapi.ProcID) error   { return c.act(id, freeze.Suspend, c.suspends) }
func (c *liveControl) Resume(id sysapi.ProcID) error    { return c.act(id, freeze.Resume, c.resumes) }
func (c *liveControl) Terminate(id sysapi.ProcID) error { return c.act(id, freeze.Terminate, c.closes) }

func (c *liveControl) times(log map[int][]time.Time, pid int) []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(log[pid])
}

// liveTunnel is the test's tunnel: connected with the echo services' view
// of this host as its exit, or down.
type liveTunnel struct {
	mu sync.Mutex
	up bool
}

func (e *liveTunnel) set(up bool) { e.mu.Lock(); e.up = up; e.mu.Unlock() }

func (e *liveTunnel) State() engine.State {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.up {
		return engine.State{Phase: engine.Disconnected}
	}
	return engine.State{Phase: engine.Connected, Profile: "live", Country: "NL",
		Check: engine.CheckResult{Status: engine.OK, IPv4: "127.0.0.1", At: time.Now()}}
}

func (*liveTunnel) Config() []byte { return nil }

// echoProbes asks the local echo services (each answers the caller's
// address) through probe.IP: the real probe, with no service outside this
// host. IPv6 has no egress here (none), the other checks are not part of a
// path-rule group's verdict.
type echoProbes struct{ services []string }

func (p echoProbes) IP(ctx context.Context, _ PathSpec, family int, gen uint64) probe.Result {
	if family == 6 {
		return probe.Result{Gen: gen, Status: probe.StatusNone}
	}
	return probe.IP(ctx, probe.Direct(), 4, p.services, gen)
}
func (echoProbes) Trace(_ context.Context, _ PathSpec, _ string, gen uint64) probe.TraceResult {
	return probe.TraceResult{Gen: gen, Status: probe.StatusUnknown}
}
func (echoProbes) Resolver(context.Context, uint64) probe.DNSResult {
	return probe.DNSResult{Status: probe.StatusUnknown}
}
func (echoProbes) TimeZone() string                       { return "" }
func (echoProbes) Country(netip.Addr) string              { return "" }
func (echoProbes) SystemProxyURL() string                 { return "" }
func (echoProbes) Proxied(context.Context, PathSpec) bool { return true }

func startEchoes(t *testing.T) []string {
	var out []string
	for range 2 {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			fmt.Fprintln(w, host)
		}))
		t.Cleanup(s.Close)
		out = append(out, s.URL+"/ip")
	}
	return out
}

type liveRig struct {
	t       *testing.T
	m       *Manager
	ctl     *liveControl
	tun     *liveTunnel
	journal string
}

// startLive runs the manager with one tunnel-only group whose app is the
// exact image path (the testguard child binary), the tunnel connected.
func startLive(t *testing.T, image string, closeAfter int) *liveRig {
	t.Helper()
	dir := t.TempDir()
	r := &liveRig{t: t, ctl: newLiveControl(), tun: &liveTunnel{up: true}, journal: filepath.Join(dir, "freezes.json")}
	fz, err := freezer.New(r.ctl, r.journal)
	if err != nil {
		t.Fatal(err)
	}
	self := sysapi.ProcID{PID: os.Getpid()}
	self.Created, _ = ptable.Created(self.PID)
	p := settings.Protection{Enabled: true, Mode: settings.ModeTunnel, CloseAfterSec: closeAfter,
		Groups: []settings.Group{{ID: "guard", Name: "Guard", Apps: []settings.AppRef{{Path: image}},
			Rule: settings.Rule{TunnelOnly: true}}}}
	r.m = New(Deps{
		Settings: func() settings.Protection { return p },
		Table:    ptable.New(),
		Freezer:  fz,
		Engine:   r.tun,
		Clock:    xrayrun.RealClock{},
		Own:      func() match.Own { return match.Own{PIDs: []sysapi.ProcID{self}} },
		Probe:    echoProbes{services: startEchoes(t)},
		Gateway:  func() (string, error) { return "", fmt.Errorf("no gateway in this test") },
		Home:     dir,
		UserEnv:  func(string) string { return "" },
		RunsPath: filepath.Join(dir, "runs.json"),
		Logf:     t.Logf,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func (r *liveRig) group() GroupView {
	v := r.m.View()
	if len(v.Groups) != 1 {
		r.t.Fatalf("view %+v", v)
	}
	return v.Groups[0]
}

func (r *liveRig) waitGroup(want string, within time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for string(r.group().State) != want {
		if time.Now().After(deadline) {
			r.t.Fatalf("group %+v, want %s within %v", r.group(), want, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// setTunnel switches the tunnel and passes the change on (the event pump).
func (r *liveRig) setTunnel(up bool) time.Time {
	r.tun.set(up)
	at := time.Now()
	r.m.EngineChanged()
	return at
}

// waitSuspended waits until each of ids was suspended and fails unless it
// was within budget of since.
func (r *liveRig) waitSuspended(since time.Time, budget time.Duration, what string, ids ...sysapi.ProcID) {
	r.t.Helper()
	deadline := time.Now().Add(budget + 5*time.Second)
	for _, id := range ids {
		for len(r.ctl.times(r.ctl.suspends, id.PID)) == 0 {
			if time.Now().After(deadline) {
				r.t.Fatalf("%s: pid %d was not suspended (group %+v)", what, id.PID, r.group())
			}
			time.Sleep(5 * time.Millisecond)
		}
		took := r.ctl.times(r.ctl.suspends, id.PID)[0].Sub(since)
		r.t.Logf("%s: pid %d suspended %v after", what, id.PID, took.Round(time.Millisecond))
		if took > budget {
			r.t.Errorf("%s: pid %d suspended %v after, budget %v", what, id.PID, took.Round(time.Millisecond), budget)
		}
	}
}

// readCount reads a testguard counter file (-1: none yet).
func readCount(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return -1
	}
	return n
}

func waitCounting(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		first := readCount(p)
		deadline := time.Now().Add(10 * time.Second)
		for c := readCount(p); c < 0 || c <= first; c = readCount(p) {
			if time.Now().After(deadline) {
				t.Fatalf("counter %s does not advance", p)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// requireStill fails unless no counter moves for 500 ms (each child writes
// every 50 ms while it runs).
func requireStill(t *testing.T, what string, paths ...string) {
	t.Helper()
	before := make([]int, len(paths))
	for i, p := range paths {
		before[i] = readCount(p)
	}
	time.Sleep(500 * time.Millisecond)
	for i, p := range paths {
		if now := readCount(p); now != before[i] {
			t.Fatalf("%s: counter %s moved %d -> %d while frozen", what, filepath.Base(p), before[i], now)
		}
	}
}

// imageAndChild reads id's image as the process table gives it and finds
// its one child (the grandchild of -spawn).
func imageAndChild(t *testing.T, id sysapi.ProcID, wantChild bool) (string, sysapi.ProcID) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		procs, err := ptable.New().Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		image := ""
		var kids []sysapi.ProcID
		for _, p := range procs {
			if p.ID.PID == id.PID && p.ID.Created.Equal(id.Created) {
				image = p.Image
			}
			if p.PPID == id.PID && !p.ID.Created.Before(id.Created) {
				kids = append(kids, p.ID)
			}
		}
		switch {
		case image != "" && !wantChild:
			return image, sysapi.ProcID{}
		case image != "" && len(kids) == 1:
			return image, kids[0]
		case time.Now().After(deadline):
			t.Fatalf("pid %d: image %q, children %v", id.PID, image, kids)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitExit(t *testing.T, id sysapi.ProcID, within time.Duration) time.Time {
	t.Helper()
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(id.PID))
	if err != nil {
		return time.Now() // already gone
	}
	defer windows.CloseHandle(h)
	if ev, err := windows.WaitForSingleObject(h, uint32(within.Milliseconds())); err != nil || ev != windows.WAIT_OBJECT_0 {
		t.Fatalf("pid %d did not exit within %v (%d %v)", id.PID, within, ev, err)
	}
	return time.Now()
}

// TestLiveTunnelLossFreezesTreeResumesOnce: a group whose rule is the exact
// path of this test's helper child. The tunnel drops: the child and its
// grandchild stop within 1 s. A new child started while the group is frozen
// stops within one scan. The tunnel comes back: each is resumed once and
// runs again.
func TestLiveTunnelLossFreezesTreeResumesOnce(t *testing.T) {
	systest.Require(t)
	bin := testguard.ChildBinary(t)
	dir := t.TempDir()
	ca, cg, cn := filepath.Join(dir, "a"), filepath.Join(dir, "g"), filepath.Join(dir, "n")
	a := testguard.SpawnBinary(t, bin, "-counter", ca, "-spawn", "-grandchild-counter", cg)
	waitCounting(t, ca, cg)
	image, g := imageAndChild(t, a, true)
	if err := testguard.Check(g); err != nil {
		t.Fatalf("the grandchild is not the test's: %v", err)
	}

	r := startLive(t, image, 600)
	r.waitGroup("ok", 30*time.Second)
	if v := r.group(); len(v.Apps) != 1 || v.Apps[0].Procs != 2 {
		t.Fatalf("group %+v, want the child and its grandchild", v)
	}

	down := r.setTunnel(false)
	r.waitSuspended(down, time.Second, "tunnel down", a, g)
	requireStill(t, "tunnel down", ca, cg)
	if v := r.group(); v.State != "suspect" || v.Reason != "tunnel_down" || v.Apps[0].Status != StatusFrozen {
		t.Fatalf("group %+v, want frozen for tunnel_down", v)
	}

	n := testguard.SpawnBinary(t, bin, "-counter", cn)
	r.waitSuspended(time.Now(), scanFast+250*time.Millisecond, "started while frozen", n)
	requireStill(t, "started while frozen", cn)

	r.setTunnel(true)
	r.waitGroup("ok", 30*time.Second)
	waitCounting(t, ca, cg, cn)
	time.Sleep(3 * time.Second) // a second resume would come with a later round
	for _, id := range []sysapi.ProcID{a, g, n} {
		if s, re := len(r.ctl.times(r.ctl.suspends, id.PID)), len(r.ctl.times(r.ctl.resumes, id.PID)); s != 1 || re != 1 {
			t.Errorf("pid %d: suspended %d, resumed %d times; want once each", id.PID, s, re)
		}
	}
	if es, err := freezer.Load(r.journal); err != nil || len(es) != 0 {
		t.Fatalf("journal after the resume: %+v %v", es, err)
	}
}

// TestLiveTunnelDownClosesAfterCloseAfterSec: with CloseAfterSec 3 a tunnel
// that stays down closes the child and its grandchild (terminated while
// frozen, never resumed) and leaves the journal empty.
func TestLiveTunnelDownClosesAfterCloseAfterSec(t *testing.T) {
	systest.Require(t)
	bin := testguard.ChildBinary(t)
	dir := t.TempDir()
	ca, cg := filepath.Join(dir, "a"), filepath.Join(dir, "g")
	a := testguard.SpawnBinary(t, bin, "-counter", ca, "-spawn", "-grandchild-counter", cg)
	waitCounting(t, ca, cg)
	image, g := imageAndChild(t, a, true)

	r := startLive(t, image, 3)
	r.waitGroup("ok", 30*time.Second)
	down := r.setTunnel(false)
	r.waitSuspended(down, time.Second, "tunnel down", a, g)
	for _, id := range []sysapi.ProcID{a, g} {
		took := waitExit(t, id, 10*time.Second).Sub(down)
		t.Logf("pid %d exited %v after the tunnel dropped", id.PID, took.Round(time.Millisecond))
		if took < 3*time.Second {
			t.Errorf("pid %d closed %v after the drop, before CloseAfterSec (3 s)", id.PID, took)
		}
		if c, re := len(r.ctl.times(r.ctl.closes, id.PID)), len(r.ctl.times(r.ctl.resumes, id.PID)); c != 1 || re != 0 {
			t.Errorf("pid %d: terminated %d, resumed %d times; want terminated once, never resumed", id.PID, c, re)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		es, err := freezer.Load(r.journal)
		if err == nil && len(es) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal after the close: %+v %v", es, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if v := r.group(); v.State != "closed" {
		t.Fatalf("group %+v, want closed", v)
	}
}

// TestLiveBypassIsReported: a protected child with a connection straight to
// 1.1.1.1:443 (around the system proxy of our mode) is reported bypass
// (D4), and it is only reported: the group stays ok, nothing is frozen.
func TestLiveBypassIsReported(t *testing.T) {
	systest.Require(t)
	bin := testguard.ChildBinary(t)
	a := testguard.SpawnBinary(t, bin, "-dial", "1.1.1.1:443")
	image, _ := imageAndChild(t, a, false)

	r := startLive(t, image, 600)
	r.waitGroup("ok", 30*time.Second)
	deadline := time.Now().Add(30 * time.Second)
	for {
		v := r.group()
		if len(v.Apps) == 1 && v.Apps[0].Bypass && v.Apps[0].Status == StatusBypass {
			t.Logf("reported: %+v", v.Apps[0])
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("group %+v, want the app reported bypass", v)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if v := r.group(); v.State != "ok" || len(r.ctl.times(r.ctl.suspends, a.PID)) != 0 {
		t.Fatalf("bypass froze the group: %+v", v)
	}
}
