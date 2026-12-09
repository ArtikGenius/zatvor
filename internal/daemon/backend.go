package daemon

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	mrand "math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/devtools"
	"github.com/ArtikGenius/zatvor/internal/diag"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/gen"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/ArtikGenius/zatvor/internal/ojson"
	"github.com/ArtikGenius/zatvor/internal/ports"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/safemode"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/store"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
	"github.com/ArtikGenius/zatvor/internal/subsvc"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

// errStopping: an operation arrived after the daemon began to shut down;
// nothing reached the services.
var errStopping = &api.Error{Code: api.CodeShuttingDown, Message: "the daemon is shutting down"}

// stateRetry is how soon a failed dev-tool state-file write is tried again.
const stateRetry = time.Second

// logLevels are the Xray log levels gen.Build accepts.
var logLevels = map[string]bool{"debug": true, "info": true, "warning": true, "error": true, "none": true}

// backend is the api.Backend over the daemon's services. It is the single
// reader of the engine's and subsvc's event channels (pump) and fans them
// out to the API's subscribers.
type backend struct {
	logf         func(string, ...any)
	settingsPath string
	stateFile    string
	eng          *engine.Engine
	svc          *subsvc.Service
	store        *guardedStore // read by Diag only: the redaction needs the full URLs
	dev          *devtools.Manager
	fan          *fanout
	hist         *history.Log     // nil when it could not be opened (every method then does nothing)
	prot         *protect.Manager // nil when protection is unavailable (the freeze journal cannot be read)
	notifier     history.Notifier
	// netwatch is the state of the network and power watch (diag).
	netwatch    func() string
	onShow      func()
	onQuit      func() // asks Run to shut down
	xrayPath    string // the Xray binary of the latency tests
	geoDir      string // the asset directory of the latency tests
	latency     func(ctx context.Context, xrayPath, assetDir string, outbounds []*ojson.Object, url string, timeout time.Duration) []xrayrun.LatencyResult
	latBusy     atomic.Bool // a latency test is running
	xrayVerOnce sync.Once
	xrayVer     string // read on the first Info call; empty when unknown
	clock       xrayrun.Clock
	putState    func(path, v string) error // writeState; tests inject failures
	version     string                     // zatvord's version, for the diagnostics
	journal     *journal.Journal           // the mode's journal, for the diagnostics
	logPath     string                     // the daemon log, for the diagnostics
	// safe: the daemon runs in safe mode, so the freezer only records;
	// its frozen/resumed/closed events are marked Safe in the history.
	safe bool
	// net is the helper client (live) or the Recorder (safe mode).
	net sysapi.NetBlocker

	setMu sync.Mutex // guards st and the settings file
	st    settings.Settings

	pickMu sync.Mutex
	rnd    *mrand.Rand

	devMu   sync.Mutex // serializes dev-tool changes
	devOn   atomic.Bool
	devPort int // the port the dev tools were last enabled with

	// gate: operations hold it shared; shutdown takes it exclusively to
	// set closing, after cancelling ops.
	gate    sync.RWMutex
	closing bool
	ops     context.Context
	stopOps context.CancelFunc
}

func newBackend(d *daemon, settingsPath string, st settings.Settings, stateFile string, sys *system, gs *guardedStore) *backend {
	var seed [8]byte
	_, _ = rand.Read(seed[:])
	ops, stop := context.WithCancel(context.Background())
	put := writeState
	latency := xrayrun.Latency
	if d.opts.hooks.latency != nil {
		latency = d.opts.hooks.latency
	}
	if d.opts.hooks.writeState != nil {
		put = d.opts.hooks.writeState
	}
	return &backend{
		clock: d.opts.Clock, putState: put,
		logf: d.logf, settingsPath: settingsPath, stateFile: stateFile, dev: sys.dev,
		version: d.opts.Version, journal: sys.journal, logPath: filepath.Join(d.opts.Dirs.Logs, LogFile), store: gs,
		fan: newFanout(), onShow: d.opts.hooks.onShow, onQuit: d.requestQuit, st: st, netwatch: d.netwatchState,
		xrayPath: d.opts.XrayPath, geoDir: d.opts.BundledGeo, latency: latency,
		rnd: mrand.New(mrand.NewSource(int64(binary.LittleEndian.Uint64(seed[:])))),
		ops: ops, stopOps: stop, safe: d.opts.Mode != safemode.Live, net: sys.net,
	}
}

