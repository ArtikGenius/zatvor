// Package protect is app protection (stage 2): the manager that watches the
// processes of the user's protected groups, checks where their traffic
// leaves, and freezes, resumes or closes them through the freezer.
//
// The decisions are the per-group automaton's (protect/fsm); the manager
// feeds it inputs (process scans, probe verdicts, tunnel, network and power
// events, user commands) and executes its actions. One goroutine (Run)
// owns the schedule; probes run in their own goroutines and report back.
// Every action on a process goes through the Freezer, so through
// sysapi.ProcessControl on a verified ProcID (the Recorder in safe mode).
package protect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/atomicfile"
	"github.com/ArtikGenius/zatvor/internal/engine"
	hrules "github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

// EngineView is what the manager reads of the connection engine.
type EngineView interface {
	State() engine.State
	// Config is the running Xray config (for the DNS analysis, D5); it is
	// only parsed in memory.
	Config() []byte
}

// ExitsFile is the last confirmed exit country per profile (P3), in the
// data directory.
const ExitsFile = "exits.json"

// Deps is what the manager works with. Table, Freezer, Clock and Probe are
// required; every other nil field has the default named on it.
type Deps struct {
	// Settings is the protection configuration at start; Save persists a
	// new one (Configure, Undo).
	Settings func() settings.Protection
	Save     func(settings.Protection) error
	Table    ptable.Table
	Freezer  *freezer.Freezer
	// Engine is the tunnel (our mode); nil means it is never up.
	Engine EngineView
	// Net is the manager's netwatch channel (P2); nil: no events.
	Net   <-chan netwatch.Event
	Clock xrayrun.Clock
	// Own names Zatvor's own processes (K1). Each PID counts only with its
	// creation time, so a reused PID is never taken for ours; one without
	// matches only a snapshot entry whose creation time could not be read
	// either (which errs toward "not frozen").
	Own   func() match.Own
	Probe ProbeSet
	// Record adds a history event (the daemon's one Log and Notifier).
	Record func(history.Event)
	// Bypass reports which of pids have an established connection that
	// goes around the proxy (default DefaultBypass).
	Bypass func(pids []int) map[int]bool
	// Catalog is the app catalog (default catalog.Load()).
	Catalog []catalog.App
	// Gateway reads the default gateway MAC (default netwatch.GatewayMAC).
	Gateway func() (string, error)
	// Home is the user's home folder (default os.UserHomeDir); UserEnv
	// reads the user's environment (default UserEnv). Both only read.
	Home    string
	UserEnv func(string) string
	// GiveUpPath is the supervisor's give-up marker; ExitsPath the exits
	// file. Empty: not used.
	GiveUpPath string
	ExitsPath  string
	// RunsPath is runs.json, the live "zatvor run" groups (T11-3).
	RunsPath string
	// Hold opens a handle on a tracked run process so its PID stays its
	// own (T11-8); default DefaultHold.
	Hold HoldFunc
	// DevToolsOn reports whether dev-tools routing is on (the shell blocks,
	// wrappers and settings that hand Zatvor's dev-tools inbound to env
	// tools); nil: off. Only then does an env app without a proxy of its
	// own reach the net through that inbound in our tunnel mode; otherwise
	// it goes direct, and that is the path its probe takes (final
	// re-review C1).
	DevToolsOn func() bool
	// NetwatchOK reports whether the network and power watch runs (the
	// daemon's netwatch start returned without error); nil: it does.
	NetwatchOK func() bool
	// Blocker is the privileged helper's per-app network blocking (stage
	// 3a); nil: none, every OnProblem value acts as freeze (D1). New also
	// hands it to the Freezer, which acts through it on the processes our
	// own handle may not touch (R3.8).
	Blocker sysapi.NetBlocker
	// OnChange is told every new View (the daemon publishes the SSE event;
	// the API coalesces it). Called with the manager's lock held: it must
	// not block or call back.
	OnChange func(View)
	Logf     func(format string, args ...any)
}

// group is one protected group.
type group struct {
	cfg      settings.Group
	fsm      *fsm.Group
	running  bool
	procs    []ptable.Proc   // of the last scan
	appProcs [][]ptable.Proc // per app of cfg.Apps
	// appOf is the app (index into cfg.Apps) each process of the group was
	// last matched under: a frozen survivor whose root is gone stays shown
	// and judged under its app (final review I1).
	appOf map[sysapi.ProcID]int
	// dropped are frozen processes of an app the user removed from the
	// group: never kept as survivors (removing an app never holds it).
	dropped  map[sysapi.ProcID]bool
	elevated map[sysapi.ProcID]bool
	// closed are the journaled processes of the last close: still listed
	// while they exit, never acted on again. Any other process seen while
	// the group is closed is a new run (relaunched, or never frozen).
	closed []sysapi.ProcID
	// failed are the processes whose freeze failed (not access denied, not
	// gone; a journal write too) in this episode. They are shown as
	// freeze_failed and tried again with backoff while the group is not ok
	// (T9-7), but never re-arm a closed group; failNoted: the episode's one
	// freeze_failed event was recorded.
	failed    []failedFreeze
	failNoted bool
	ev        evidence
	dns       rules.Verdict // D5 analysis of its services; "" when not analysed
	// split: the last verdict let an IP service that saw a non-allowed
	// address pass, the protected services' own traces being ok (ipVerdict).
	split   bool
	verdict rules.Verdict // the last verdict fed
	// verdictGen is the generation of verdict.
	verdictGen uint64
	// scopedAt is when a round for a request of its own last started;
	// scopedSince is when the current run of requests began (the trouble
	// cadence is counted from it, T11-11).
	scopedAt    time.Time
	scopedSince time.Time
	// flight is the seq of the one round of g in flight, regular or scoped
	// (0: none); applied is the seq of the newest round applied to g. A
	// round started before it is never applied (T11-12).
	flight  uint64
	applied uint64
	// A regular round that left g out while g's own round ran owes g what
	// that round was for: routeOwed, its route traces; probeOwed, a round
	// at once after an event (T11-12).
	routeOwed bool
	probeOwed bool
	leaking   bool // a bypass leak was recorded for the current run
	// run is set for an ad-hoc "zatvor run" group (not in settings).
	run *runState

	// Network blocks (blocks.go). cutSeq and cutTime: for each path
	// (lower-case) of its confirmed block (cut or proxy-only), the
	// confirmed set it joined in (blockState.seq) and the time that set was
	// confirmed; resetSeq: for each process whose connections were all
	// reset, the confirmed set then in force; unresetAt: when a reset last
	// left a process's connections (IPv6) in place, so the next try waits
	// unresetRetry. A process counts as blocked only if it was reset since
	// its path joined, or it started after that (cutCovers). cutErr: why
	// the last cut failed or is not complete (what it does not cover is
	// frozen instead).
	cutSeq    map[string]uint64
	cutTime   map[string]time.Time
	resetSeq  map[sysapi.ProcID]uint64
	unresetAt map[sysapi.ProcID]time.Time
	cutErr    string
	// Polite close (polite.go, D6): closing while one waits for the
	// processes to exit; closeAgain: a Close came meanwhile and runs after
	// it; pending: the processes the last one left running (cut, shown as
	// close_pending) while the group stays closed.
	closing    bool
	closeAgain bool
	pending    []sysapi.ProcID
	// static are the paths of its configuration, seen the images of its
	// trees by lower-case path (D3); argsOnly the processes of trees whose
	// root matched only through its command line, which no path can block;
	// pathOK the processes whose image lies in their tree root's install
	// directory, the only seen images that join the paths (R6-1).
	static   []string
	seen     map[string]string
	argsOnly map[sysapi.ProcID]bool
	pathOK   map[sysapi.ProcID]bool
}

// evidence is what the probes of one generation of a group found.
type evidence struct {
	gen    uint64
	ip     map[PathSpec]ipPair
	traces map[traceKey]probe.TraceResult
}

// ipPair is the IP check of one path; proxied: its IPv6 leaves through a
// proxy (probe.ProxiedIPv6).
type ipPair struct {
	v4, v6  probe.Result
	proxied bool
}

// ipv6 is the IPv6 result that counts (T9-5): through a proxy whose IPv4
// is ok, no IPv6 answer means no IPv6 egress (none).
func (p ipPair) ipv6() probe.Result { return probe.ProxiedIPv6(p.v4, p.v6, p.proxied) }

type traceKey struct {
	path PathSpec
	host string
}

// round is one probe round: which probes run, and which groups (with the
// generation each had when the round STARTED, K14) it is evidence for.
type round struct {
	gens        map[string]uint64
	groupPaths  map[string][]PathSpec
	groupTraces map[string][]traceKey
	paths       []PathSpec
	traces      []traceKey
	// scoped: a round for the groups named at the registration or check of
	// a "zatvor run" only; it does not move the regular cadence (M6).
	scoped bool
	dns    bool
	seq    uint64
}

type roundResult struct {
	round
	ip       map[PathSpec]ipPair
	tr       map[traceKey]probe.TraceResult
	resolver *probe.DNSResult
	tz       string
	sysProxy string
}

// Manager runs protection. Its methods are safe for concurrent use.
type Manager struct {
	d   Deps
	cat map[string]catalog.App
	ctx context.Context

	mu            sync.Mutex
	p             settings.Protection
	prev          *settings.Protection // Undo
	groups        []*group
	runs          map[string]*runRec // outcomes of ad-hoc runs by id
	wantGroups    map[string]bool    // groups to probe alone at the next chance
	runsDirty     bool
	runsSaved     time.Time
	regularRounds int // rounds that were not scoped (tests)
	scopedRounds  int // scoped rounds (tests)
	scopedLive    int // scoped rounds in flight (tests)
	pausedUntil   time.Time

	trusted    bool
	gatewayMAC string

	eng      engine.State
	engKnown bool
	engUp    bool
	engProf  string
	// devOn: dev-tools routing is on (Deps.DevToolsOn, read with the
	// engine at every scan); it decides an env app's path (appPath).
	devOn    bool
	cfg      []byte
	cfgCheck CheckView

	lastProcs []ptable.Proc
	// sysEnv reads this process's environment (broadDir); os.Getenv, set
	// by tests.
	sysEnv func(string) string
	// bypass are the processes of the last TCP-table read that went around
	// the proxy, by ProcID: a reused PID never inherits the flag (M5).
	bypass   map[sysapi.ProcID]bool
	sysProxy string
	// checkSeq is the seq of the newest round each part of the checks
	// comes from: a round that started earlier never overwrites it (T11-12).
	checkSeq struct{ ip, route, dns, env uint64 }

	checks       Checks
	netGen       uint64
	exits        map[string]string
	giveUp       *GiveUpView
	giveUpIDs    []sysapi.ProcID
	held         []sysapi.ProcID // journal entries adopted unverified: left alone (T9-4)
	pending      []sysapi.ProcID // journal entries held until a good snapshot adopts them
	adoptPending bool
	snapErrShown bool

	nextScan     time.Time
	nextProbe    time.Time
	nextRoute    time.Time
	nextDNS      time.Time
	nextBypass   time.Time
	troubleSince time.Time
	wantProbe    bool
	routeDue     bool
	dnsDue       bool
	inflight     int
	seq          uint64
	rounds       int // results processed (tests)

	results chan roundResult
	kick    chan struct{}

	blk blockState
	// elevHelper: the helper was ok at the last process scan (R3.8).
	elevHelper bool

	lastView View
	// loop state, read by tests through the lock
	started bool
	blocked bool
	armedAt time.Time
}

