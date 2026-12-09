package protect

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// ---- fake clock ----

type waiter struct {
	at time.Time
	ch chan time.Time
}

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
}

func newClock() *fakeClock { return &fakeClock{now: t0} }

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, waiter{c.now.Add(d), ch})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if !w.at.After(c.now) {
			w.ch <- c.now
			continue
		}
		kept = append(kept, w)
	}
	c.waiters = kept
}

// ---- fake process table ----

type fakeTable struct {
	mu        sync.Mutex
	procs     []ptable.Proc
	snapshots int
	fail      int // the next fail snapshots fail
	// onSnap runs after each snapshot, on the manager's loop (a scan that
	// takes time moves the fake clock from it).
	onSnap func()
}

func (f *fakeTable) Snapshot() ([]ptable.Proc, error) {
	f.mu.Lock()
	hook := f.onSnap
	defer func() {
		if hook != nil {
			hook()
		}
	}()
	defer f.mu.Unlock()
	f.snapshots++
	if f.fail > 0 {
		f.fail--
		return nil, errors.New("process table unavailable")
	}
	return slices.Clone(f.procs), nil
}

func (f *fakeTable) setOnSnap(fn func()) { f.mu.Lock(); f.onSnap = fn; f.mu.Unlock() }

func (f *fakeTable) set(ps ...ptable.Proc) { f.mu.Lock(); f.procs = ps; f.mu.Unlock() }
func (f *fakeTable) add(p ptable.Proc)     { f.mu.Lock(); f.procs = append(f.procs, p); f.mu.Unlock() }
func (f *fakeTable) count() int            { f.mu.Lock(); defer f.mu.Unlock(); return f.snapshots }

func proc(pid int, image string) ptable.Proc {
	return ptable.Proc{ID: sysapi.ProcID{PID: pid, Created: t0.Add(-time.Hour).Add(time.Duration(pid) * time.Millisecond)},
		PPID: 1, Image: image}
}

// ---- fake process control (never touches a process) ----

type fakeControl struct {
	mu                        sync.Mutex
	suspends, resumes, closes map[int]int
	calls                     []string
	failSuspend               map[int]error
	failResume                map[int]error
}

func newControl() *fakeControl {
	return &fakeControl{suspends: map[int]int{}, resumes: map[int]int{}, closes: map[int]int{}}
}

func (c *fakeControl) Suspend(id sysapi.ProcID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.suspends[id.PID]++
	c.calls = append(c.calls, "suspend")
	return c.failSuspend[id.PID]
}

func (c *fakeControl) Resume(id sysapi.ProcID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resumes[id.PID]++
	c.calls = append(c.calls, "resume")
	return c.failResume[id.PID]
}

func (c *fakeControl) Terminate(id sysapi.ProcID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closes[id.PID]++
	c.calls = append(c.calls, "terminate")
	return nil
}

func (c *fakeControl) get(m map[int]int, pid int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return m[pid]
}

// ---- fake engine ----

type fakeEngine struct {
	mu  sync.Mutex
	st  engine.State
	cfg []byte
}

func (e *fakeEngine) State() engine.State { e.mu.Lock(); defer e.mu.Unlock(); return e.st }
func (e *fakeEngine) Config() []byte      { e.mu.Lock(); defer e.mu.Unlock(); return e.cfg }
func (e *fakeEngine) XrayPID() int        { return 0 }
func (e *fakeEngine) set(f func(*engine.State)) {
	e.mu.Lock()
	f(&e.st)
	e.mu.Unlock()
}

func connected(profile, ip, country string) engine.State {
	return engine.State{Phase: engine.Connected, Profile: profile, Country: country,
		Check: engine.CheckResult{Status: engine.OK, IPv4: ip, At: t0}}
}

// ---- fake probes ----

var (
	nlIP   = netip.MustParseAddr("203.0.113.10") // allowed: NL
	homeIP = netip.MustParseAddr("198.51.100.7") // home: RU
)

type fakeProbes struct {
	mu      sync.Mutex
	ip4     map[PathKind]netip.Addr // per path kind; missing: no answers
	trace   map[string]probe.TraceResult
	paths   []PathSpec
	gate    chan struct{} // when set, IP waits for a value
	ipCalls int
	traced  map[string]int // trace calls per host
	proxy   string
	// slowHost: a trace of this host answers only after slow of fake
	// time (a probe that runs into its timeout); clk is that clock.
	slowHost string
	slow     time.Duration
	clk      *fakeClock
	// ip6 overrides the raw IPv6 status. By default it is what a real
	// probe gives behind an IPv4-only exit: unknown with no answers on a
	// proxied path (the proxy answers 502, or 200 and closes), none on a
	// direct one (the OS has no IPv6 route).
	ip6    probe.Status
	direct map[PathKind]bool // path kinds that resolve to no proxy
	// odd, when valid, is the third IPv4 service's answer: one service the
	// user's VPN routes around (protection-only split routing).
	odd netip.Addr
}