var _ api.Backend = (*backend)(nil)

// ---- settings ----

func (b *backend) settings() settings.Settings {
	b.setMu.Lock()
	defer b.setMu.Unlock()
	return b.st
}

func (b *backend) saveSettings(edit func(*settings.Settings)) error {
	b.setMu.Lock()
	defer b.setMu.Unlock()
	next := b.st
	edit(&next)
	if reflect.DeepEqual(next, b.st) {
		return nil
	}
	if err := settings.Save(b.settingsPath, next); err != nil {
		return err
	}
	b.st = next
	return nil
}

func (b *backend) pick(prev gen.Ports) (gen.Ports, bool, error) {
	b.pickMu.Lock()
	defer b.pickMu.Unlock()
	return ports.Pick(prev, ports.LoopbackProber, b.rnd)
}

// ensurePorts picks the ports a fresh install has none of yet, so the
// dev-tool port is known before the first connect.
func (b *backend) ensurePorts() {
	p := b.settings().Ports
	if p.Mixed != 0 && p.Probe != 0 && p.DevTools != 0 && p.API != 0 {
		return
	}
	np, _, err := b.pick(p)
	if err != nil {
		b.logf("ports: no free loopback ports")
		return
	}
	if err := b.savePorts(np); err != nil {
		b.logf("settings: cannot save the ports")
	}
}

// enginePorts re-validates the persisted ports at each connect, so ports
// changed through the API take effect on the next connect.
func (b *backend) enginePorts(prev gen.Ports) (gen.Ports, bool, error) {
	np, changed, err := b.pick(b.settings().Ports)
	return np, changed || np != prev, err
}

func (b *backend) savePorts(p gen.Ports) error {
	return b.saveSettings(func(s *settings.Settings) { s.Ports = p })
}

// buildOptions always builds the dev-tools inbound (R56, loopback only),
// so turning dev tools on while connected works at once: the state file
// and the tool settings then name a port Xray already serves. The
// AI-domain rule for the other inbounds follows the setting (R56b), so a
// change of it applies to browser traffic at the next connect.
func (b *backend) buildOptions() engine.BuildOptions {
	s := b.settings()
	return engine.BuildOptions{DevTools: s.DevTools || b.devOn.Load(), DevToolsInbound: true, LogLevel: s.LogLevel}
}

// ---- the operation gate ----

// enter starts an operation: it fails once the daemon is stopping, and the
// returned ctx is also cancelled when shutdown begins.
func (b *backend) enter(ctx context.Context) (context.Context, func(), error) {
	b.gate.RLock()
	if b.closing {
		b.gate.RUnlock()
		return ctx, func() {}, errStopping
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(b.ops, cancel)
	return ctx, func() { stop(); cancel(); b.gate.RUnlock() }, nil
}

// close ends every operation and the connection: running operations are
// cancelled, the engine disconnects, and once no operation is left a
// second Disconnect tears down whatever one of them still started.
func (b *backend) close(ctx context.Context) {
	b.stopOps()
	if err := b.eng.Disconnect(ctx); err != nil {
		b.logf("engine: disconnect on exit: %s", engineCode(err))
	}
	b.gate.Lock()
	b.closing = true
	b.gate.Unlock()
	if b.eng.State().Phase != engine.Disconnected {
		if err := b.eng.Disconnect(ctx); err != nil {
			b.logf("engine: disconnect on exit: %s", engineCode(err))
		}
	}
}

func engineCode(err error) string {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return ee.Code
	}
	return "error"
}

// ---- api.Backend ----

func (b *backend) Status() engine.State { return b.eng.State() }

func (b *backend) Subscribe(ctx context.Context) <-chan api.Event { return b.fan.subscribe(ctx) }