// New returns a manager for d; Run starts it.
func New(d Deps) *Manager {
	if d.Catalog == nil {
		d.Catalog = catalog.Load()
	}
	if d.Hold == nil {
		d.Hold = DefaultHold
	}
	if d.Bypass == nil {
		d.Bypass = DefaultBypass
	}
	if d.Gateway == nil {
		d.Gateway = netwatch.GatewayMAC
	}
	if d.UserEnv == nil {
		d.UserEnv = UserEnv
	}
	if d.Home == "" {
		d.Home, _ = os.UserHomeDir()
	}
	if d.Own == nil {
		d.Own = func() match.Own { return match.Own{} }
	}
	if d.Record == nil {
		d.Record = func(history.Event) {}
	}
	if d.Logf == nil {
		d.Logf = func(string, ...any) {}
	}
	if d.Save == nil {
		d.Save = func(settings.Protection) error { return nil }
	}
	if d.Blocker != nil {
		d.Freezer.SetHelper(d.Blocker) // R3.8: elevated apps through the helper
	}
	m := &Manager{d: d, cat: map[string]catalog.App{}, exits: map[string]string{}, runs: map[string]*runRec{}, wantGroups: map[string]bool{},
		results: make(chan roundResult, 4), kick: make(chan struct{}, 1), routeDue: true, dnsDue: true, sysEnv: os.Getenv}
	for _, a := range d.Catalog {
		m.cat[a.ID] = a
	}
	var p settings.Protection
	if d.Settings != nil {
		p = d.Settings()
	}
	m.p = normalize(p)
	now := d.Clock.Now()
	for _, gc := range m.p.Groups {
		m.groups = append(m.groups, m.newGroup(gc, now))
	}
	m.loadExits()
	return m
}

func normalize(p settings.Protection) settings.Protection {
	if p.Mode == "" {
		p.Mode = settings.ModeTunnel
	}
	if p.CloseAfterSec == 0 {
		p.CloseAfterSec = settings.DefaultCloseAfterSec
	}
	p.OnQuit = settings.NormalizeOnQuit(p.OnQuit)
	p.OnProblem = settings.NormalizeOnProblem(p.OnProblem)
	return p
}

func (m *Manager) closeAfter() time.Duration { return time.Duration(m.p.CloseAfterSec) * time.Second }

// newGroup makes the automaton of a group and brings it to the current
// global situation (disabled, trusted, paused, tunnel down).
func (m *Manager) newGroup(gc settings.Group, now time.Time) *group {
	g := &group{cfg: gc, fsm: fsm.New(m.closeAfter(), m.p.KeepFrozen), elevated: map[sysapi.ProcID]bool{},
		appOf: map[sysapi.ProcID]int{}, dropped: map[sysapi.ProcID]bool{}, argsOnly: map[sysapi.ProcID]bool{},
		pathOK: map[sysapi.ProcID]bool{}, static: m.staticPaths(gc.Apps)}
	if !m.p.Enabled {
		g.fsm.Step(fsm.Input{Kind: fsm.Disable, At: now})
	}
	if m.trusted {
		g.fsm.Step(fsm.Input{Kind: fsm.Trusted, At: now})
	}
	if !m.pausedUntil.IsZero() {
		g.fsm.Step(fsm.Input{Kind: fsm.UserPause, At: now, Until: m.pausedUntil})
	}
	if m.p.Mode == settings.ModeTunnel && m.engKnown && !m.engUp {
		g.fsm.Step(fsm.Input{Kind: fsm.TunnelDown, At: now})
	}
	return g
}

// ---- the loop ----

// Run runs protection until ctx ends. It adopts the freeze journal of a
// previous run first: adopted processes stay frozen until a probe of the
// new generation is ok (K3, K11).
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.ctx = ctx
	m.begin(m.d.Clock.Now())
	m.mu.Unlock()
	net := m.d.Net
	for {
		m.mu.Lock()
		now := m.d.Clock.Now()
		if m.anyNotOK() && m.nextScan.After(now.Add(scanFast)) {
			m.nextScan = now.Add(scanFast) // trouble began between scans
		}
		if !now.Before(m.nextScan) {
			m.scan(now)
		}
		m.maybeProbe(now)
		m.publish()
		wake := m.nextWake(now)
		// The wait is armed from the clock as it is now, not from the
		// iteration's start: time that passed while it ran (a slow scan)
		// would otherwise delay the wake by as much (CI-4).
		timer := m.d.Clock.After(wake.Sub(m.d.Clock.Now()))
		m.armedAt, m.blocked, m.started = wake, true, true
		m.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-timer:
		case <-m.kick:
		case r := <-m.results:
			m.mu.Lock()
			m.onResult(m.d.Clock.Now(), r)
			m.mu.Unlock()
		case ev, ok := <-net:
			if !ok {
				net = nil
				break
			}
			m.mu.Lock()
			m.onNet(m.d.Clock.Now(), ev)
			m.mu.Unlock()
		}
		m.mu.Lock()
		m.blocked = false
		m.mu.Unlock()
	}
}

func (m *Manager) poke() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (m *Manager) nextWake(now time.Time) time.Time {
	far := now.Add(scanSlow)
	ts := []time.Time{m.nextScan}
	// A group whose round is in flight wakes the loop when the result
	// arrives, not before (T11-11, T11-12).
	if m.inflight == 0 && !m.tunnelDown() && slices.ContainsFunc(m.probeNeed(), notInFlight) {
		ts = append(ts, m.nextProbe)
	}
	for id := range m.wantGroups {
		if g := m.find(id); g != nil && g.flight == 0 {
			ts = append(ts, g.scopedAt.Add(scopedGap(g, now)))
		}
	}
	w := earliest(far, ts...)
	if floor := now.Add(wakeFloor); w.Before(floor) {
		w = floor
	}
	return w
}

// begin is the start: gateway, give-up marker, the first snapshot, the
// adoption of the freeze journal, then the first scan.
func (m *Manager) begin(now time.Time) {
	m.checkGateway(now)
	m.loadGiveUp()
	m.loadRuns(now)
	procs, err := m.d.Table.Snapshot()
	if err != nil {
		// Nothing can be verified: every journal entry stays frozen and is
		// held until the first good read adopts it (T9-6); the View says so.
		m.d.Logf("protect: process table: %v", err)
		m.snapErrShown = true
		for _, ids := range m.d.Freezer.Frozen() {
			m.pending = append(m.pending, ids...)
		}
		m.d.Freezer.Hold(m.pending...)
		m.adoptPending = true
	} else {
		m.lastProcs = procs
		m.adopt(now, procs)
	}
	m.scan(now)
}

// adopt takes over the freeze journal against a good snapshot: entries of
// processes that are gone or now another process are dropped, verified
// ones (same PID and creation time) keep their group frozen until a fresh
// ok (fsm Adopt), and the ones whose creation time could not be read are
// held, never acted on (T9-4).
func (m *Manager) adopt(now time.Time, procs []ptable.Proc) {
	m.d.Freezer.Release(m.pending...)
	m.pending, m.adoptPending = nil, false
	adopted := m.d.Freezer.Adopt(aliveIn(procs))
	for id, ids := range adopted {
		var verified []sysapi.ProcID
		for _, pid := range ids {
			if verifiedIn(procs, pid) {
				verified = append(verified, pid)
			} else {
				m.held = append(m.held, pid)
			}
		}
		if len(verified) == 0 {
			delete(adopted, id)
		}
	}
	m.d.Freezer.Hold(m.held...)
	for id, ids := range adopted {
		if strings.HasPrefix(id, "run:") && m.find(id) == nil {
			m.adoptLostRun(now, id, ids)
		}
	}
	m.applyProcs(now, procs)
	m.blk.begun = true // the helper's held blocks can be read against it (K11)
	for id := range adopted {
		g := m.find(id)
		if g == nil || g.fsm.View().State == fsm.StateOff || g.fsm.View().State == fsm.StatePaused {
			// Protection is not active for it: nothing keeps it frozen.
			m.resume(g, id, now)
			continue
		}
		m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.Adopt, At: now}), now)
	}
}

// aliveIn decides which journal entries the freezer keeps at adoption: a
// PID that runs with the same creation time, or one whose creation time
// could not be read (zero), which cannot be compared. Only the first kind
// is verified (verifiedIn); the second stays journaled and is held, never
// acted on (T9-4). A PID that is gone or now another process is dropped.
func aliveIn(procs []ptable.Proc) func(sysapi.ProcID) bool {
	return func(id sysapi.ProcID) bool {
		for _, p := range procs {
			if p.ID.PID == id.PID {
				return p.ID.Created.IsZero() || p.ID.Created.Equal(id.Created)
			}
		}
		return false
	}
}

// verifiedIn: the PID runs with the journaled, non-zero creation time.
func verifiedIn(procs []ptable.Proc, id sysapi.ProcID) bool {
	return !id.Created.IsZero() && slices.ContainsFunc(procs, func(p ptable.Proc) bool {
		return p.ID.PID == id.PID && p.ID.Created.Equal(id.Created)
	})
}

func (m *Manager) find(id string) *group {
	for _, g := range m.groups {
		if g.cfg.ID == id {
			return g
		}
	}
	return nil
}

func (m *Manager) stepAll(now time.Time, in fsm.Input) {
	in.At = now
	for _, g := range m.groups {
		m.do(g, g.fsm.Step(in), now)
	}
}

// ---- scanning ----

