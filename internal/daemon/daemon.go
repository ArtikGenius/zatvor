// Package daemon assembles zatvord: the single-instance lock, the journal
// revert of a previous run, settings, the encrypted profile store, the
// connection engine, the subscription service, developer-tool routing and
// the local API.
//
// In safe mode (the default) every system change goes to a recorder that
// appends to Logs/safe-mode.jsonl, so nothing outside the data directory is
// written. The daemon installs nothing system-wide (R41): its only system
// changes in live mode are the system proxy, through the engine, and the
// developer-tool files when the user turns that feature on.
//
// The two modes never share state that a system change depends on: each
// has its own journal (Journal/safe, Journal/live; R16) and its own profile
// store (Data/store/safe, Data/store/live; R43). The safe store's key is a
// DPAPI-sealed file (store/safe.key; a plain key file off Windows), so a
// safe start never needs Credential Manager. Only the live store uses
// Credential Manager, after the one-time move of a DPAPI key file
// store/live.key into it (R17).
package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/atomicfile"
	"github.com/ArtikGenius/zatvor/internal/devtools"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/geo/assets"
	"github.com/ArtikGenius/zatvor/internal/geo/ipcountry"
	"github.com/ArtikGenius/zatvor/internal/helper/client"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/hwid"
	"github.com/ArtikGenius/zatvor/internal/instance"
	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/ojson"
	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/rotlog"
	"github.com/ArtikGenius/zatvor/internal/safemode"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/store"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
	"github.com/ArtikGenius/zatvor/internal/subsvc"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/sysproxy"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

// Names inside the data directories.
const (
	SettingsFile  = appdir.SettingsFile // in Dirs.Data
	StoreDir      = "store"             // in Dirs.Data: <mode>/ holds a store, <mode>.key its key file
	BinDir        = "bin"               // in Dirs.Data: the dev-tool wrappers
	SafeModeLog   = "safe-mode.jsonl"   // in Dirs.Logs: what safe mode would have changed
	StateFileName = "devtools.proxy"    // in Dirs.Run: the dev-tool proxy URL while connected
	LogFile       = "zatvord.log"       // in Dirs.Logs: the daemon log (zatvord writes it, the diagnostics read it)
)

// ErrLiveRefused: live mode needs Windows and an MSI build or env
// ZATVOR_ALLOW_LIVE=1 (ADR 0004); nothing was started.
var ErrLiveRefused = errors.New("daemon: live mode refused (it needs Windows and an MSI build or ZATVOR_ALLOW_LIVE=1)")

const (
	forwardWait     = 5 * time.Second  // a second start retries Forward this long
	discoveryCheck  = 5 * time.Second  // how often the discovery files are checked (K34)
	shutdownTimeout = 20 * time.Second // bounds Disconnect on exit
	fetchTimeout    = 20 * time.Second // one subscription request
)

// Options configure Run.
type Options struct {
	Dirs appdir.Dirs
	Mode safemode.Mode
	// LiveBuild: the binary was linked as an MSI build (safemode.LiveBuild).
	// On Windows it passes the live gate without ZATVOR_ALLOW_LIVE=1.
	LiveBuild  bool
	XrayPath   string // the Xray binary
	BundledGeo string // the bundled geo directory (tools/geofetch output)
	Version    string
	// Clock drives the engine, the subscription scheduler and the
	// discovery check. Nil: the wall clock.
	Clock xrayrun.Clock
	// Env looks up environment variables (the user's directories, the live
	// gate). Nil: os.Getenv.
	Env func(string) string
	// Log receives the daemon log. It never holds secrets. Nil: discarded.
	Log io.Writer
	// CheckServices are the IP-check URLs of the tunnel check (R6). Empty:
	// the engine's default public services. zatvord never sets it; it
	// exists for the live acceptance tests, which check against local echo
	// services. No flag or environment variable reaches it.
	CheckServices []string
	// SupervisorPID is the PID of the supervisor that started this daemon
	// (--supervised), 0 when none: one of Zatvor's own processes, never
	// frozen (K1).
	SupervisorPID int

	hooks *hooks // tests only
}

// devRoots are the user directories dev-tool files live under.
type devRoots struct{ Home, Documents, AppData string }