func (b *backend) Profiles() []profile.Profile {
	var out []profile.Profile
	for _, sub := range b.svc.List() {
		out = append(out, sub.Profiles...)
	}
	return out
}

func (b *backend) Connect(ctx context.Context, profileID string) error {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return err
	}
	var p *profile.Profile
	for _, cand := range b.Profiles() {
		if cand.ID == profileID {
			p = &cand
			break
		}
	}
	if p == nil {
		return &api.Error{Code: api.CodeNotFound, Message: "no such profile"}
	}
	if err := b.eng.Connect(ctx, *p); err != nil {
		return err
	}
	if err := b.saveSettings(func(s *settings.Settings) { s.ActiveProfile = profileID }); err != nil {
		b.logf("settings: cannot save the active profile")
	}
	return nil
}

func (b *backend) Disconnect(ctx context.Context) error {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return err
	}
	return b.eng.Disconnect(ctx)
}

func (b *backend) ResolveConflict(ctx context.Context, force bool) error {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return err
	}
	return b.eng.ResolveConflict(ctx, force)
}

func (b *backend) Subscriptions() []profile.Subscription { return b.svc.List() }

func (b *backend) AddSubscription(ctx context.Context, rawURL, ua string) (profile.Subscription, profile.Diff, error) {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return profile.Subscription{}, profile.Diff{}, err
	}
	return b.svc.Add(ctx, rawURL, ua)
}

func (b *backend) ImportText(ctx context.Context, text string, o subsvc.ImportOptions) (subsvc.ImportResult, error) {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return subsvc.ImportResult{}, err
	}
	return b.svc.Import(ctx, text, o)
}

func (b *backend) UpdateSubscription(ctx context.Context, id string) (profile.Diff, error) {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return profile.Diff{}, err
	}
	return b.svc.Update(ctx, id, subsvc.User)
}

func (b *backend) EditSubscription(id string, e subsvc.EditRequest) (profile.Subscription, error) {
	_, done, err := b.enter(context.Background())
	defer done()
	if err != nil {
		return profile.Subscription{}, err
	}
	return b.svc.Edit(id, e)
}

func (b *backend) RemoveSubscription(id string) error {
	_, done, err := b.enter(context.Background())
	defer done()
	if err != nil {
		return err
	}
	return b.svc.Remove(id)
}

func (b *backend) Settings() settings.Settings { return b.settings() }

func badRequest(format string, args ...any) error {
	return &api.Error{Code: api.CodeBadRequest, Message: fmt.Sprintf(format, args...)}
}

// PutSettings replaces the whole settings document after validating it. A
// zero port (Xray's or the local API's) keeps the current one. Changed
// ports take effect on the next connect; DevTools takes effect through
// SetDevTools or at the next start.
func (b *backend) PutSettings(s settings.Settings) (settings.Settings, error) {
	_, done, err := b.enter(context.Background())
	defer done()
	if err != nil {
		return settings.Settings{}, err
	}
	b.setMu.Lock()
	defer b.setMu.Unlock()
	cur := b.st
	if s.Version != settings.CurrentVersion {
		return settings.Settings{}, badRequest("version must be %d", settings.CurrentVersion)
	}
	keep := func(p *int, c int) {
		if *p == 0 {
			*p = c
		}
	}
	keep(&s.Ports.Mixed, cur.Ports.Mixed)
	keep(&s.Ports.Probe, cur.Ports.Probe)
	keep(&s.Ports.DevTools, cur.Ports.DevTools)
	keep(&s.Ports.API, cur.Ports.API)
	keep(&s.LocalAPIPort, cur.LocalAPIPort)
	xray := []int{s.Ports.Mixed, s.Ports.Probe, s.Ports.DevTools, s.Ports.API}
	seen := map[int]bool{}
	for _, p := range xray {
		if p < 1 || p > 65535 {
			return settings.Settings{}, badRequest("ports must be between 1 and 65535")
		}
		if seen[p] {
			return settings.Settings{}, badRequest("ports must be distinct")
		}
		seen[p] = true
	}
	if s.LocalAPIPort != 0 && (s.LocalAPIPort < 1 || s.LocalAPIPort > 65535 || seen[s.LocalAPIPort]) {
		return settings.Settings{}, badRequest("localApiPort must be a port none of Xray's ports uses")
	}
	if s.UI.Theme == "" {
		s.UI.Theme = "system"
	}
	if s.UI.Theme != "system" && s.UI.Theme != "light" && s.UI.Theme != "dark" {
		return settings.Settings{}, badRequest("ui.theme must be one of system, light, dark")
	}
	if s.UI.Lang != "" && s.UI.Lang != "ru" && s.UI.Lang != "en" {
		return settings.Settings{}, badRequest("ui.lang must be empty, ru or en")
	}
	if s.LogLevel != "" && !logLevels[s.LogLevel] {
		return settings.Settings{}, badRequest("logLevel must be one of debug, info, warning, error, none")
	}
	// Protection changes only through PUT /v1/protection, which validates
	// and applies them (and keeps the undo step); here it stays as it is.
	s.Protection = cur.Protection
	if err := settings.Save(b.settingsPath, s); err != nil {
		return settings.Settings{}, err
	}
	b.st = s
	return s, nil
}