func (m *Manager) scan(now time.Time) {
	// With protection off or nothing to protect the process table is not
	// read at all (CPU budget); the first scan after a change reads it.
	if m.p.Enabled && len(m.groups) > 0 || m.adoptPending {
		procs, err := m.d.Table.Snapshot()
		switch {
		case err != nil:
			if !m.snapErrShown {
				m.d.Logf("protect: process table: %v", err)
				m.snapErrShown = true
			}
			m.applyProcs(now, m.lastProcs) // keep the last picture; never "all gone"
		case m.adoptPending:
			m.snapErrShown = false
			m.lastProcs = procs
			m.adopt(now, procs)
		default:
			m.snapErrShown = false
			m.lastProcs = procs
			m.applyProcs(now, procs)
		}
	}
	m.engineInput(now)
	if !m.pausedUntil.IsZero() && !now.Before(m.pausedUntil) {
		m.pausedUntil = time.Time{}
	}
	m.stepAll(now, fsm.Input{Kind: fsm.Tick})
	// The helper first: bypass detection skips what the kernel holds.
	m.syncBlocks(now)
	if !now.Before(m.nextBypass) {
		m.nextBypass = now.Add(bypassEvery)
		m.checkBypass(now)
	}
	m.checkGiveUp()
	m.pruneRuns(now)
	m.nextScan = now.Add(scanEvery(m.anyNotOK()))
}

// applyProcs matches procs to every app of every group (one pseudo-group
// per app, in settings order, so the union per group is the group's
// trees), feeds AppsRunning/AppsGone on a change, and freezes the new
// processes of a frozen group at once (K6).
func (m *Manager) applyProcs(now time.Time, procs []ptable.Proc) {
	own := m.d.Own()
	var exp []settings.Group
	for gi, g := range m.groups {
		if g.run != nil {
			continue // follows its own process tree
		}
		for ai, a := range g.cfg.Apps {
			exp = append(exp, settings.Group{ID: appKey(gi, ai), Apps: []settings.AppRef{a}})
		}
	}
	runTrees, claimed := m.holdRuns(now, procs, own)
	rest := procs
	if len(claimed) > 0 {
		// A run's tree belongs to its run group only (T11-4).
		rest = slices.DeleteFunc(slices.Clone(procs), func(p ptable.Proc) bool { return claimed[p.ID.PID] })
	}
	trees := match.Match(rest, exp, m.d.Catalog, own)
	members := map[sysapi.ProcID]bool{} // every process some group's rule or run holds
	for _, ts := range trees {
		for _, t := range ts {
			for _, p := range t.All {
				members[p.ID] = true
			}
		}
	}
	for _, tree := range runTrees {
		for _, p := range tree {
			members[p.ID] = true
		}
	}
	frozen := m.d.Freezer.Frozen()
	helperUp := m.helperOK()
	defer func() { m.elevHelper = helperUp }()
	for gi, g := range m.groups {
		wasLive := g.liveApps()
		g.appProcs = make([][]ptable.Proc, len(g.cfg.Apps))
		g.procs = nil
		g.pathOK = map[sysapi.ProcID]bool{}
		if g.run != nil {
			tree := runTrees[g]
			g.appProcs[0], g.procs = tree, tree
		}
		for ai := range g.cfg.Apps {
			if g.run != nil {
				break
			}
			for _, t := range trees[appKey(gi, ai)] {
				g.appProcs[ai] = append(g.appProcs[ai], t.All...)
				// A root in a broad folder (R6-4) admits only its own image.
				dir, broad := "", false
				if !t.ArgsOnly {
					dir = installDir(t.Root.Image)
					broad = dir != "" && broadDir(dir, m.sysEnv)
				}
				for _, p := range t.All {
					if broad && samePath(p.Image, t.Root.Image) || !broad && inDir(p.Image, dir) {
						g.pathOK[p.ID] = true
					}
					if t.ArgsOnly {
						g.argsOnly[p.ID] = true
					} else {
						delete(g.argsOnly, p.ID)
					}
				}
			}
			g.procs = append(g.procs, g.appProcs[ai]...)
		}
		g.addSurvivors(procs, frozen[g.cfg.ID], members)
		for id := range g.argsOnly {
			if !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return p.ID == id }) {
				delete(g.argsOnly, id)
			}
		}
		if g.run == nil {
			g.notePaths()
		}
		if g.running && slices.ContainsFunc(g.liveApps(), func(ai int) bool { return !slices.Contains(wasLive, ai) }) {
			// An app of a running group started: its path and services were
			// no evidence while it did not run (C1), so look at once.
			if st := g.fsm.View().State; st == fsm.StateOK || st == fsm.StateChecking || st == fsm.StateSuspect {
				m.wantProbe = true
			}
		}
		for id := range g.elevated {
			if !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return p.ID == id }) {
				delete(g.elevated, id)
			}
		}
		if helperUp && !m.elevHelper {
			clear(g.elevated) // what our own handle could not touch goes through the helper now (R3.8)
		}
		for _, p := range g.procs {
			if p.Elevated && !helperUp {
				g.elevated[p.ID] = true
			}
		}
		gone := func(id sysapi.ProcID) bool {
			return !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return sameID(p.ID, id) })
		}
		g.closed = slices.DeleteFunc(g.closed, gone)
		g.pending = slices.DeleteFunc(g.pending, gone)
		g.failed = slices.DeleteFunc(g.failed, func(f failedFreeze) bool { return gone(f.id) })
		running := len(g.procs) > 0
		switch {
		case running != g.running:
			g.running = running
			kind := fsm.AppsGone
			if running {
				kind = fsm.AppsRunning
			}
			m.do(g, g.fsm.Step(fsm.Input{Kind: kind, At: now}), now)
		case running && g.fsm.View().State == fsm.StateClosed && len(g.fresh()) > 0:
			// A process seen after the close (relaunched, or one that was
			// never frozen and not failing): the automaton decides again.
			m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.AppsRunning, At: now}), now)
		}
		switch st := g.fsm.View().State; {
		case running && st == fsm.StateSuspect:
			// The automaton emits nothing for a process that starts while the
			// group is frozen, nor for a failed freeze that is due again; the
			// freezer skips the ones it froze already. With OnProblem "block"
			// a new image joins the cut first; whatever the confirmed cut
			// does not cover then is frozen (fail closed).
			if m.cuts(g) && m.onProblem() == settings.OnProblemBlock {
				_ = m.pushBlocks(now)
			}
			m.freeze(g, m.freezeTargets(g, now), now)
		case running && st == fsm.StateClosed:
			// Closed, yet a process whose freeze failed still runs: try it
			// again when due. Frozen now, the automaton takes it over
			// (suspect, close timer); nothing stays frozen without an owner.
			if frozen, _ := m.freeze(g, g.dueFailed(now), now); len(frozen) > 0 {
				m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.AppsRunning, At: now}), now)
				if g.fsm.View().State != fsm.StateSuspect {
					m.resume(g, g.cfg.ID, now)
				}
			}
		}
	}
	m.finishRuns(now, procs)
}

func appKey(gi, ai int) string { return strconv.Itoa(gi) + "\x00" + strconv.Itoa(ai) }

// liveApps are the indexes of g's apps that have processes.
func (g *group) liveApps() []int {
	var out []int
	for ai, ps := range g.appProcs {
		if len(ps) > 0 {
			out = append(out, ai)
		}
	}
	return out
}

// addSurvivors keeps g's frozen processes in g while they live, also when
// no rule matches them any more: a child whose matched root the user ended
// while the group was frozen (match finds descendants only through a live
// root). They stay frozen members, so the group is not "gone" and nothing
// resumes them without a fresh ok verdict; the close timer closes them
// otherwise (final review I1, Global Constraint "resume only after a fresh
// positive check"). Each stays under the app it was last matched under.
// Only processes verified alive (same PID and creation time) count, and
// never one that another group or run holds now.
func (g *group) addSurvivors(procs []ptable.Proc, journaled []sysapi.ProcID, members map[sysapi.ProcID]bool) {
	for ai, ps := range g.appProcs {
		for _, p := range ps {
			g.appOf[p.ID] = ai
		}
	}
	for id := range g.dropped {
		if !slices.Contains(journaled, id) {
			delete(g.dropped, id)
		}
	}
	for _, id := range journaled {
		if id.Created.IsZero() || members[id] || g.dropped[id] || slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return sameID(p.ID, id) }) {
			continue
		}
		i := slices.IndexFunc(procs, func(p ptable.Proc) bool { return sameID(p.ID, id) })
		if i < 0 {
			continue
		}
		ai := g.appOf[id]
		if ai >= len(g.appProcs) {
			ai = 0
		}
		if len(g.appProcs) == 0 {
			g.appProcs = make([][]ptable.Proc, 1)
		}
		g.appProcs[ai] = append(g.appProcs[ai], procs[i])
		g.procs = append(g.procs, procs[i])
	}
	for id := range g.appOf {
		if !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return p.ID == id }) {
			delete(g.appOf, id)
		}
	}
}

// remapApps moves appOf to a new app list. The processes of an app that is
// no longer in the group are dropped: they are not kept as survivors.
func (g *group) remapApps(apps []settings.AppRef) {
	for id, ai := range g.appOf {
		j := -1
		if ai < len(g.cfg.Apps) {
			j = slices.Index(apps, g.cfg.Apps[ai])
		}
		if j < 0 {
			delete(g.appOf, id)
			g.dropped[id] = true
			continue
		}
		g.appOf[id] = j
	}
}

func sameID(a, b sysapi.ProcID) bool { return a.PID == b.PID && a.Created.Equal(b.Created) }

// failedFreeze is a process whose freeze failed tries times; it is due
// again at next (freezeRetry).
type failedFreeze struct {
	id    sysapi.ProcID
	tries int
	next  time.Time
}

// freezeRetry is the wait after the tries-th failed freeze of a process
// (T9-7): the next scan, then 1 s, 2 s, 4 s, and at most 5 s.
func freezeRetry(tries int) time.Duration {
	switch {
	case tries <= 1:
		return 0
	case tries >= 5: // 1 s << 3 is past the cap; never shift further
		return freezeRetryMax
	}
	return min(time.Second<<(tries-2), freezeRetryMax)
}

const freezeRetryMax = 5 * time.Second

func (g *group) failedAt(id sysapi.ProcID) int {
	return slices.IndexFunc(g.failed, func(f failedFreeze) bool { return sameID(f.id, id) })
}