func newProbes() *fakeProbes {
	return &fakeProbes{ip4: map[PathKind]netip.Addr{PathSystem: nlIP, PathEnv: nlIP, PathDirect: nlIP}, trace: map[string]probe.TraceResult{}, traced: map[string]int{}}
}

func (f *fakeProbes) IP(ctx context.Context, p PathSpec, family int, gen uint64) probe.Result {
	f.mu.Lock()
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return probe.Result{Gen: gen, Status: probe.StatusUnknown}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ipCalls++
	f.paths = append(f.paths, p)
	if family == 6 {
		st := f.ip6
		switch {
		case st != "":
		case f.isProxied(p):
			st = probe.StatusUnknown
		default:
			st = probe.StatusNone
		}
		return probe.Result{Gen: gen, Status: st}
	}
	a, ok := f.ip4[p.Kind]
	if !ok {
		return probe.Result{Gen: gen, Status: probe.StatusUnknown}
	}
	c := a
	if f.odd.IsValid() {
		c = f.odd
	}
	return probe.Result{Gen: gen, Status: probe.StatusOK, Answers: []rules.Answer{{Service: "a", Addr: a}, {Service: "b", Addr: a}, {Service: "c", Addr: c}}}
}

func (f *fakeProbes) Trace(ctx context.Context, p PathSpec, host string, gen uint64) probe.TraceResult {
	f.mu.Lock()
	f.traced[host]++
	if f.slowHost == host && f.clk != nil {
		wait := f.clk.After(f.slow)
		f.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
		}
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	if r, ok := f.trace[host]; ok {
		r.Gen = gen
		return r
	}
	a := f.ip4[p.Kind]
	return probe.TraceResult{Gen: gen, IP: a, Loc: countryOf(a), Status: probe.StatusOK}
}

func (f *fakeProbes) Resolver(context.Context, uint64) probe.DNSResult {
	return probe.DNSResult{Status: probe.StatusUnknown}
}
func (f *fakeProbes) TimeZone() string               { return "NL" }
func (f *fakeProbes) Country(a netip.Addr) string    { return countryOf(a) }
func (f *fakeProbes) SystemProxyURL() string         { f.mu.Lock(); defer f.mu.Unlock(); return f.proxy }
func (f *fakeProbes) setIP(k PathKind, a netip.Addr) { f.mu.Lock(); f.ip4[k] = a; f.mu.Unlock() }
func (f *fakeProbes) isProxied(p PathSpec) bool      { return p.Kind != PathDirect && !f.direct[p.Kind] }

func (f *fakeProbes) Proxied(_ context.Context, p PathSpec) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.isProxied(p)
}

func (f *fakeProbes) calls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.ipCalls }
func (f *fakeProbes) traces(host string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.traced[host]
}
func (f *fakeProbes) setTrace(host string, r *probe.TraceResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r == nil {
		delete(f.trace, host)
		return
	}
	f.trace[host] = *r
}
func (f *fakeProbes) usedPaths() []PathSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths)
}

func countryOf(a netip.Addr) string {
	switch a {
	case nlIP:
		return "NL"
	case homeIP:
		return "RU"
	}
	return ""
}

// ---- harness ----

const claudeExe = `C:\Apps\Claude\claude.exe`
const cursorExe = `C:\Apps\Cursor\Cursor.exe`

func nlRule() settings.Rule { return settings.Rule{Countries: []string{"NL"}} }

func protOnly(groups ...settings.Group) settings.Protection {
	return settings.Protection{Enabled: true, Mode: settings.ModeProtectionOnly, CloseAfterSec: 60, Groups: groups}
}

func pathGroup(id, exe string) settings.Group {
	return settings.Group{ID: id, Name: id, Apps: []settings.AppRef{{Path: exe}}, Rule: nlRule()}
}