// DevTools reads the state only: Status inspects the files and the journal
// and writes nothing.
func (b *backend) DevTools() (bool, []devtools.Target) {
	return b.devOn.Load(), b.dev.Status()
}

func (b *backend) SetDevTools(on bool) ([]devtools.Target, error) {
	_, done, err := b.enter(context.Background())
	defer done()
	if err != nil {
		return nil, err
	}
	return b.setDevTools(on)
}

// setDevTools turns dev-tool routing on or off and saves the choice. On, it
// uses the connected dev-tool port, else the persisted one.
func (b *backend) setDevTools(on bool) ([]devtools.Target, error) {
	b.devMu.Lock()
	defer b.devMu.Unlock()
	var err error
	if on {
		port := b.settings().Ports.DevTools
		if st := b.eng.State(); st.Phase == engine.Connected && st.Ports.DevTools != 0 {
			port = st.Ports.DevTools
		}
		err = b.dev.Enable(port)
		b.devOn.Store(true)
		b.devPort = port
	} else {
		err = b.dev.Disable()
		b.devOn.Store(false)
		b.devPort = 0
	}
	if serr := b.saveSettings(func(s *settings.Settings) { s.DevTools = on }); serr != nil {
		b.logf("settings: cannot save the dev-tool setting")
		if err == nil {
			err = serr
		}
	}
	return b.dev.Status(), err
}

// followDevPort enables the dev tools again when a connect re-picked the
// dev-tool port: the settings keys name the port itself.
func (b *backend) followDevPort(port int) {
	b.devMu.Lock()
	defer b.devMu.Unlock()
	if !b.devOn.Load() || b.devPort == port {
		return
	}
	if err := b.dev.Enable(port); err != nil {
		b.logf("devtools: follow the new port: %s", devCode(err))
	}
	b.devPort = port
}

// devToolsExit turns the dev tools off when they were on in this process
// but the setting is off (on for this session only). With the setting on,
// the files are reverted by the exit RevertAll and enabled again at the
// next start; the wrappers stay.
func (b *backend) devToolsExit() {
	b.devMu.Lock()
	defer b.devMu.Unlock()
	if !b.devOn.Load() || b.settings().DevTools {
		return
	}
	if err := b.dev.Disable(); err != nil {
		b.logf("devtools: disable on exit: %s", devCode(err))
	}
	b.devOn.Store(false)
}