// candidates are the group's processes the freezer may act on: not the
// ones the last close ended, and not elevated ones it cannot touch (a
// process the table marks elevated is in g.elevated while the helper is not
// ok; with the helper it is frozen through it, R3.8).
func (g *group) candidates() []ptable.Proc {
	var out []ptable.Proc
	for _, p := range g.procs {
		if !slices.ContainsFunc(g.closed, func(id sysapi.ProcID) bool { return sameID(id, p.ID) }) && !g.elevated[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

// targets are the candidates to freeze now: a process whose freeze failed
// only when its retry is due.
func (g *group) targets(now time.Time) []ptable.Proc {
	return slices.DeleteFunc(g.candidates(), func(p ptable.Proc) bool {
		i := g.failedAt(p.ID)
		return i >= 0 && now.Before(g.failed[i].next)
	})
}

// dueFailed are the processes whose failed freeze is due again.
func (g *group) dueFailed(now time.Time) []ptable.Proc {
	return slices.DeleteFunc(g.candidates(), func(p ptable.Proc) bool {
		i := g.failedAt(p.ID)
		return i < 0 || now.Before(g.failed[i].next)
	})
}

// fresh are the candidates whose freeze never failed: only they re-arm a
// closed group.
func (g *group) fresh() []ptable.Proc {
	return slices.DeleteFunc(g.candidates(), func(p ptable.Proc) bool { return g.failedAt(p.ID) >= 0 })
}

// freeze freezes procs for g and books the outcome: frozen ones leave the
// failed list, failed ones (WhyError) get their next retry, elevated ones
// are remembered. allFailed: something failed and nothing was frozen.
func (m *Manager) freeze(g *group, procs []ptable.Proc, now time.Time) (frozen []sysapi.ProcID, allFailed bool) {
	return m.freezeWith(m.d.Freezer.Freeze, g, procs, now)
}

// freezeWith is freeze through fz (Freezer.Freeze or FreezePending).
func (m *Manager) freezeWith(fz func(string, []ptable.Proc) ([]sysapi.ProcID, []freezer.NotProtected), g *group, procs []ptable.Proc, now time.Time) (frozen []sysapi.ProcID, allFailed bool) {
	if len(procs) == 0 {
		return nil, false
	}
	frozen, np := fz(g.cfg.ID, procs)
	for _, id := range frozen {
		if i := g.failedAt(id); i >= 0 {
			g.failed = slices.Delete(g.failed, i, i+1)
		}
	}
	failed := 0
	for _, n := range np {
		switch n.Why {
		case freezer.WhyElevated:
			g.elevated[n.ID] = true
		case freezer.WhyError:
			failed++
			i := g.failedAt(n.ID)
			if i < 0 {
				m.d.Logf("protect: group %q: a process could not be frozen; trying again", g.cfg.ID)
				g.failed = append(g.failed, failedFreeze{id: n.ID})
				i = len(g.failed) - 1
			}
			f := &g.failed[i]
			f.tries++
			f.next = now.Add(freezeRetry(f.tries))
		}
	}
	return frozen, failed > 0 && len(frozen) == 0
}

func (m *Manager) anyNotOK() bool {
	for _, g := range m.groups {
		switch g.fsm.View().State {
		case fsm.StateChecking, fsm.StateSuspect, fsm.StateClosed:
			return true
		}
	}
	return false
}

// ---- the engine (our tunnel mode) ----

func (m *Manager) engineInput(now time.Time) {
	st := engine.State{Phase: engine.Disconnected}
	if m.d.Engine != nil {
		st = m.d.Engine.State()
	}
	m.eng = st
	if on := m.d.DevToolsOn != nil && m.d.DevToolsOn(); on != m.devOn {
		m.devOn = on
		if m.p.Mode == settings.ModeTunnel {
			// An env app's path changed (appPath): judge it again at once,
			// not at the next tunnel check.
			m.routeDue, m.wantProbe = true, true
		}
	}
	up := st.Phase == engine.Connected
	if up && st.Check.Status == engine.OK && st.Country != "" && st.Profile != "" && m.exits[st.Profile] != st.Country {
		m.exits[st.Profile] = st.Country
		m.saveExits()
	}
	if m.p.Mode != settings.ModeTunnel {
		m.engKnown = false
		m.analyzeConfig(nil, st)
		return
	}
	if !m.engKnown || up != m.engUp {
		if !up {
			m.stepAll(now, fsm.Input{Kind: fsm.TunnelDown})
		} else {
			m.routeDue, m.wantProbe = true, true // route check at once on connect
		}
		m.engKnown, m.engUp = true, up
	}
	if up {
		if m.engProf != "" && st.Profile != m.engProf {
			// Another profile: no verdict of the old one counts.
			m.stepAll(now, fsm.Input{Kind: fsm.NetChange})
			m.routeDue = true
		}
		m.engProf = st.Profile
	}
	var cfg []byte
	if m.d.Engine != nil {
		cfg = m.d.Engine.Config()
	}
	m.analyzeConfig(cfg, st)
}

// EngineChanged is told every engine event (the daemon's event pump). The
// next scan, which reads the engine, runs at once: in our modes a tunnel
// loss freezes with the event, not with the next scan (spec §7: "freezing
// on tunnel loss needs no polling"; the leak window is the event latency).
func (m *Manager) EngineChanged() {
	m.mu.Lock()
	if now := m.d.Clock.Now(); m.nextScan.After(now) {
		m.nextScan = now
	}
	m.mu.Unlock()
	m.poke()
}

// analyzeConfig runs the DNS config analysis (D5) when the config changed.
func (m *Manager) analyzeConfig(cfg []byte, st engine.State) {
	if bytes.Equal(cfg, m.cfg) && (cfg != nil || m.cfgCheck.Status == "") {
		return
	}
	m.cfg = cfg
	m.cfgCheck = CheckView{At: m.d.Clock.Now(), Gen: m.netGen}
	a, ok := parseConfig(cfg)
	all := rules.Verdict("")
	for gi, g := range m.groups {
		if !ok {
			g.dns = ""
			continue
		}
		g.dns = m.groupDNS(a, gi, st)
		switch {
		case g.dns == rules.Bad:
			all = rules.Bad
		case g.dns == rules.Unknown && all != rules.Bad:
			all = rules.Unknown
		case g.dns == rules.OK && all == "":
			all = rules.OK
		}
		if g.dns == rules.Bad && g.running {
			m.d.Record(history.Event{Kind: history.KindLeak, Group: g.name(), Apps: g.runningNames(m.cat), Reason: "dns_config"})
		}
	}
	m.cfgCheck.Status = string(all)
	if ok {
		m.routeDue, m.wantProbe = true, true // routing changed: route check at once
	}
}

// groupDNS analyses the services of a group's catalog apps, through the
// inbound each app uses (system proxy: mixed; env apps: dev tools).
func (m *Manager) groupDNS(a *dnsAnalysis, gi int, st engine.State) rules.Verdict {
	g := m.groups[gi]
	byInbound := map[string][]string{}
	for _, ref := range g.cfg.Apps {
		app, ok := m.cat[ref.Catalog]
		if !ok || len(app.Services) == 0 {
			continue
		}
		port := st.Ports.Mixed
		if app.Proxy == "env" {
			port = st.Ports.DevTools
		}
		tag := a.inboundTag(port)
		byInbound[tag] = append(byInbound[tag], app.Services...)
	}
	if len(byInbound) == 0 {
		return ""
	}
	out := rules.OK
	for tag, doms := range byInbound {
		v, _ := a.analyze(tag, doms)
		out = worse(out, v)
	}
	return out
}

func worse(a, b rules.Verdict) rules.Verdict {
	rank := func(v rules.Verdict) int {
		switch v {
		case rules.Bad:
			return 2
		case rules.Unknown:
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// ---- network and power events ----

func (m *Manager) onNet(now time.Time, ev netwatch.Event) {
	m.netGen++
	switch ev.Kind {
	case netwatch.KindSleep:
		m.stepAll(now, fsm.Input{Kind: fsm.Sleep})
		return
	case netwatch.KindWake:
		m.stepAll(now, fsm.Input{Kind: fsm.Wake})
	default:
		m.stepAll(now, fsm.Input{Kind: fsm.NetChange})
	}
	m.checkGateway(now)
	m.routeDue, m.dnsDue, m.wantProbe = true, true, true
	m.nextScan = now
}

// checkGateway decides trust from the gateway MAC. A MAC that cannot be
// read (netwatch.ErrNoGateway, e.g. another VPN holds the default route)
// is unknown: never trusted, and never a network change of its own.
func (m *Manager) checkGateway(now time.Time) {
	mac, err := m.d.Gateway()
	if err != nil {
		mac = ""
	}
	m.gatewayMAC = mac
	trusted := mac != "" && m.isTrusted(mac)
	if trusted == m.trusted {
		return
	}
	m.trusted = trusted
	kind := fsm.Untrusted
	if trusted {
		kind = fsm.Trusted
	}
	m.stepAll(now, fsm.Input{Kind: kind})
}

func (m *Manager) isTrusted(mac string) bool {
	for _, t := range m.p.Trusted {
		if strings.EqualFold(strings.ReplaceAll(t.MAC, "-", ":"), strings.ReplaceAll(mac, "-", ":")) {
			return true
		}
	}
	return false
}

// ---- bypass (D4) ----

// systemProxyMode: our tunnel mode, or protection-only behind a loopback
// system proxy.
func (m *Manager) systemProxyMode() bool {
	return m.p.Mode == settings.ModeTunnel || isLoopbackProxy(m.sysProxy)
}

// checkBypass reads which protected processes went around the proxy. A
// group whose protection is off or paused is not checked: the user chose
// to let it run unchecked, so it is no leak either (M4).
func (m *Manager) checkBypass(now time.Time) {
	m.bypass = nil
	if !m.p.Enabled || !m.systemProxyMode() {
		return
	}
	var pids []int
	var watched []*group
	for _, g := range m.groups {
		if st := g.fsm.View().State; st == fsm.StateOff || st == fsm.StatePaused {
			g.leaking = false
			continue
		}
		watched = append(watched, g)
		for _, p := range g.procs {
			if !m.covered(g, p) { // the kernel decides its network (D2)
				pids = append(pids, p.ID.PID)
			}
		}
	}
	if len(pids) == 0 {
		return
	}
	byPID := m.d.Bypass(pids)
	m.bypass = map[sysapi.ProcID]bool{}
	for _, g := range watched {
		for _, p := range g.procs {
			if byPID[p.ID.PID] && !m.covered(g, p) {
				m.bypass[p.ID] = true
			}
		}
	}
	for _, g := range watched {
		leak := slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return m.bypass[p.ID] })
		if leak && !g.leaking {
			m.d.Record(history.Event{At: now, Kind: history.KindLeak, Group: g.name(), Apps: g.runningNames(m.cat), Reason: "bypass"})
		}
		g.leaking = leak
	}
}

// ---- give-up marker ----

// loadGiveUp shows the supervisor's give-up marker. It is removed once
// nothing it names is still frozen (the processes were adopted and then
// resumed or closed, or they are gone): protection has resolved what the
// supervisor left behind, and the warning would only mislead.
func (m *Manager) loadGiveUp() {
	if m.d.GiveUpPath == "" {
		return
	}
	mk, err := freezer.LoadGiveUp(m.d.GiveUpPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.d.Logf("protect: the give-up marker cannot be read")
		}
		return
	}
	var ids []sysapi.ProcID
	for _, l := range mk.Groups {
		ids = append(ids, l...)
	}
	m.giveUp, m.giveUpIDs = &GiveUpView{At: mk.At, Apps: len(ids)}, ids
}

func (m *Manager) checkGiveUp() {
	if m.giveUp == nil {
		return
	}
	still := append(slices.Clone(m.held), m.pending...) // held: still journaled, outcome unknown
	for _, ids := range m.d.Freezer.Frozen() {
		still = append(still, ids...)
	}
	for _, id := range still {
		if slices.ContainsFunc(m.giveUpIDs, func(x sysapi.ProcID) bool { return sameID(x, id) }) {
			return
		}
	}
	if err := os.Remove(m.d.GiveUpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.d.Logf("protect: cannot remove the give-up marker")
		return
	}
	m.giveUp, m.giveUpIDs = nil, nil
}

// ---- actions ----

func (g *group) name() string {
	if g.cfg.Name != "" {
		return g.cfg.Name
	}
	return g.cfg.ID
}

// runningNames are the names of the group's apps that have processes.
func (g *group) runningNames(cat map[string]catalog.App) []string {
	var out []string
	for ai, ref := range g.cfg.Apps {
		if ai < len(g.appProcs) && len(g.appProcs[ai]) > 0 {
			out = append(out, appName(ref, cat))
		}
	}
	return out
}

func (m *Manager) do(g *group, acts []fsm.Action, now time.Time) {
	for _, a := range acts {
		switch a.Kind {
		case fsm.Freeze:
			_, allFailed := m.isolate(g, now)
			names := g.runningNames(m.cat)
			switch {
			case len(names) == 0:
			case m.blockOnly(g):
				m.d.Record(history.Event{At: now, Kind: history.KindCut, Group: g.name(), Apps: names, Reason: g.fsm.View().Reason})
			case allFailed:
				// Nothing could be frozen: say so, once per episode (T9-7).
				if !g.failNoted {
					g.failNoted = true
					m.d.Record(history.Event{At: now, Kind: history.KindFreezeFailed, Group: g.name(), Apps: names, Reason: g.fsm.View().Reason})
				}
			default:
				m.d.Record(history.Event{At: now, Kind: history.KindFrozen, Group: g.name(), Apps: names, Reason: g.fsm.View().Reason})
			}
		case fsm.Resume:
			m.liftThenResume(g, now)
		case fsm.Close:
			m.closeGroup(g, now) // polite under a complete cut (D6), else stage 2
		case fsm.WantProbe:
			m.wantProbe = true
		}
	}
	if st := g.fsm.View().State; st != fsm.StateSuspect && st != fsm.StateClosed {
		g.failed, g.failNoted = nil, false // the episode is over
		g.cutErr = ""
		m.endPending(g) // what a polite close left runs on normally
	}
}

// resume resumes what the freezer froze for group id (only journaled,
// verified ProcIDs).
func (m *Manager) resume(g *group, id string, now time.Time) {
	had := len(m.d.Freezer.Frozen()[id]) > 0
	if err := m.d.Freezer.Resume(id); err != nil {
		m.d.Logf("protect: resume group: %v", err)
	}
	if had {
		ev := history.Event{At: now, Kind: history.KindResumed, Group: id}
		if g != nil {
			ev.Group, ev.Apps = g.name(), g.runningNames(m.cat)
		}
		m.d.Record(ev)
	}
}

// ---- probes ----

// probeNeed are the groups that need evidence: running and not off or
// paused. A closed group needs none while nothing of it runs: its next
// start is frozen until a probe of that run is ok (final review I4: no
// probes for apps that do not run).
func (m *Manager) probeNeed() []*group {
	var out []*group
	for _, g := range m.groups {
		switch g.fsm.View().State {
		case fsm.StateChecking, fsm.StateOK, fsm.StateSuspect:
			out = append(out, g)
		case fsm.StateClosed:
			if g.running {
				out = append(out, g)
			}
		}
	}
	return out
}

// tunnelDown: our tunnel mode without a connected tunnel. Every verdict is
// bad then (verdict), so no probe runs at all: it would only show the home
// address to the IP services and to the protected services' edge (final
// review I4; README "What Zatvor sends").
func (m *Manager) tunnelDown() bool {
	return m.p.Mode == settings.ModeTunnel && m.eng.Phase != engine.Connected
}

// badWithoutProbe gives every group that needs evidence, and every group a
// request waits for, the bad verdict of its current generation without a
// probe while our tunnel is down (a group that started after a network
// change has no verdict yet and must not stay unfrozen in checking).
func (m *Manager) badWithoutProbe(now time.Time) {
	need := m.probeNeed()
	for id := range m.wantGroups {
		delete(m.wantGroups, id)
		if g := m.find(id); g != nil && !slices.Contains(need, g) {
			if st := g.fsm.View().State; st != fsm.StateOff && st != fsm.StatePaused {
				need = append(need, g)
			}
		}
	}
	for _, g := range need {
		gen := g.fsm.View().Gen
		if g.currentVerdict() == rules.Bad {
			continue
		}
		g.verdict, g.verdictGen = rules.Bad, gen
		m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.Verdict, At: now, Gen: gen, Verdict: rules.Bad, Reason: fsm.ReasonTunnelDown}), now)
	}
	m.wantProbe = false
}