// hooks replace dependencies in tests.
type hooks struct {
	sysProxy  sysapi.SystemProxy // replaces the mode's system proxy
	roots     *devRoots          // replaces the user's directories
	lockName  string             // replaces instance.Name
	machineID string
	engine    func(*engine.Deps)
	started   func(addr string) // after the API started
	// writeState replaces the dev-tool state-file write of the pump.
	writeState func(path, v string) error
	// storeOpened is told the store directory and key file openStore uses.
	storeOpened func(dir, key string)
	onShow      func()
	// procs replaces the mode's process control (systemtests: a
	// testguard-checked live control).
	procs sysapi.ProcessControl
	// netBlocker replaces the mode's NetBlocker.
	netBlocker sysapi.NetBlocker
	// netwatchStart replaces netwatch.Start.
	netwatchStart func(context.Context) (<-chan netwatch.Event, error)
	// protect adjusts the protection manager's dependencies.
	protect func(*protect.Deps)
	// latency replaces xrayrun.Latency.
	latency func(ctx context.Context, xrayPath, assetDir string, outbounds []*ojson.Object, url string, timeout time.Duration) []xrayrun.LatencyResult
}

func (o *Options) defaults() {
	if o.Clock == nil {
		o.Clock = xrayrun.RealClock{}
	}
	if o.Env == nil {
		o.Env = os.Getenv
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.hooks == nil {
		o.hooks = &hooks{}
	}
}

func liveGate(o Options) error { return liveGateOn(o, liveSupported) }

// liveGateOn: live needs Windows and either an MSI build or
// ZATVOR_ALLOW_LIVE=1 (CI and dev builds).
func liveGateOn(o Options, supported bool) error {
	if o.Mode != safemode.Live {
		return nil
	}
	if !supported || (!o.LiveBuild && o.Env("ZATVOR_ALLOW_LIVE") != "1") {
		return ErrLiveRefused
	}
	return nil
}

// Run runs the daemon until ctx ends. If another instance holds the lock,
// it asks that one to show its window and returns nil. The start order is:
// the lock, emptying the dev-tool state file, the journal revert of the
// previous run, settings, the store, the services, the API, and then the
// subscription refresh when the user turned UpdateOnStart on. On exit it
// disconnects, turns dev tools off when they were on for this session only,
// reverts the journal and stops the API.
func Run(ctx context.Context, opts Options) error {
	opts.defaults()
	if opts.Dirs.Data == "" || opts.Dirs.Run == "" || opts.Dirs.Journal == "" || opts.Dirs.Logs == "" {
		return errors.New("daemon: the data directories are not set")
	}
	if err := liveGate(opts); err != nil {
		return err
	}
	l := log.New(opts.Log, "zatvord: ", log.LstdFlags|log.Lmsgprefix)
	d := &daemon{opts: opts, logf: l.Printf, quit: make(chan struct{})}

	name := opts.hooks.lockName
	if name == "" {
		name = instance.Name(opts.Dirs)
	}
	release, already, err := instance.Acquire(name)
	if err != nil {
		return err
	}
	if already {
		d.logf("another instance is running; asking it to show its window")
		return Forward(ctx, opts.Dirs)
	}
	defer release()
	return d.run(ctx)
}

// Forward asks the running instance to show its window. It retries for
// about 5 s, because that instance may still be starting and not have
// written its discovery file yet.
func Forward(ctx context.Context, dirs appdir.Dirs) error {
	deadline := time.Now().Add(forwardWait)
	for {
		err := instance.Forward(dirs)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("daemon: another instance is running but does not answer: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

type daemon struct {
	opts    Options
	logf    func(string, ...any)
	apiAddr string // the address of the last API start; run goroutine only

	quit     chan struct{} // closed by POST /v1/quit
	quitOnce sync.Once
	// userQuit is set when run ends through requestQuit: a clean exit the
	// user asked for, the only one that applies Protection.OnQuit.
	userQuit bool

	// protNetEvents is the second netwatch channel (Ruling P2): the daemon
	// starts netwatch once and fans its events out to the engine and to the
	// protection manager. Task 9 reads this channel (nil when netwatch is
	// unavailable); it must not start netwatch again. Written by run before
	// anything reads it.
	protNetEvents <-chan netwatch.Event
	stopNetwatch  context.CancelFunc
	// netwatch is the state of the network and power watch (netwatch*
	// constants), shown in the protection view and the diag bundle.
	netwatch atomic.Value
	// stopProtection stops the protection manager and waits for it.
	stopProtection func()
}

// requestQuit asks run to shut down and return nil, as when its ctx ends.
func (d *daemon) requestQuit() {
	d.logf("quit requested through the API")
	d.quitOnce.Do(func() { close(d.quit) })
}

func (d *daemon) run(ctx context.Context) error {
	o := d.opts
	stateFile := filepath.Join(o.Dirs.Run, StateFileName)
	// R23: nothing of a previous run may route dev tools to a dead port.
	if err := writeState(stateFile, ""); err != nil {
		return fmt.Errorf("daemon: empty the dev-tool state file: %w", err)
	}
	sys, err := openSystem(o)
	if err != nil {
		return err
	}
	d.logReverts("start", sys.journal.RevertAll(sys.reverters()))

	settingsPath := filepath.Join(o.Dirs.Data, SettingsFile)
	st, err := settings.Load(settingsPath)
	switch {
	case errors.Is(err, settings.ErrCorrupt):
		d.logf("settings: the file is damaged; using the defaults")
		st = settings.Defaults()
	case err != nil:
		return fmt.Errorf("daemon: %w", err)
	}

	raw, err := openStore(o, d.logf)
	if err != nil {
		return err
	}
	gs := &guardedStore{s: raw}
	if _, err := gs.Load(); err != nil {
		d.logf("store: cannot read the profile store (%s)", storeCode(err))
	}

	b := newBackend(d, settingsPath, st, stateFile, sys, gs)
	// The local event history (Task 10). A file that cannot be opened is
	// logged and the daemon runs without it.
	if hl, err := history.Open(filepath.Join(o.Dirs.Data, history.File)); err != nil {
		d.logf("history: cannot open the history file")
	} else {
		b.hist = hl
		defer hl.Close()
	}
	b.ensurePorts()

	country, loadCountry := ipcountry.Deferred(filepath.Join(o.BundledGeo, assets.V2flyGeoIP))
	ed := engine.Deps{
		XrayPath:     o.XrayPath,
		Assets:       assets.New(o.BundledGeo, filepath.Join(o.Dirs.Geo, "cache"), filepath.Join(o.Dirs.Geo, "sets")),
		Proxy:        sys.proxy,
		Ports:        b.enginePorts,
		InitialPorts: b.settings().Ports,
		SavePorts:    b.savePorts,
		Clock:        o.Clock,
		Options:      b.buildOptions,
		Safe:         o.Mode == safemode.Safe,
		Country:      country,
		LoadCountry:  loadCountry,
	}
	// D7: the next fallback profile whose last confirmed exit every running
	// group allows; nil manager (protection unavailable): none.
	ed.Failover = b.failover
	if len(o.CheckServices) > 0 {
		ed.CheckServices = append([]string(nil), o.CheckServices...)
		// Local echo services only: the volume probe has no local peer.
		ed.Volume = func(context.Context, subfetch.Dialer) error { return nil }
	}
	// netwatch starts in its own goroutine and feeds a bridge channel, so
	// a slow or failing Start never delays the engine or the API; without
	// events the engine and protection simply see none.
	nwCtx, stopNW := context.WithCancel(context.Background())
	d.stopNetwatch = stopNW
	bridge := make(chan netwatch.Event, 8)
	outs := netwatch.Fanout(bridge, 2)
	ed.NetEvents, d.protNetEvents = outs[0], outs[1]
	start := netwatch.Start
	if o.hooks.netwatchStart != nil {
		start = o.hooks.netwatchStart
	}
	d.netwatch.Store(netwatchStarting)
	go d.pumpNetwatch(nwCtx, bridge, start)
	if o.hooks.engine != nil {
		o.hooks.engine(&ed)
	}
	b.eng = engine.New(ed)
	protCtx, stopProt := context.WithCancel(context.Background())
	protDone := make(chan struct{})
	if err := d.startProtection(protCtx, protDone, b, sys, country, loadCountry); err != nil {
		d.logf("protection: unavailable (%v)", err)
		close(protDone)
	}
	// The manager stops first on exit: the disconnect that follows must not
	// read as a tunnel drop and freeze the apps of a daemon that is leaving.
	// What is frozen then stays in the journal for the next start (adopt).
	d.stopProtection = func() { stopProt(); <-protDone }

	sd := subsvc.Deps{
		Fetcher:   subfetch.New(fetchTimeout),
		Store:     gs,
		Tunnel:    b.eng,
		MachineID: d.machineID(),
		Device:    hwid.Device{OS: runtime.GOOS},
		Clock:     o.Clock,
		Version:   o.Version,
		OS:        runtime.GOOS,
		Logf:      d.logf,
	}
	b.svc = subsvc.New(sd)

	pumpCtx, stopPump := context.WithCancel(context.Background())
	pumpDone := make(chan struct{})
	smp := &sampler{
		clock: o.Clock, subs: b.fan.count, wake: b.fan.wake, state: b.eng.State, tags: b.eng.ProxyTags,
		query: queryXray, publish: b.fan.publish, logf: d.logf,
	}
	if sys.helper != nil {
		sys.helper.Start()
	}
	go func() {
		defer close(pumpDone)
		var wg sync.WaitGroup
		if sys.helper != nil {
			wg.Go(func() { b.pumpHelper(pumpCtx, sys.helper.Updates()) })
		}
		wg.Go(func() { b.pump(pumpCtx) })
		wg.Go(func() { smp.run(pumpCtx) })
		wg.Wait()
	}()

	if b.settings().DevTools {
		if _, err := b.setDevTools(true); err != nil {
			d.logf("devtools: enable at start: %s", devCode(err))
		}
	}

	srv := api.New(b, o.Dirs)
	svcCtx, stopSvc := context.WithCancel(context.Background())
	svcDone := make(chan struct{})
	exit := func() {
		d.shutdown(b, srv, stopSvc, svcDone, gs, stopPump, pumpDone, sys)
	}
	if err := d.startAPI(ctx, srv, b); err != nil {
		close(svcDone)
		exit()
		return err
	}
	if o.hooks.started != nil {
		o.hooks.started(d.apiAddr)
	}
	go func() {
		defer close(svcDone)
		if b.settings().UpdateOnStart {
			b.updateOnStart(svcCtx)
		}
		b.svc.Run(svcCtx)
	}()

	for {
		select {
		case <-ctx.Done():
			exit()
			return nil
		case <-d.quit:
			d.userQuit = true
			exit()
			return nil
		case <-o.Clock.After(discoveryCheck):
			d.checkDiscovery(srv)
		}
	}
}

// startProtection opens the mode's freeze journal and starts the
// protection manager on the second netwatch channel (P2). A journal that
// cannot be read is never treated as empty: protection stays unavailable
// and the processes it names stay as they are.
func (d *daemon) startProtection(ctx context.Context, done chan struct{}, b *backend, sys *system,
	country func(netip.Addr) string, loadCountry func()) error {
	o := d.opts
	fz, err := freezer.New(sys.procs, FreezeJournal(o.Dirs, o.Mode))
	if err != nil {
		return err
	}
	fz.SetLogf(d.logf)
	if sys.net != nil {
		fz.SetHelper(sys.net) // R3.8: elevated apps through the helper
	}
	exe, _ := os.Executable()
	self := sysapi.ProcID{PID: os.Getpid()}
	self.Created, _ = ptable.Created(self.PID)
	sup := supervisorProc(o.SupervisorPID, self.Created)
	pd := protect.Deps{
		Settings: func() settings.Protection { return b.settings().Protection },
		Save: func(p settings.Protection) error {
			return b.saveSettings(func(s *settings.Settings) { s.Protection = p })
		},
		Table:      ptable.New(),
		Freezer:    fz,
		Engine:     b.eng,
		Net:        d.protNetEvents,
		Clock:      o.Clock,
		Own:        func() match.Own { return ownProcs(exe, o.Env, self, sup, b.eng.XrayProc()) },
		Probe:      protect.Probes{CountryOf: country, Load: loadCountry},
		Record:     b.record,
		UserEnv:    protect.UserEnv,
		GiveUpPath: GiveUpMarker(o.Dirs, o.Mode),
		ExitsPath:  filepath.Join(o.Dirs.Data, protect.ExitsFile),
		RunsPath:   RunsFileFor(o.Dirs, o.Mode),
		DevToolsOn: b.devOn.Load,
		Blocker:    b.NetBlocker(),
		NetwatchOK: func() bool { return d.netwatchState() != netwatchPending && d.netwatchState() != netwatchUnavailable },
		OnChange:   func(v protect.View) { b.fan.publish(api.ProtectionEvent(v)) },
		Logf:       d.logf,
	}
	if o.hooks.protect != nil {
		o.hooks.protect(&pd)
	}
	b.prot = protect.New(pd)
	go func() {
		defer close(done)
		b.prot.Run(ctx)
	}()
	return nil
}

// ownProcs is Zatvor's own set (K1, D1): the directory of the running
// zatvord, our web-view data folder, and the exact processes of this
// daemon, its supervisor and its Xray. Each counts only with the creation
// time read while it was surely ours, so a reused PID is never taken for
// ours (a zero one matches only a snapshot entry without a creation time). The processes "zatvor run" starts
// are not ours.
func ownProcs(exe string, env func(string) string, procs ...sysapi.ProcID) match.Own {
	o := match.Own{WebViewDataDir: webViewDataDir(env)}
	if exe != "" {
		o.InstallDir = filepath.Dir(exe)
	}
	for _, id := range procs {
		if id.PID > 0 {
			o.PIDs = append(o.PIDs, id)
		}
	}
	return o
}

// supervisorProc pins the supervisor's PID to its creation time. The
// supervisor started this daemon, so it is older: a process under that
// PID that is not older is another one (the supervisor is gone), and the
// PID is kept without a creation time (see ownProcs).
func supervisorProc(pid int, self time.Time) sysapi.ProcID {
	if pid <= 0 {
		return sysapi.ProcID{}
	}
	c, err := ptable.Created(pid)
	if err != nil || c.IsZero() || self.IsZero() || !c.Before(self) {
		return sysapi.ProcID{PID: pid}
	}
	return sysapi.ProcID{PID: pid, Created: c}
}

// webViewDataDir is %LOCALAPPDATA%\dev.zatvor.ui\EBWebView, the folder the
// UI's WebView2 runs with. It is never empty: without LOCALAPPDATA it is
// derived from USERPROFILE, then from the user cache directory, because
// an empty value would let a rule match our own web view (K1).
func webViewDataDir(env func(string) string) string {
	base := env("LOCALAPPDATA")
	if base == "" {
		if up := env("USERPROFILE"); up != "" {
			base = strings.TrimRight(up, `\/`) + `\AppData\Local`
		}
	}
	if base == "" {
		base, _ = os.UserCacheDir()
	}
	if base == "" {
		base = "."
	}
	return strings.TrimRight(base, `\/`) + `\dev.zatvor.ui\EBWebView`
}

// The states of the network and power watch.
const (
	netwatchStarting    = "starting"    // Start has not returned yet
	netwatchPending     = "pending"     // Start has not returned after netwatchPendingAfter
	netwatchRunning     = "running"     // events flow
	netwatchUnavailable = "unavailable" // Start failed
)

// netwatchPendingAfter is how long Start may take before the daemon says
// so in its log, the protection view and the diag bundle: until it returns
// sleep, wake and network changes are not seen (final review I6).
const netwatchPendingAfter = 5 * time.Second

func (d *daemon) netwatchState() string {
	s, _ := d.netwatch.Load().(string)
	return s
}

// pumpNetwatch starts netwatch through start and copies its events to out,
// which it closes when ctx ends. Start runs in a goroutine of its own: one
// that has not returned after netwatchPendingAfter is logged and shown,
// and the pump keeps waiting for it. A failed Start is logged and leaves
// out silent.
func (d *daemon) pumpNetwatch(ctx context.Context, out chan<- netwatch.Event, start func(context.Context) (<-chan netwatch.Event, error)) {
	defer close(out)
	type started struct {
		evs <-chan netwatch.Event
		err error
	}
	done := make(chan started, 1)
	go func() {
		evs, err := start(ctx)
		done <- started{evs, err}
	}()
	var st started
	select {
	case st = <-done:
	case <-d.opts.Clock.After(netwatchPendingAfter):
		d.netwatch.Store(netwatchPending)
		d.logf("netwatch: start pending after %s: sleep, wake and network changes are not seen until it returns", netwatchPendingAfter)
		select {
		case st = <-done:
			if st.err == nil {
				d.logf("netwatch: started late")
			}
		case <-ctx.Done():
			return
		}
	case <-ctx.Done():
		return
	}
	if st.err != nil {
		d.netwatch.Store(netwatchUnavailable)
		d.logf("netwatch: unavailable (%v)", st.err)
		<-ctx.Done()
		return
	}
	d.netwatch.Store(netwatchRunning)
	evs := st.evs
	for {
		select {
		case ev, ok := <-evs:
			if !ok {
				return
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// startAPI starts the API and persists its port in LocalAPIPort (never in
// the Xray ports).
func (d *daemon) startAPI(ctx context.Context, srv *api.Server, b *backend) error {
	addr, err := srv.Start(ctx)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	d.apiAddr = addr
	_, ps, _ := net.SplitHostPort(addr)
	if port, _ := strconv.Atoi(ps); port != 0 && port != b.settings().LocalAPIPort {
		if err := b.saveSettings(func(s *settings.Settings) { s.LocalAPIPort = port }); err != nil {
			d.logf("settings: cannot save the local API port")
		}
	}
	return nil
}

// checkDiscovery writes the API's discovery and token files again when
// they disappeared while it runs (K34), so that clients find it again. The
// listener keeps running, so operations in flight are not cancelled (R57).
func (d *daemon) checkDiscovery(srv *api.Server) {
	_, derr := os.Stat(filepath.Join(d.opts.Dirs.Run, api.DiscoveryFile))
	_, terr := os.Stat(filepath.Join(d.opts.Dirs.Run, api.TokenFile))
	if derr == nil && terr == nil {
		return
	}
	d.logf("api: the discovery files are gone; writing them again")
	if err := srv.Republish(); err != nil {
		d.logf("api: cannot write the discovery files")
	}
}

func (d *daemon) shutdown(b *backend, srv *api.Server, stopSvc context.CancelFunc, svcDone <-chan struct{},
	gs *guardedStore, stopPump context.CancelFunc, pumpDone <-chan struct{}, sys *system) {
	if d.userQuit && b.prot != nil {
		// D4: OnQuit decides for the cut groups, every other block is
		// lifted; before the frozen apps are settled below, so a resumed
		// app has its network back.
		b.prot.QuitBlocks()
	}
	if d.stopProtection != nil {
		d.stopProtection()
	}
	if d.userQuit {
		settleFrozenOnQuit(sys.procs, sys.net, FreezeJournal(d.opts.Dirs, d.opts.Mode), b.settings().Protection, d.logf)
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	b.close(ctx)
	if d.stopNetwatch != nil {
		d.stopNetwatch()
	}
	// No subscription flight may save once the store is closed.
	stopSvc()
	<-svcDone
	gs.Close()
	b.devToolsExit()
	stopPump()
	<-pumpDone
	// The helper's blocks outlive us (D4); only the connection ends.
	if sys.helper != nil {
		sys.helper.Close()
	}
	if err := writeState(b.stateFile, ""); err != nil {
		d.logf("devtools: cannot empty the state file")
	}
	d.logReverts("exit", sys.journal.RevertAll(sys.reverters()))
	srv.Stop()
	b.fan.close()
}

func (d *daemon) machineID() string {
	if d.opts.hooks.machineID != "" {
		return d.opts.hooks.machineID
	}
	id, err := hwid.MachineID()
	if err != nil {
		d.logf("hwid: the machine id is unavailable")
		return ""
	}
	return id
}

// logReverts logs each result with its kind, a target label without paths
// or names, its outcome and an error code.
func (d *daemon) logReverts(when string, rs []journal.RevertResult) {
	for _, r := range rs {
		d.logf("%s revert: %s %s: %s%s", when, r.Kind, targetLabel(r.Entry), r.Outcome, revertCode(r.Err))
	}
}

func targetLabel(e journal.Entry) string {
	name, _, _ := strings.Cut(e.Target, ":")
	if e.Kind == sysproxy.Kind || e.Kind == devtools.Kind {
		return name // "lan", "ras", or a dev-tool name
	}
	return "-"
}

func revertCode(err error) string {
	var de *devtools.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &de):
		return " (" + de.Code + ")"
	case errors.Is(err, journal.ErrNoReverter):
		return " (no_reverter)"
	case errors.Is(err, journal.ErrBlockedByNewer):
		return " (blocked_by_newer)"
	case errors.Is(err, journal.ErrChangedByOther):
		return " (changed_by_other)"
	default:
		return " (error)"
	}
}

func devCode(err error) string {
	var de *devtools.Error
	if errors.As(err, &de) {
		return de.Code
	}
	return "error"
}

func storeCode(err error) string {
	for _, c := range []struct {
		err  error
		code string
	}{{store.ErrKey, "key"}, {store.ErrWrongKey, "wrong_key"}, {store.ErrCorrupt, "corrupt"},
		{store.ErrFormat, "format"}, {store.ErrVersion, "version"}} {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return "io"
}

// system is the journal and the system-changing managers of one mode.
type system struct {
	journal *journal.Journal
	proxy   *sysproxy.Manager
	dev     *devtools.Manager
	// procs freezes, resumes and closes processes: freeze.Control live,
	// the safe-mode Recorder otherwise.
	procs sysapi.ProcessControl
	// net blocks apps' network through the privileged helper: the helper
	// client live (helper is the same value), the safe-mode Recorder
	// otherwise. The protection manager blocks through it (Deps.Blocker);
	// the daemon owns its life and publishes its status.
	net    sysapi.NetBlocker
	helper *client.Client // nil in safe mode and with a hook
}

// openSystem opens the journal of the mode (R16: Journal/safe or
// Journal/live) and the managers over the mode's system proxy and file
// system: the live ones, or in safe mode recorders writing to
// Logs/safe-mode.jsonl.
func openSystem(o Options) (*system, error) {
	if err := liveGate(o); err != nil {
		return nil, err
	}
	var (
		sp    sysapi.SystemProxy
		fsys  devtools.FS
		procs sysapi.ProcessControl
		nb    sysapi.NetBlocker
		h     *client.Client
	)
	if o.Mode == safemode.Live {
		p, err := liveSystemProxy()
		if err != nil {
			return nil, err
		}
		sp, fsys, procs = p, devtools.OSFS(), freeze.Control{}
		h = client.New(client.Options{})
		nb = h
	} else {
		// It rotates like zatvord.log (R44); the supervisor writes it too.
		w := rotlog.New(filepath.Join(o.Dirs.Logs, SafeModeLog), rotlog.Max)
		if _, err := w.Write(nil); err != nil {
			return nil, fmt.Errorf("daemon: open the safe-mode log: %w", err)
		}
		rec := sysapi.NewRecorder(w)
		sp, fsys, procs, nb = rec, devtools.NewRecorder(w), rec, rec
	}
	if o.hooks != nil && o.hooks.sysProxy != nil {
		sp = o.hooks.sysProxy
	}
	if o.hooks != nil && o.hooks.procs != nil {
		procs = o.hooks.procs
	}
	if o.hooks != nil && o.hooks.netBlocker != nil {
		nb, h = o.hooks.netBlocker, nil
	}
	j, err := journal.Open(filepath.Join(o.Dirs.Journal, o.Mode.String()))
	if err != nil {
		return nil, fmt.Errorf("daemon: open the journal: %w", err)
	}
	return &system{journal: j, proxy: sysproxy.New(sp, j), dev: devtools.New(devToolRoots(o), j, fsys), procs: procs, net: nb, helper: h}, nil
}

func (s *system) reverters() map[string]journal.Reverter {
	return map[string]journal.Reverter{sysproxy.Kind: s.proxy.Reverter(), devtools.Kind: s.dev.Reverter()}
}

// RevertSet is what the supervisor needs to revert in the daemon's place.
type RevertSet struct {
	// Journal is the journal of the mode (R16), with the daemon's
	// Reverters.
	Journal   *journal.Journal
	Reverters map[string]journal.Reverter
	// Cleanup runs after the revert: it empties the dev-tool state file,
	// so no shell or wrapper routes to the dead daemon's port (R23).
	Cleanup func() error
	// Procs, FreezeJournal, GiveUpMarker and KeepFrozen are what a
	// give-up needs to settle the processes the daemon left frozen: the
	// mode's process control, the mode's freeze journal, the marker the
	// UI shows and the user's "keep frozen" setting.
	Procs         sysapi.ProcessControl
	FreezeJournal string
	GiveUpMarker  string
	KeepFrozen    func() bool
}

// FreezeJournal is the freeze journal of the mode in the data directory:
// freezes.json live, safe-freezes.json in safe mode, so processes only
// recorded as frozen in safe mode are never adopted or closed by a live
// run (the R16 split of the change journal).
func FreezeJournal(dirs appdir.Dirs, mode safemode.Mode) string {
	if mode == safemode.Live {
		return filepath.Join(dirs.Data, freezer.JournalFile)
	}
	return filepath.Join(dirs.Data, "safe-"+freezer.JournalFile)
}

// GiveUpMarker is the give-up marker of the mode in the data directory:
// giveup.json live, safe-giveup.json in safe mode, split like the freeze
// journal so a live UI never shows processes safe mode only recorded.
func GiveUpMarker(dirs appdir.Dirs, mode safemode.Mode) string {
	if mode == safemode.Live {
		return filepath.Join(dirs.Data, freezer.GiveUpFile)
	}
	return filepath.Join(dirs.Data, "safe-"+freezer.GiveUpFile)
}

// keepFrozen reads the "keep frozen" setting for a give-up. A damaged file
// means the defaults, as for the daemon; a file that cannot be read at all
// (or is of a newer version) keeps the apps frozen, the choice that
// destroys nothing.
func keepFrozen(path string) bool {
	st, err := settings.Load(path)
	switch {
	case errors.Is(err, settings.ErrCorrupt):
		return settings.Defaults().Protection.KeepFrozen
	case err != nil:
		return true
	}
	return st.Protection.KeepFrozen
}

// Reverters opens the journal of opts.Mode and returns it with the
// reverters and the cleanup the daemon uses, for the supervisor's revert.
func Reverters(opts Options) (*RevertSet, error) {
	opts.defaults()
	sys, err := openSystem(opts)
	if err != nil {
		return nil, err
	}
	stateFile := filepath.Join(opts.Dirs.Run, StateFileName)
	settingsPath := filepath.Join(opts.Dirs.Data, SettingsFile)
	return &RevertSet{
		Journal: sys.journal, Reverters: sys.reverters(),
		Cleanup:       func() error { return writeState(stateFile, "") },
		Procs:         sys.procs,
		FreezeJournal: FreezeJournal(opts.Dirs, opts.Mode),
		GiveUpMarker:  GiveUpMarker(opts.Dirs, opts.Mode),
		KeepFrozen:    func() bool { return keepFrozen(settingsPath) },
	}, nil
}

func devToolRoots(o Options) devtools.Roots {
	var r devRoots
	if o.hooks != nil && o.hooks.roots != nil {
		r = *o.hooks.roots
	} else {
		env := o.Env
		if env == nil {
			env = os.Getenv
		}
		r = defaultDevRoots(env)
	}
	return devtools.Roots{Home: r.Home, Documents: r.Documents, AppData: r.AppData,
		StateFile: filepath.Join(o.Dirs.Run, StateFileName), BinDir: filepath.Join(o.Dirs.Data, BinDir)}
}

// openStore opens the profile store of the mode (R43) with its key.
func openStore(o Options, logf func(string, ...any)) (*store.Store, error) {
	kp, err := keyProvider(o.Mode, o.Dirs, logf)
	if err != nil {
		return nil, fmt.Errorf("daemon: store key: %w", err)
	}
	dir := filepath.Join(o.Dirs.Data, StoreDir, o.Mode.String())
	if o.hooks != nil && o.hooks.storeOpened != nil {
		o.hooks.storeOpened(dir, keyPath(o.Mode, o.Dirs))
	}
	s, err := store.Open(dir, kp)
	if err != nil {
		return nil, fmt.Errorf("daemon: open the store: %w", err)
	}
	return s, nil
}

// keyPath is the key file of the mode's store: the key itself (FileKey) or
// DPAPI-sealed; for the live store on Windows only the source of the R17
// move.
func keyPath(mode safemode.Mode, dirs appdir.Dirs) string {
	return filepath.Join(dirs.Data, StoreDir, mode.String()+".key")
}

// credTarget names the Credential Manager key of one data directory, so two
// data directories (tests, a portable copy) never share or migrate into the
// same credential.
func credTarget(dirs appdir.Dirs) string {
	return "store-" + shortHash(strings.ToLower(filepath.Clean(dirs.Data)))
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// writeAtomic replaces path with data: a temp file in the same directory,
// fsynced, renamed over path.
func writeAtomic(path string, data []byte) error {
	// Replace, not Write: an empty state value over a non-empty file is legal.
	return atomicfile.Replace(path, data, atomicfile.Options{})
}

// RunsFileFor is the file of live "zatvor run" groups for a mode: separate
// per mode like the freeze journal, so safe mode never restores live runs.
func RunsFileFor(dirs appdir.Dirs, mode safemode.Mode) string {
	if mode == safemode.Live {
		return filepath.Join(dirs.Data, protect.RunsFile)
	}
	return filepath.Join(dirs.Data, "safe-"+protect.RunsFile)
}