// Info gives the version, OS and Xray version, and the User-Agent presets built
// with the same version and OS the subscription fetches use.
func (b *backend) Info() api.Info {
	b.xrayVerOnce.Do(func() { b.xrayVer = readXrayVersion(b.xrayPath) })
	happOS := runtime.GOOS
	if happOS == "darwin" {
		happOS = "macos"
	}
	return api.Info{
		Version: b.version, OS: runtime.GOOS, XrayVersion: b.xrayVer,
		UAPresets: api.UAPresets{
			Zatvor:         subfetch.DefaultUA(b.version, runtime.GOOS),
			HappCompatible: subfetch.HappCompatibleUA(b.version, runtime.GOOS),
			Happ:           subfetch.HappUA(subfetch.HappPinnedVersion, happOS),
		},
	}
}

// readXrayVersion runs "xray version" and returns the number from its first
// line ("Xray 26.11.9 (...)"); empty on any failure.
func readXrayVersion(path string) string {
	if path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	if f := strings.Fields(line); len(f) >= 2 && strings.EqualFold(f[0], "xray") {
		return strings.TrimPrefix(f[1], "v")
	}
	return ""
}

func (b *backend) Show() {
	b.logf("a request to show the window")
	b.fan.publish(api.ShowEvent())
	if b.onShow != nil {
		b.onShow()
	}
}

// Quit asks Run to shut down: the usual exit path disconnects, reverts the
// journal and stops the API, and Run returns nil.
func (b *backend) Quit() { b.onQuit() }

// Check runs a fresh tunnel check through the connected tunnel; in the
// protection-only mode, where another client holds the tunnel, it checks
// the address on the system path instead (protect.CheckAddress).
func (b *backend) Check(ctx context.Context) (engine.CheckResult, error) {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return engine.CheckResult{}, err
	}
	if b.prot != nil {
		if res, ok := b.prot.CheckAddress(ctx); ok {
			return res, nil
		}
	}
	return b.eng.Recheck(ctx)
}

// Diag writes the diagnostics zip: versions, settings, the mode's journal,
// the end of the daemon log, the last Xray output, the state and the
// subscription hosts, with every secret value of the stored subscriptions
// redacted (diag.Bundle).
func (b *backend) Diag(ctx context.Context, w io.Writer) error {
	_, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return err
	}
	jb, err := b.journal.Bytes()
	if err != nil {
		b.logf("diag: cannot read the journal")
	}
	// svc.List reduces URLs to their host; the redaction needs them whole.
	// An unreadable store holds no secret this process knows, so the
	// bundle is still made, without subscriptions.
	subs, err := b.store.Load()
	if err != nil {
		b.logf("diag: cannot read the profile store (%s)", storeCode(err))
	}
	return diag.Bundle(w, diag.Sources{
		Versions:      diag.CurrentVersions(b.version),
		Settings:      b.settings(),
		Journal:       jb,
		DaemonLog:     readLog(b.logPath),
		XrayOutput:    b.eng.XrayOutput(),
		State:         b.eng.State(),
		Subscriptions: subs,
		History:       b.hist.Last(diag.HistoryEvents),
		Netwatch:      b.netwatchState(),
		Now:           b.clock.Now(),
	})
}

func (b *backend) netwatchState() string {
	if b.netwatch == nil {
		return ""
	}
	return b.netwatch()
}

// readLog is the daemon log with its rotated part (R44) before it; a
// missing part is left out.
func readLog(path string) []byte {
	var out []byte
	for _, p := range []string{path + ".1", path} {
		if b, err := os.ReadFile(p); err == nil {
			out = append(out, b...)
			if len(b) > 0 && b[len(b)-1] != '\n' {
				out = append(out, '\n')
			}
		}
	}
	return out
}

// updateOnStart sends one direct (or tunnel, when up) request per
// subscription, never retried (UpdateOnStart, off by default).
func (b *backend) updateOnStart(ctx context.Context) {
	for _, sub := range b.svc.List() {
		if ctx.Err() != nil {
			return
		}
		if sub.Manual {
			continue
		}
		if _, err := b.svc.Update(ctx, sub.ID, subsvc.Start); err != nil {
			var se *subsvc.Error
			code := "error"
			if errors.As(err, &se) {
				code = se.Code
			}
			b.logf("subscriptions: start update failed (%s)", code)
		}
	}
}

// ---- the helper ----