func (m *Manager) maybeProbe(now time.Time) {
	need := m.probeNeed()
	trouble := m.anyNotOK()
	switch {
	case trouble && m.troubleSince.IsZero():
		// Trouble: the trouble cadence from now on. A round right after the
		// one that found the trouble would be back to back; events probe at
		// once through wantProbe.
		m.troubleSince = now
		m.nextProbe = earliest(now.Add(troubleFast), m.nextProbe)
	case !trouble:
		m.troubleSince = time.Time{}
	}
	if m.tunnelDown() {
		m.badWithoutProbe(now)
		return
	}
	if m.ctx == nil {
		return
	}
	// A group has at most one round in flight, regular or scoped (T11-12).
	// A regular round that falls due leaves out the groups whose own round
	// runs, so that round never holds the others back (T11-11); what the
	// round was for is owed to them.
	if len(need) > 0 && m.inflight == 0 && (m.wantProbe || !now.Before(m.nextProbe)) {
		free := slices.DeleteFunc(slices.Clone(need), func(g *group) bool { return g.flight != 0 })
		if len(free) > 0 {
			event, routeDue := m.wantProbe, m.routeDue || !now.Before(m.nextRoute)
			for _, g := range need {
				if g.flight != 0 {
					g.routeOwed = g.routeOwed || routeDue
					g.probeOwed = g.probeOwed || event
				} else if m.wantGroups[g.cfg.ID] {
					delete(m.wantGroups, g.cfg.ID) // this round answers the request
					g.requestStarted(now)
				}
			}
			m.startRound(now, free, false)
		}
	}
	// Scoped rounds have no shared gate: the regular one is not theirs, and
	// a request waits only for its own group's round (T11-11).
	for id := range m.wantGroups {
		g := m.find(id)
		if g == nil || g.fsm.View().State == fsm.StateOff || g.fsm.View().State == fsm.StatePaused {
			delete(m.wantGroups, id)
			continue
		}
		if g.flight != 0 || now.Sub(g.scopedAt) < scopedGap(g, now) {
			continue // one round in flight, and the trouble cadence
		}
		delete(m.wantGroups, id)
		g.requestStarted(now)
		m.startRound(now, []*group{g}, true)
	}
}

// requestStarted notes that a round answering a request for g starts now.
func (g *group) requestStarted(now time.Time) {
	if g.scopedSince.IsZero() || now.Sub(g.scopedAt) > 2*troubleSlow {
		g.scopedSince = now // a new run of requests
	}
	g.scopedAt = now
}

// notInFlight: no round of g runs.
func notInFlight(g *group) bool { return g.flight == 0 }

// scopedGap is the least time between two scoped rounds of g: the trouble
// cadence, 2 s for the first minute of requests and 10 s after.
func scopedGap(g *group, now time.Time) time.Duration {
	if g.scopedSince.IsZero() || now.Sub(g.scopedSince) < troubleFastFor {
		return scopedEvery
	}
	return troubleSlow
}

// evidenceApps are the indexes of g's apps whose paths and services are
// evidence: the ones with running processes (spec §7: route checks for
// the services of running protected apps only; final review C1). A round
// of its own for a group with nothing running (a "zatvor run --group"
// check) takes every app: the command will run under the group's rule.
func (g *group) evidenceApps(scoped bool) []int {
	var out []int
	for ai := range g.cfg.Apps {
		if ai < len(g.appProcs) && len(g.appProcs[ai]) > 0 {
			out = append(out, ai)
		}
	}
	if len(out) == 0 && scoped {
		for ai := range g.cfg.Apps {
			out = append(out, ai)
		}
	}
	return out
}

// appPath is the path of one app in the current mode: an env app without
// a proxy of its own goes through the dev-tools inbound (the system path
// while the engine has no dev-tools port) only in our tunnel mode with
// dev-tools routing on, the one case where something hands it that
// inbound; otherwise it goes direct, and so does its probe (envPath;
// final re-review C1).
func (m *Manager) appPath(ref settings.AppRef) PathSpec {
	fallback := PathSpec{Kind: PathDirect}
	if m.p.Mode == settings.ModeTunnel && m.devOn {
		fallback = PathSpec{Kind: PathSystem}
		if port := m.eng.Ports.DevTools; port > 0 {
			fallback = PathSpec{Kind: PathEnv, URL: "http://127.0.0.1:" + strconv.Itoa(port)}
		}
	}
	return appPath(ref, m.cat, m.d.Home, m.d.UserEnv, fallback)
}

// groupPaths are the probe paths of g's apps (indexes into cfg.Apps); a
// group without apps is judged on the system path.
func (m *Manager) groupPaths(g *group, apps []int) []PathSpec {
	var out []PathSpec
	for _, ai := range apps {
		p := m.appPath(g.cfg.Apps[ai])
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = []PathSpec{{Kind: PathSystem}}
	}
	return out
}