type harness struct {
	t       *testing.T
	m       *Manager
	clk     *fakeClock
	tbl     *fakeTable
	ctl     *fakeControl
	pr      *fakeProbes
	eng     *fakeEngine
	net     chan netwatch.Event
	saved   []settings.Protection
	events  []history.Event
	evMu    sync.Mutex
	dir     string
	stop    func()
	done    chan struct{}
	pc      sysapi.ProcessControl
	bypass  map[int]bool
	gateway string
	gwErr   error
	own     match.Own
	holds   *fakeHolds
	polite  *fakePolite
	devOn   atomic.Bool // dev-tools routing (Deps.DevToolsOn)
}

type hopt func(*harness, *Deps)

func newHarness(t *testing.T, p settings.Protection, opts ...hopt) *harness {
	t.Helper()
	h := &harness{t: t, clk: newClock(), tbl: &fakeTable{}, ctl: newControl(), pr: newProbes(),
		eng: &fakeEngine{st: connected("p1", nlIP.String(), "NL")}, net: make(chan netwatch.Event, 8),
		dir: t.TempDir(), gwErr: netwatch.ErrNoGateway}
	h.pc = h.ctl
	h.holds = &fakeHolds{h: h}
	h.polite = &fakePolite{remain: map[int]bool{}}
	cur := p
	d := Deps{
		Settings: func() settings.Protection { return cur },
		Save: func(np settings.Protection) error {
			h.evMu.Lock()
			h.saved = append(h.saved, np)
			h.evMu.Unlock()
			cur = np
			return nil
		},
		Table:  h.tbl,
		Engine: h.eng,
		Net:    h.net,
		Clock:  h.clk,
		Own:    func() match.Own { return h.own },
		Probe:  h.pr,
		Record: func(e history.Event) { h.evMu.Lock(); h.events = append(h.events, e); h.evMu.Unlock() },
		Bypass: func(pids []int) map[int]bool {
			out := map[int]bool{}
			for _, p := range pids {
				if h.bypass[p] {
					out[p] = true
				}
			}
			return out
		},
		Hold:       h.holds.hold,
		DevToolsOn: h.devOn.Load,
		Gateway:    func() (string, error) { return h.gateway, h.gwErr },
		Home:       h.dir,
		UserEnv:    func(string) string { return "" },
		GiveUpPath: filepath.Join(h.dir, "giveup.json"),
		ExitsPath:  filepath.Join(h.dir, "exits.json"),
	}
	for _, o := range opts {
		o(h, &d)
	}
	if d.Freezer == nil {
		fz, err := freezer.New(h.pc, filepath.Join(h.dir, "freezes.json"))
		if err != nil {
			t.Fatal(err)
		}
		d.Freezer = fz
	}
	d.Freezer.SetPoliteClose(h.polite.close)
	h.m = New(d)
	return h
}

func (h *harness) start() *harness {
	h.startNoSettle()
	h.settle()
	return h
}

// startNoSettle starts the loop without waiting for it to settle.
func (h *harness) startNoSettle() {
	ctx, cancel := context.WithCancel(context.Background())
	h.done = make(chan struct{})
	go func() { defer close(h.done); h.m.Run(ctx) }()
	h.stop = func() { cancel(); <-h.done }
	h.t.Cleanup(h.stop)
}

func (h *harness) roundsDone() int { h.m.mu.Lock(); defer h.m.mu.Unlock(); return h.m.rounds }

// settle waits until the loop is blocked on a timer that is not due, with
// no probe in flight and nothing queued.
func (h *harness) settle() {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if h.idle() {
			// One more look after a pause catches a wake in progress.
			time.Sleep(time.Millisecond)
			if h.idle() {
				return
			}
		}
		time.Sleep(200 * time.Microsecond)
	}
	h.m.mu.Lock()
	h.t.Logf("not idle: started=%v blocked=%v armed-now=%v inflight=%d scopedLive=%d results=%d kick=%d net=%d want=%v nextScan-now=%v nextProbe-now=%v", h.m.started, h.m.blocked, h.m.armedAt.Sub(h.clk.Now()), h.m.inflight, h.m.scopedLive, len(h.m.results), len(h.m.kick), len(h.net), h.m.wantGroups, h.m.nextScan.Sub(h.clk.Now()), h.m.nextProbe.Sub(h.clk.Now()))
	h.m.mu.Unlock()
	h.t.Fatal("the manager did not settle")
}

// idle: the loop is blocked on a timer that is not due and nothing is
// queued; a probe in flight counts unless the test holds probes at a gate.
func (h *harness) idle() bool {
	h.pr.mu.Lock()
	gated := h.pr.gate != nil || h.pr.slowHost != ""
	h.pr.mu.Unlock()
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.started && h.m.blocked && h.m.armedAt.After(h.clk.Now()) && (gated || h.m.inflight == 0 && h.m.scopedLive == 0) &&
		len(h.m.results) == 0 && len(h.m.kick) == 0 && len(h.net) == 0
}