// NetBlocker is the privileged helper's client, for the protection manager
// (the Recorder in safe mode).
func (b *backend) NetBlocker() sysapi.NetBlocker { return b.net }

func (b *backend) Helper() sysapi.HelperStatus {
	if b.net == nil {
		return sysapi.HelperStatus{State: sysapi.StatusAbsent}
	}
	return b.net.Status()
}

// pumpHelper fans the helper's status changes out to the event streams.
func (b *backend) pumpHelper(ctx context.Context, ch <-chan sysapi.HelperStatus) {
	for {
		select {
		case <-ctx.Done():
			return
		case st := <-ch:
			b.fan.publish(api.HelperEvent(st))
		}
	}
}

// ---- protection ----

var errNoProtection = &api.Error{Code: api.CodeInternal, Message: "protection is unavailable: the freeze journal cannot be read"}

func (b *backend) Protection() protect.View {
	if b.prot == nil {
		p := b.settings().Protection
		return protect.View{Enabled: p.Enabled, Mode: p.Mode, Groups: []protect.GroupView{}, Warnings: []string{"unavailable"}}
	}
	return b.prot.View()
}

func (b *backend) PutProtection(p settings.Protection) (protect.View, error) {
	if b.prot == nil {
		return protect.View{}, errNoProtection
	}
	if err := b.prot.Configure(p); err != nil {
		return protect.View{}, err
	}
	return b.prot.View(), nil
}

func (b *backend) protOp(f func(m *protect.Manager) error) error {
	if b.prot == nil {
		return errNoProtection
	}
	return f(b.prot)
}

func (b *backend) PauseProtection(d time.Duration) error {
	return b.protOp(func(m *protect.Manager) error { return m.Pause(d) })
}

func (b *backend) ResumeProtection() error {
	return b.protOp(func(m *protect.Manager) error { m.Resume(); return nil })
}

func (b *backend) UndoProtection() error { return b.protOp((*protect.Manager).Undo) }

func (b *backend) CloseProtection(group string) error {
	return b.protOp(func(m *protect.Manager) error { return m.CloseNow(group) })
}

func (b *backend) KeepProtection(group string) error {
	return b.protOp(func(m *protect.Manager) error { return m.Keep(group) })
}

func (b *backend) RunCheck(group string) protect.RunDecision {
	if b.prot == nil {
		return protect.RunDecision{Reason: "protection_off", Message: "app protection is unavailable"}
	}
	return b.prot.RunCheck(group)
}

func (b *backend) StartRun(spec protect.RunSpec) (protect.RunHandle, error) {
	if b.prot == nil {
		return protect.RunHandle{}, errNoProtection
	}
	return b.prot.StartRun(spec)
}

func (b *backend) RunStatus(id string) (protect.RunStatus, error) {
	if b.prot == nil {
		return protect.RunStatus{}, errNoProtection
	}
	return b.prot.RunStatus(id)
}

func (b *backend) Apps() []protect.AppInfo {
	if b.prot == nil {
		return nil
	}
	return b.prot.Apps()
}

func (b *backend) Networks() protect.Networks {
	if b.prot == nil {
		return protect.Networks{}
	}
	return b.prot.Networks()
}

// failover is the engine's Deps.Failover (D7): the manager picks the
// profile by its last confirmed exit country; it is looked up here.
func (b *backend) failover() (profile.Profile, bool) {
	if b.prot == nil {
		return profile.Profile{}, false
	}
	id, ok := b.prot.NextProfile(b.eng.State().Profile)
	if !ok {
		return profile.Profile{}, false
	}
	for _, p := range b.Profiles() {
		if p.ID == id && !p.Disabled {
			return p, true
		}
	}
	return profile.Profile{}, false
}

// ---- events ----