func (m *Manager) startRound(now time.Time, need []*group, scoped bool) {
	routeDue := !scoped && (m.routeDue || !now.Before(m.nextRoute))
	r := round{scoped: scoped, gens: map[string]uint64{}, groupPaths: map[string][]PathSpec{}, groupTraces: map[string][]traceKey{}}
	for _, g := range need {
		gen := g.fsm.View().Gen
		r.gens[g.cfg.ID] = gen
		apps := g.evidenceApps(scoped)
		paths := m.groupPaths(g, apps)
		r.groupPaths[g.cfg.ID] = paths
		for _, p := range paths {
			if !slices.Contains(r.paths, p) {
				r.paths = append(r.paths, p)
			}
		}
		for _, ai := range apps {
			app, ok := m.cat[g.cfg.Apps[ai].Catalog]
			if !ok {
				continue
			}
			p := m.appPath(g.cfg.Apps[ai])
			for _, host := range app.Services {
				k := traceKey{p, host}
				if !slices.Contains(r.groupTraces[g.cfg.ID], k) {
					r.groupTraces[g.cfg.ID] = append(r.groupTraces[g.cfg.ID], k)
				}
				// A failed trace is not evidence held: it is run again in the
				// next round (T9-3).
				t, have := g.ev.traces[k]
				have = have && t.Status == probe.StatusOK && t.IP.IsValid()
				if (routeDue || g.routeOwed || g.ev.gen != gen || !have) && !slices.Contains(r.traces, k) {
					r.traces = append(r.traces, k)
				}
			}
		}
	}
	if routeDue {
		m.routeDue, m.nextRoute = false, now.Add(routeEvery)
	}
	if !scoped && (m.dnsDue || !now.Before(m.nextDNS)) {
		r.dns = true
		m.dnsDue, m.nextDNS = false, now.Add(dnsEvery)
	}
	m.seq++
	r.seq = m.seq
	for _, g := range need {
		g.flight, g.routeOwed = r.seq, false
	}
	if !scoped {
		m.inflight++
		m.wantProbe = false
		m.regularRounds++
	} else {
		m.scopedRounds++
		m.scopedLive++
	}
	ctx, ps, results := m.ctx, m.d.Probe, m.results
	go func() {
		res := runRound(ctx, ps, r)
		select {
		case results <- res:
		case <-ctx.Done():
		}
	}()
}

// runRound runs every probe of r in parallel.
func runRound(ctx context.Context, ps ProbeSet, r round) roundResult {
	res := roundResult{round: r, ip: map[PathSpec]ipPair{}, tr: map[traceKey]probe.TraceResult{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range r.paths {
		wg.Go(func() {
			var pair ipPair
			var w sync.WaitGroup
			w.Go(func() { pair.v4 = ps.IP(ctx, p, 4, r.seq) })
			w.Go(func() { pair.v6 = ps.IP(ctx, p, 6, r.seq) })
			w.Go(func() { pair.proxied = ps.Proxied(ctx, p) })
			w.Wait()
			mu.Lock()
			res.ip[p] = pair
			mu.Unlock()
		})
	}
	for _, k := range r.traces {
		wg.Go(func() {
			t := ps.Trace(ctx, k.path, k.host, r.seq)
			mu.Lock()
			res.tr[k] = t
			mu.Unlock()
		})
	}
	if r.dns {
		wg.Go(func() {
			d := ps.Resolver(ctx, r.seq)
			mu.Lock()
			res.resolver = &d
			mu.Unlock()
		})
	}
	wg.Go(func() {
		tz, sp := ps.TimeZone(), ps.SystemProxyURL()
		mu.Lock()
		res.tz, res.sysProxy = tz, sp
		mu.Unlock()
	})
	wg.Wait()
	return res
}

func (m *Manager) onResult(now time.Time, res roundResult) {
	// A probe at once is for events only (connect, network, wake, config).
	// An unknown verdict's WantProbe, or missing evidence, waits for the
	// trouble cadence: 2 s, then 10 s; never back to back (T9-3).
	want := m.wantProbe
	missing, unknown := false, false
	if res.scoped {
		m.scopedLive--
	} else {
		m.inflight--
	}
	m.rounds++
	m.updateChecks(now, res)
	for id, gen := range res.gens {
		g := m.find(id)
		if g == nil {
			continue
		}
		if g.flight == res.seq {
			g.flight = 0
			if g.probeOwed { // an event came while this round ran
				g.probeOwed = false
				m.wantGroups[id] = true
			}
		}
		if res.seq <= g.applied {
			continue // a round that started later was applied already (T11-12)
		}
		if g.fsm.View().Gen != gen {
			continue // a newer generation began after this round started (K14)
		}
		g.applied = res.seq
		if g.ev.gen != gen || g.ev.ip == nil {
			g.ev = evidence{gen: gen, ip: map[PathSpec]ipPair{}, traces: map[traceKey]probe.TraceResult{}}
		}
		for _, p := range res.groupPaths[id] {
			if pair, ok := res.ip[p]; ok {
				g.ev.ip[p] = pair
			}
		}
		for _, k := range res.groupTraces[id] {
			if t, ok := res.tr[k]; ok {
				g.ev.traces[k] = t
			}
		}
		v, why, ok := m.verdict(g, res.groupPaths[id], res.groupTraces[id])
		if ok {
			g.verdict, g.verdictGen = v, gen
			m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.Verdict, At: now, Gen: gen, Verdict: v, Reason: why}), now)
		}
		if res.scoped {
			// A round of its own moves only this group's schedule: a group
			// the regular rounds probe takes its second look in a round of
			// its own on the trouble cadence; an idle one waits for the
			// next request (T11-12).
			if (!ok || v == rules.Unknown) && slices.Contains(m.probeNeed(), g) {
				m.wantGroups[id] = true
			}
			continue
		}
		missing = missing || !ok
		unknown = unknown || ok && v == rules.Unknown
	}
	m.wantProbe = want
	if res.scoped {
		return // the regular cadence is not moved by a round of its own
	}
	// An unknown verdict puts the next round on the trouble cadence, also
	// for a group that is still ok (K13's second look, T9-6).
	since := m.troubleSince
	if since.IsZero() {
		since = now
	}
	every := probeEvery(m.p.Mode, m.anyNotOK() || unknown, since, now)
	if missing {
		every = min(every, troubleFast)
	}
	m.nextProbe = now.Add(every)
}

// verdict combines the evidence of g: every path's IPv4 answers and its
// IPv6 answers (only "none" is left out: no IPv6 route on a direct path,
// or no IPv6 answer through a proxy whose IPv4 is ok; any other IPv6
// result without answers is unknown, T9-2, T9-5), every route trace (one
// source, Single), and the DNS config analysis (only a bad one counts, D5;
// why is then fsm.ReasonDNSConfig unless the exit itself is bad). The
// allow decision is rules.Evaluate's alone (T6-1). ok is false while
// evidence is missing.
func (m *Manager) verdict(g *group, paths []PathSpec, traces []traceKey) (v rules.Verdict, why string, ok bool) {
	g.split = false
	base := m.observation()
	v = rules.OK
	for _, p := range paths {
		pair, ok := g.ev.ip[p]
		if !ok {
			return "", "", false
		}
		o := base
		o.Family, o.Answers = 4, pair.v4.Answers
		v = worse(v, m.ipVerdict(g, p, traces, o))
		switch v6 := pair.ipv6(); {
		case len(v6.Answers) > 0:
			o.Family, o.Answers = 6, v6.Answers
			v = worse(v, m.ipVerdict(g, p, traces, o))
		case v6.Status == probe.StatusNone:
			// No IPv6 egress (T9-2, T9-5): nothing leaves by IPv6.
		default:
			v = worse(v, rules.Unknown)
		}
	}
	for _, k := range traces {
		t, ok := g.ev.traces[k]
		if !ok {
			return "", "", false
		}
		if t.Status != probe.StatusOK || !t.IP.IsValid() {
			v = worse(v, rules.Unknown)
			continue
		}
		o := base
		o.Family, o.Single = 4, true
		if !t.IP.Unmap().Is4() {
			o.Family = 6
		}
		o.Answers = []rules.Answer{{Service: k.host, Addr: t.IP}}
		ip, loc := t.IP.Unmap(), t.Loc
		o.Country = func(a netip.Addr) string {
			if a == ip {
				return loc
			}
			return m.d.Probe.Country(a)
		}
		v = worse(v, rules.Evaluate(g.cfg.Rule, o))
	}
	if m.p.Mode == settings.ModeTunnel && m.eng.Phase != engine.Connected {
		return rules.Bad, "", true // our mode: no tunnel, no exit to allow
	}
	if g.dns == rules.Bad && v != rules.Bad {
		return rules.Bad, fsm.ReasonDNSConfig, true
	}
	return v, "", true
}

// ipVerdict is the verdict of one path's IP answers of one family. In the
// protection-only mode another client's routing may send one IP service
// around the VPN (seen: api.ipify.org direct, the other two through the
// VPN). That service then reports the home address while the protected
// services themselves see the allowed exit. Such a split is not the apps'
// leak: when the allowed answers alone are ok (two agree) and every route
// trace of the group on this path is ok, the answers outside the rule are
// a warning (the IPv4 row names the service), not bad. A VPN that drops
// shows on every service at once and stays bad; so does a protected
// service that sees the wrong address (its trace is bad).
func (m *Manager) ipVerdict(g *group, p PathSpec, traces []traceKey, o rules.Observation) rules.Verdict {
	v := rules.Evaluate(g.cfg.Rule, o)
	if v != rules.Bad || m.p.Mode != settings.ModeProtectionOnly || !m.tracesOK(g, p, traces) {
		return v
	}
	var allowed []rules.Answer
	for _, a := range o.Answers {
		one := o
		one.Answers, one.Single = []rules.Answer{a}, true
		if rules.Evaluate(g.cfg.Rule, one) == rules.OK {
			allowed = append(allowed, a)
		}
	}
	if len(allowed) == len(o.Answers) {
		return v
	}
	ok := o
	ok.Answers = allowed
	if rules.Evaluate(g.cfg.Rule, ok) != rules.OK {
		return v
	}
	g.split = true
	return rules.OK
}

// tracesOK: g has at least one route trace on path p, and every one of
// them answered with an address the rule allows.
func (m *Manager) tracesOK(g *group, p PathSpec, traces []traceKey) bool {
	base := m.observation()
	n := 0
	for _, k := range traces {
		if k.path != p {
			continue
		}
		t, ok := g.ev.traces[k]
		if !ok || t.Status != probe.StatusOK || !t.IP.IsValid() {
			return false
		}
		o := base
		o.Family, o.Single = 4, true
		if !t.IP.Unmap().Is4() {
			o.Family = 6
		}
		ip, loc := t.IP.Unmap(), t.Loc
		o.Answers = []rules.Answer{{Service: k.host, Addr: t.IP}}
		o.Country = func(a netip.Addr) string {
			if a == ip {
				return loc
			}
			return m.d.Probe.Country(a)
		}
		if rules.Evaluate(g.cfg.Rule, o) != rules.OK {
			return false
		}
		n++
	}
	return n > 0
}