// waitRounds waits (real time) until n probe results were processed.
func (h *harness) waitRounds(n int) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h.m.mu.Lock()
		r := h.m.rounds
		h.m.mu.Unlock()
		if r >= n {
			return
		}
		time.Sleep(200 * time.Microsecond)
	}
	h.t.Fatalf("only %d probe rounds, want %d", h.m.rounds, n)
}

// slowTraces makes the traces of host take d of fake time (a probe that
// runs into its timeout). A slow probe is in flight across settles, so the
// harness does not wait for it.
func (h *harness) slowTraces(host string, d time.Duration) {
	h.pr.mu.Lock()
	h.pr.slowHost, h.pr.slow, h.pr.clk = host, d, h.clk
	h.pr.mu.Unlock()
}

func (h *harness) setGate(g chan struct{}) { h.pr.mu.Lock(); h.pr.gate = g; h.pr.mu.Unlock() }

func (m *Manager) groupGen(id string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.find(id).fsm.View().Gen
}

// run advances the fake clock by d in small steps, settling after each.
func (h *harness) run(d time.Duration) {
	h.t.Helper()
	const step = 250 * time.Millisecond
	for d > 0 {
		s := min(step, d)
		h.clk.Advance(s)
		h.settle()
		d -= s
	}
}

func (h *harness) group(id string) GroupView {
	h.t.Helper()
	for _, g := range h.m.View().Groups {
		if g.ID == id {
			return g
		}
	}
	h.t.Fatalf("no group %q in the view", id)
	return GroupView{}
}

func (h *harness) history(kind string) []history.Event {
	h.evMu.Lock()
	defer h.evMu.Unlock()
	var out []history.Event
	for _, e := range h.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// ---- fake process holds (T11-8) ----

// fakeHolds holds processes of the fake table: a hold sees its process exit
// when it leaves the table, at the time the test set with exitAt (else when
// first asked).
type fakeHolds struct {
	h      *harness
	mu     sync.Mutex
	exits  map[sysapi.ProcID]time.Time
	opened int
	closed int
	denied bool // Hold fails (the OS cannot hold it)
}

func (f *fakeHolds) exitAt(id sysapi.ProcID, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exits == nil {
		f.exits = map[sysapi.ProcID]time.Time{}
	}
	f.exits[id] = at
}

func (f *fakeHolds) hold(id sysapi.ProcID) (ProcHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.denied {
		return nil, ErrHoldUnsupported
	}
	f.opened++
	return &fakeHold{f: f, id: id}, nil
}

func (f *fakeHolds) counts() (opened, closed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened, f.closed
}

type fakeHold struct {
	f  *fakeHolds
	id sysapi.ProcID
}

func (k *fakeHold) Exited() (time.Time, bool) {
	k.f.h.tbl.mu.Lock()
	alive := slices.ContainsFunc(k.f.h.tbl.procs, func(p ptable.Proc) bool { return sameID(p.ID, k.id) })
	k.f.h.tbl.mu.Unlock()
	if alive {
		return time.Time{}, false
	}
	k.f.mu.Lock()
	defer k.f.mu.Unlock()
	if k.f.exits == nil {
		k.f.exits = map[sysapi.ProcID]time.Time{}
	}
	at, ok := k.f.exits[k.id]
	if !ok {
		at = k.f.h.clk.Now()
		k.f.exits[k.id] = at
	}
	return at, true
}

func (k *fakeHold) Close() { k.f.mu.Lock(); k.f.closed++; k.f.mu.Unlock() }

// ---- fake polite close (never touches a process) ----

// fakePolite stands in for politeclose.Close: every process closes except
// the PIDs in remain; with gate set it waits until the gate is closed.
type fakePolite struct {
	mu     sync.Mutex
	remain map[int]bool
	gate   chan struct{}
	asked  [][]sysapi.ProcID
	grace  time.Duration
}

func (f *fakePolite) close(ids []sysapi.ProcID, grace time.Duration) (closed, remaining []sysapi.ProcID) {
	f.mu.Lock()
	f.asked = append(f.asked, slices.Clone(ids))
	f.grace = grace
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		if f.remain[id.PID] {
			remaining = append(remaining, id)
		} else {
			closed = append(closed, id)
		}
	}
	return closed, remaining
}

func (f *fakePolite) calls() [][]sysapi.ProcID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}