// pump is the single reader of the engine's and subsvc's events. It fans
// them out, reports new warnings, and keeps the dev-tool state file (R23):
// the proxy URL while connected, empty in every other phase. A failed
// write is tried again every stateRetry until it succeeds, so the file
// never keeps a stale URL until the next engine event.
func (b *backend) pump(ctx context.Context) {
	states, subs := b.eng.Events(), b.svc.Events()
	last, want := "", "" // the state file was emptied at start
	var retry <-chan time.Time
	write := func() {
		if want == last {
			retry = nil
			return
		}
		if err := b.putState(b.stateFile, want); err != nil {
			if retry == nil {
				b.logf("devtools: cannot write the state file; retrying")
			}
			retry = b.clock.After(stateRetry)
			return
		}
		last, retry = want, nil
	}
	seen := map[string]bool{}
	var tun tunnelTracker
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry:
			retry = nil
			write()
		case e := <-subs:
			b.fan.publish(api.SubscriptionEvent(e))
		case s := <-states:
			if b.prot != nil {
				b.prot.EngineChanged() // a tunnel loss freezes with the event (spec §7)
			}
			b.fan.publish(api.StateEvent(s))
			for _, e := range tun.observe(s, b.clock.Now()) {
				b.record(e)
			}
			cur := map[string]bool{}
			for _, w := range s.Warnings {
				cur[w.Code] = true
				if !seen[w.Code] {
					b.fan.publish(api.WarningEvent(w))
				}
			}
			seen = cur
			want = ""
			if s.Phase == engine.Connected && s.Ports.DevTools != 0 {
				want = "http://127.0.0.1:" + strconv.Itoa(s.Ports.DevTools)
				b.followDevPort(s.Ports.DevTools)
			}
			if retry == nil {
				write()
			}
		}
	}
}

// writeState writes the dev-tool state file. A shell reading it at that
// moment can make the rename fail on Windows (a sharing violation), so it
// tries a few times.
func writeState(path, v string) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = writeAtomic(path, []byte(v)); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

// fanoutBuffer is each subscriber's queue; a subscriber that falls this far
// behind is closed.
const fanoutBuffer = 64

// fanout delivers events to every subscriber without ever blocking.
type fanout struct {
	mu     sync.Mutex
	next   int
	subs   map[int]chan api.Event
	closed bool
	// wake gets a signal (never blocking) whenever the subscriber count
	// changes; the traffic sampler sleeps on it while nobody listens.
	wake chan struct{}
}

func newFanout() *fanout {
	return &fanout{subs: map[int]chan api.Event{}, wake: make(chan struct{}, 1)}
}

// count is the number of subscribers.
func (f *fanout) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs)
}

// changed is called with mu held.
func (f *fanout) changed() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *fanout) subscribe(ctx context.Context) <-chan api.Event {
	ch := make(chan api.Event, fanoutBuffer)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		close(ch)
		return ch
	}
	id := f.next
	f.next++
	f.subs[id] = ch
	f.changed()
	context.AfterFunc(ctx, func() { f.drop(id) })
	return ch
}

func (f *fanout) drop(id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ch, ok := f.subs[id]; ok {
		delete(f.subs, id)
		close(ch)
		f.changed()
	}
}

// publish queues e for every subscriber; a full one is closed (it then
// reconnects and gets the current state first).
func (f *fanout) publish(e api.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, ch := range f.subs {
		select {
		case ch <- e:
		default:
			delete(f.subs, id)
			close(ch)
			f.changed()
		}
	}
}

func (f *fanout) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for id, ch := range f.subs {
		delete(f.subs, id)
		close(ch)
	}
	f.changed()
}

// ---- the store guard ----

var errStoreClosed = errors.New("daemon: the profile store is closed")

// guardedStore is the subsvc.Store over the store. After Close, which waits
// for a Load or Save in progress, nothing reads or writes the store, so a
// detached subscription flight can never save during or after shutdown.
type guardedStore struct {
	mu     sync.RWMutex
	s      *store.Store
	closed bool
}

func (g *guardedStore) Load() ([]profile.Subscription, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.closed {
		return nil, errStoreClosed
	}
	return g.s.Load()
}

func (g *guardedStore) Save(subs []profile.Subscription) error {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.closed {
		return errStoreClosed
	}
	return g.s.Save(subs)
}

func (g *guardedStore) Close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}