// observation is the tunnel part of every observation.
func (m *Manager) observation() rules.Observation {
	o := rules.Observation{Country: m.d.Probe.Country}
	if m.p.Mode == settings.ModeTunnel && m.eng.Phase == engine.Connected {
		o.TunnelUp, o.TunnelCountry = true, m.eng.Country
		for _, s := range []string{m.eng.Check.IPv4, m.eng.Check.IPv6} {
			if a, err := netip.ParseAddr(s); err == nil {
				o.TunnelExit = append(o.TunnelExit, a.Unmap())
			}
		}
	}
	return o
}

func (m *Manager) updateChecks(now time.Time, res roundResult) {
	// Each part comes from the newest round started that has it.
	newer := func(last *uint64) bool {
		if res.seq <= *last {
			return false
		}
		*last = res.seq
		return true
	}
	if newer(&m.checkSeq.env) {
		m.sysProxy = res.sysProxy
		tz := CheckView{Status: "unknown", Country: res.tz, Value: res.tz, At: now, Gen: m.netGen}
		if res.tz != "" {
			tz.Status = "ok"
		}
		m.checks.TimeZone = tz
	}
	var first *ipPair
	for _, p := range res.paths {
		if pair, ok := res.ip[p]; ok && (first == nil || p.Kind == PathSystem) {
			pp := pair
			first = &pp
		}
	}
	if first != nil && newer(&m.checkSeq.ip) {
		m.checks.Tunnel = m.ipCheck(first.v4, now)
		m.checks.IPv6 = m.ipCheck(first.ipv6(), now)
	}
	if len(res.tr) > 0 && newer(&m.checkSeq.route) {
		var tv []TraceView
		for _, k := range res.traces {
			t := res.tr[k]
			v := TraceView{Host: k.host, Path: string(k.path.Kind), Status: string(t.Status), At: now, Gen: m.netGen}
			if t.IP.IsValid() {
				v.IP, v.Country = t.IP.String(), t.Loc
			}
			tv = append(tv, v)
		}
		m.checks.Route = tv
	}
	if r := res.resolver; r != nil && newer(&m.checkSeq.dns) {
		c := CheckView{Status: string(r.Status), At: now, Gen: m.netGen}
		if r.Resolver.IsValid() {
			c.Value, c.Country = r.Resolver.String(), m.d.Probe.Country(r.Resolver)
		}
		m.checks.DNS = c
	}
}

func (m *Manager) ipCheck(r probe.Result, now time.Time) CheckView {
	c := CheckView{Status: string(r.Status), At: now, Gen: m.netGen}
	if len(r.Answers) > 0 {
		a := r.Answers[0].Addr
		c.Value, c.Country = a.String(), m.d.Probe.Country(a)
		c.Total = len(r.Answers)
		for _, b := range r.Answers {
			if b.Addr == a {
				c.Agree++
			}
			c.Answers = append(c.Answers, AnswerView{Service: serviceHost(b.Service), Value: b.Addr.String(), Country: m.d.Probe.Country(b.Addr)})
		}
	}
	return c
}

// serviceHost is the host of an IP service URL ("https://api.ipify.org"
// gives "api.ipify.org"); anything else is kept as it is.
func serviceHost(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return u.Host
	}
	return s
}

// ---- commands ----

// Pause turns protection off for 15 or 60 minutes (D2): frozen apps are
// resumed and nothing is frozen or closed until it ends. It lives in
// memory only (P5).
func (m *Manager) Pause(d time.Duration) error {
	if d != 15*time.Minute && d != 60*time.Minute {
		return ErrBadPause
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.d.Clock.Now()
	m.pausedUntil = now.Add(d)
	m.stepAll(now, fsm.Input{Kind: fsm.UserPause, Until: m.pausedUntil})
	m.changed()
	return nil
}

// CheckAddress is "Проверить" in the protection-only mode: one check of
// the address on the system path, the way the apps that use the system
// proxy go. The user asked for it, so it runs also while no protected app
// is running (the regular rounds probe only for running apps, README
// "What Zatvor sends"); its result is the hero's address and the IPv4 and
// IPv6 checks. ok is false outside the protection-only mode.
func (m *Manager) CheckAddress(ctx context.Context) (res engine.CheckResult, ok bool) {
	m.mu.Lock()
	if !m.p.Enabled || m.p.Mode != settings.ModeProtectionOnly {
		m.mu.Unlock()
		return engine.CheckResult{}, false
	}
	m.seq++
	r := round{paths: []PathSpec{{Kind: PathSystem}}, scoped: true, seq: m.seq}
	ps := m.d.Probe
	m.mu.Unlock()

	out := runRound(ctx, ps, r)

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.d.Clock.Now()
	m.updateChecks(now, out)
	m.changed()
	pair := out.ip[r.paths[0]]
	v6 := pair.ipv6()
	res = engine.CheckResult{Status: engine.Status(pair.v4.Status), IPv6Status: engine.Status(v6.Status), At: now}
	if len(pair.v4.Answers) > 0 {
		res.IPv4 = pair.v4.Answers[0].Addr.String()
		c := m.ipCheck(pair.v4, now)
		res.Agree, res.Total = c.Agree, c.Total
	}
	if len(v6.Answers) > 0 {
		res.IPv6 = v6.Answers[0].Addr.String()
	}
	return res, true
}

// Resume ends a pause early.
func (m *Manager) Resume() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.d.Clock.Now()
	m.pausedUntil = time.Time{}
	m.stepAll(now, fsm.Input{Kind: fsm.UserResume})
	m.changed()
}

// CloseNow closes the frozen group with this id at once ("" closes every
// frozen group). It never resumes first.
func (m *Manager) CloseNow(id string) error {
	return m.command(id, fsm.CloseNow)
}

// Keep keeps the group frozen for this episode: its close timer stops
// (P6). Nothing is persisted.
func (m *Manager) Keep(id string) error {
	if id == "" {
		return ErrNoGroup
	}
	return m.command(id, fsm.Keep)
}

func (m *Manager) command(id string, kind fsm.InputKind) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.d.Clock.Now()
	if id == "" {
		m.stepAll(now, fsm.Input{Kind: kind})
	} else {
		g := m.find(id)
		if g == nil {
			return ErrNoGroup
		}
		m.do(g, g.fsm.Step(fsm.Input{Kind: kind, At: now}), now)
	}
	m.changed()
	return nil
}

// changed publishes and wakes the loop after a command.
func (m *Manager) changed() {
	m.syncBlocks(m.d.Clock.Now())
	m.publish()
	m.poke()
}

// Configure validates, saves and applies a new configuration; the previous
// one can be restored with Undo.
func (m *Manager) Configure(p settings.Protection) error {
	if err := validate(p, m.d.Catalog); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.d.Save(p); err != nil {
		return err
	}
	prev := m.p
	m.prev = &prev
	m.apply(p)
	return nil
}

// Undo restores the configuration before the last Configure, once.
func (m *Manager) Undo() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prev == nil {
		return ErrNothingToUndo
	}
	p := *m.prev
	if err := m.d.Save(p); err != nil {
		return err
	}
	m.prev = nil
	m.apply(p)
	return nil
}

func (m *Manager) apply(np settings.Protection) {
	now := m.d.Clock.Now()
	old := m.p
	m.p = normalize(np)
	byID := map[string]*group{}
	var runs []*group // ad-hoc runs are not in settings: they stay
	for _, g := range m.groups {
		if g.run != nil {
			runs = append(runs, g)
			continue
		}
		byID[g.cfg.ID] = g
	}
	if old.Enabled && !m.p.Enabled {
		// Off ends a pause: on again, the groups check afresh and the view
		// must not still say "paused" (M1).
		m.pausedUntil = time.Time{}
	}
	var next []*group
	for _, gc := range m.p.Groups {
		g, ok := byID[gc.ID]
		if !ok {
			next = append(next, m.newGroup(gc, now))
			continue
		}
		delete(byID, gc.ID)
		m.configureFSM(g)
		appsChanged := !reflect.DeepEqual(g.cfg.Apps, gc.Apps)
		if appsChanged || !reflect.DeepEqual(g.cfg.Rule, gc.Rule) {
			g.remapApps(gc.Apps)
			if appsChanged {
				// Paths of apps no longer in the group are no longer
				// blocked; those of its running trees stay (remapApps
				// marked the processes of removed apps dropped).
				g.static, g.seen = m.staticPaths(gc.Apps), nil
				g.notePaths()
			}
			g.cfg = gc
			// New rule or apps: no earlier verdict counts.
			m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.NetChange, At: now}), now)
		}
		g.cfg = gc
		if old.Enabled != m.p.Enabled {
			kind := fsm.Disable
			if m.p.Enabled {
				kind = fsm.Enable
			}
			m.do(g, g.fsm.Step(fsm.Input{Kind: kind, At: now}), now)
		}
		next = append(next, g)
	}
	for _, g := range runs {
		m.configureFSM(g)
		if g.run.ref != "" {
			// A run follows its group's rule while it runs (M5); a removed
			// group leaves it with the rule it had.
			if i := slices.IndexFunc(m.p.Groups, func(gc settings.Group) bool { return gc.ID == g.run.ref }); i >= 0 &&
				!reflect.DeepEqual(g.cfg.Rule, m.p.Groups[i].Rule) {
				g.cfg.Rule = m.p.Groups[i].Rule
				m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.NetChange, At: now}), now)
			}
		}
		if old.Enabled != m.p.Enabled {
			kind := fsm.Disable
			if m.p.Enabled {
				kind = fsm.Enable
			}
			m.do(g, g.fsm.Step(fsm.Input{Kind: kind, At: now}), now)
		}
		next = append(next, g)
	}
	m.groups = next
	if len(byID) > 0 {
		// Removed groups: no longer protected. Their blocks go first, then
		// what was frozen is resumed.
		_ = m.pushBlocks(now)
		for id, g := range byID {
			m.resume(g, id, now)
		}
	}
	if old.Mode != m.p.Mode {
		m.stepAll(now, fsm.Input{Kind: fsm.NetChange})
		m.engKnown = false
	}
	m.checkGateway(now)
	// Analyse the services again at once, under the same lock: a verdict of
	// the old config or mode never counts, and no round delivered after this
	// change sees the verdict missing (T9-6).
	m.cfg, m.cfgCheck = nil, CheckView{}
	for _, g := range m.groups {
		g.dns = ""
	}
	m.engineInput(now)
	m.routeDue, m.wantProbe, m.nextScan = true, true, now
	m.changed()
}

// ---- reads ----

// View is the current protection state.
func (m *Manager) View() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.view()
}

func (m *Manager) publish() {
	v := m.view()
	if reflect.DeepEqual(v, m.lastView) {
		return
	}
	m.lastView = v
	if m.d.OnChange != nil {
		m.d.OnChange(v)
	}
}

func (m *Manager) view() View {
	v := View{Enabled: m.p.Enabled, Mode: m.p.Mode, Trusted: m.trusted, CanUndo: m.prev != nil,
		Groups: []GroupView{}, Suggestions: []rules.Suggestion{}, Warnings: []string{}, Checks: m.checks}
	if !m.pausedUntil.IsZero() {
		t := m.pausedUntil
		v.PausedUntil = &t
	}
	if v.Checks.Route == nil {
		v.Checks.Route = []TraceView{}
	} else {
		v.Checks.Route = slices.Clone(v.Checks.Route)
	}
	v.Checks.DNSConfig = m.cfgCheck
	up := m.p.Mode == settings.ModeTunnel && m.eng.Phase == engine.Connected
	if m.p.Mode == settings.ModeTunnel {
		c := m.eng.Check
		v.Checks.Tunnel = CheckView{Status: string(c.Status), Value: c.IPv4, Country: m.eng.Country, Agree: c.Agree, Total: c.Total, At: c.At, Gen: c.Gen}
		v.Checks.IPv6 = CheckView{Status: string(c.IPv6Status), Value: c.IPv6, At: c.At, Gen: c.Gen}
		if !up {
			v.Checks.Tunnel.Status = string(rules.Bad)
		}
	}
	for _, g := range m.groups {
		fv := g.fsm.View()
		noAutoClose := m.blockOnly(g) && !m.frozenCovered(g) // D1: "block" closes nothing by itself
		gv := GroupView{ID: g.cfg.ID, Name: g.cfg.Name, State: fv.State, Since: fv.Since, CloseAt: fv.CloseAt, Reason: fv.Reason,
			Kept:      fv.State == fsm.StateSuspect && fv.CloseAt == nil && !m.p.KeepFrozen && !noAutoClose,
			Isolation: m.isolation(g), Level: string(m.levelOf(g)), CutError: g.cutErr, Closing: g.closing, Apps: []AppView{}}
		frozen := m.d.Freezer.Frozen()[g.cfg.ID]
		for ai, ref := range g.cfg.Apps {
			var procs []ptable.Proc
			if ai < len(g.appProcs) {
				procs = g.appProcs[ai]
			}
			gv.Apps = append(gv.Apps, AppView{ID: appID(ref), Name: appName(ref, m.cat), Procs: len(procs),
				Status: m.appStatus(g, fv.State, ref, procs, frozen), Bypass: m.bypassing(procs)})
		}
		v.Groups = append(v.Groups, gv)
		if up && g.verdict == rules.Bad {
			v.Suggestions = m.suggest(v.Suggestions, g.cfg.Rule)
		}
	}
	if m.trusted && m.p.Mode == settings.ModeTunnel {
		v.Warnings = append(v.Warnings, warningTrustedProxyMode)
	}
	if slices.ContainsFunc(m.groups, func(g *group) bool { return g.split && g.running }) {
		v.Warnings = append(v.Warnings, warningIPSplit)
	}
	if exit := m.exitCountry(); exit != "" && v.Checks.DNS.Country != "" && !strings.EqualFold(exit, v.Checks.DNS.Country) {
		v.Warnings = append(v.Warnings, warningDNSResolver)
	}
	if m.giveUp != nil {
		gu := *m.giveUp
		v.GiveUp = &gu
		v.Warnings = append(v.Warnings, warningGiveUp)
	}
	if m.adoptPending {
		v.Warnings = append(v.Warnings, warningAdoptPending)
	}
	if m.d.NetwatchOK != nil && !m.d.NetwatchOK() {
		v.Warnings = append(v.Warnings, warningNetwatch)
	}
	if runtime.GOOS == "windows" && m.d.Own().WebViewDataDir == "" {
		v.Warnings = append(v.Warnings, warningWebViewUnknown)
	}
	return v
}

func (m *Manager) exitCountry() string {
	if m.p.Mode == settings.ModeTunnel {
		return m.eng.Country
	}
	return m.checks.Tunnel.Country
}

func (m *Manager) suggest(out []rules.Suggestion, r settings.Rule) []rules.Suggestion {
	v4, _ := netip.ParseAddr(m.eng.Check.IPv4)
	v6, _ := netip.ParseAddr(m.eng.Check.IPv6)
	for _, s := range rules.Suggest(r, v4, v6, m.eng.Country) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func (m *Manager) appStatus(g *group, st fsm.State, ref settings.AppRef, procs []ptable.Proc, frozen []sysapi.ProcID) string {
	level := m.levelOf(g)
	isFrozen := func(p ptable.Proc) bool {
		return slices.ContainsFunc(frozen, func(id sysapi.ProcID) bool { return sameID(id, p.ID) })
	}
	// Every process of the app is held by the kernel at lv (and none is
	// frozen): only then does the view say so.
	all := func(lv hrules.Level) bool {
		return !slices.ContainsFunc(procs, func(p ptable.Proc) bool { return isFrozen(p) || !m.coveredAt(g, p, lv) })
	}
	switch {
	case len(procs) == 0 && st == fsm.StateClosed:
		return StatusClosed
	case len(procs) == 0:
		return StatusNotRunning
	case slices.ContainsFunc(procs, func(p ptable.Proc) bool {
		return slices.ContainsFunc(g.pending, func(id sysapi.ProcID) bool { return sameID(id, p.ID) })
	}):
		return StatusClosePending // D6: a polite close left it running, cut
	case slices.ContainsFunc(procs, func(p ptable.Proc) bool { return g.elevated[p.ID] || p.Elevated && !m.helperOK() }):
		return StatusElevated
	case (st == fsm.StateSuspect || st == fsm.StateClosed) &&
		slices.ContainsFunc(procs, func(p ptable.Proc) bool {
			return g.failedAt(p.ID) >= 0
		}):
		return StatusFreezeFailed
	case level != hrules.LevelNone && slices.ContainsFunc(procs, func(p ptable.Proc) bool { return g.argsOnly[p.ID] }):
		return StatusNotBlockableArgs // D3: matched by its command line, frozen instead
	case (st == fsm.StateSuspect || st == fsm.StateClosed) && all(hrules.LevelCut):
		return StatusCut
	case st == fsm.StateSuspect:
		return StatusFrozen // a frozen app with an old connection is frozen (AppView.Bypass says it)
	case m.bypassing(procs):
		return StatusBypass
	case all(hrules.LevelProxyOnly) && m.cat[ref.Catalog].Proxy == "env" && !m.devOn:
		return StatusNeedsDevTools // D5: ignores the system proxy, and nothing hands it ours
	case all(hrules.LevelProxyOnly):
		return StatusProxyOnly
	}
	return StatusRunning
}

func (m *Manager) bypassing(procs []ptable.Proc) bool {
	return slices.ContainsFunc(procs, func(p ptable.Proc) bool { return m.bypass[p.ID] })
}

func appID(ref settings.AppRef) string {
	switch {
	case ref.Catalog != "":
		return ref.Catalog
	case ref.Path != "":
		return "path:" + ref.Path
	case ref.Exe != "":
		return "exe:" + ref.Exe
	}
	return "args:" + ref.Args
}

func appName(ref settings.AppRef, cat map[string]catalog.App) string {
	if a, ok := cat[ref.Catalog]; ok {
		return a.Name
	}
	n := ref.Path
	if n == "" {
		n = ref.Exe
	}
	if n != "" {
		n = strings.ReplaceAll(n, `\`, "/")
		return n[strings.LastIndexByte(n, '/')+1:]
	}
	return ref.Args
}

// Apps is the catalog with whether each app is installed (its folder or
// file exists; only stat) and running now.
func (m *Manager) Apps() []AppInfo {
	procs, err := m.d.Table.Snapshot() // its own read: scans may be off
	if err != nil {
		procs = nil
	}
	own := m.d.Own()
	out := make([]AppInfo, 0, len(m.d.Catalog))
	for _, a := range m.d.Catalog {
		trees := match.Match(procs, []settings.Group{{ID: a.ID, Apps: []settings.AppRef{{Catalog: a.ID}}}}, m.d.Catalog, own)
		out = append(out, AppInfo{ID: a.ID, Name: a.Name, NameEN: a.NameEN, Category: a.Category,
			Installed: catalog.Installed(a, os.Getenv), Running: len(trees[a.ID]) > 0, Terminal: a.Proxy == "env"})
	}
	return out
}

// Networks is the current gateway MAC and whether it is trusted.
func (m *Manager) Networks() Networks {
	mac, err := m.d.Gateway()
	if err != nil {
		mac = ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return Networks{GatewayMAC: mac, Trusted: mac != "" && m.isTrusted(mac)}
}

// ---- failover and exits (D7, P3) ----

// NextProfile picks the failover profile after current: the next one of
// Failover.Profiles, in order, whose last confirmed exit country every
// group with protected apps running allows. Off unless Failover.Enabled.
func (m *Manager) NextProfile(current string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.p.Failover.Enabled {
		return "", false
	}
	for _, id := range m.p.Failover.Profiles {
		if id == current {
			continue
		}
		if c := m.exits[id]; c != "" && m.allowedEverywhere(c) {
			return id, true
		}
	}
	return "", false
}

// exampleExit stands for an exit address of country c when only the country
// is known (TEST-NET-1: never a real exit).
var exampleExit = netip.MustParseAddr("192.0.2.1")

func (m *Manager) allowedEverywhere(c string) bool {
	for _, g := range m.groups {
		if !g.running || g.fsm.View().State == fsm.StateOff {
			continue
		}
		o := rules.Observation{Family: 4, Single: true, Answers: []rules.Answer{{Service: "exits", Addr: exampleExit}},
			TunnelUp: true, TunnelCountry: c, Country: func(netip.Addr) string { return c }}
		if rules.Evaluate(g.cfg.Rule, o) != rules.OK {
			return false
		}
	}
	return true
}

func (m *Manager) loadExits() {
	if m.d.ExitsPath == "" {
		return
	}
	b, err := os.ReadFile(m.d.ExitsPath)
	if err != nil {
		return
	}
	var doc map[string]string
	if json.Unmarshal(b, &doc) == nil {
		for k, v := range doc {
			m.exits[k] = v
		}
	}
}

func (m *Manager) saveExits() {
	if m.d.ExitsPath == "" {
		return
	}
	b, _ := json.MarshalIndent(m.exits, "", "  ")
	if err := os.MkdirAll(filepath.Dir(m.d.ExitsPath), 0o700); err == nil {
		err = atomicfile.Write(m.d.ExitsPath, b, 0o600)
		if err == nil {
			return
		}
	}
	m.d.Logf("protect: cannot save %s", ExitsFile)
}
