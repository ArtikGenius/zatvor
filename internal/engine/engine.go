// Package engine connects a profile through the system proxy: it builds and
// validates the Xray config, runs Xray, checks the tunnel and only then
// points the system proxy at our inbound. It implements the fail policy of
// spec §7.7: when the tunnel breaks the system proxy is reverted at once
// (fail-open for everything that is not protected) and applied again once
// Xray is healthy.
package engine

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/rand"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"github.com/ArtikGenius/zatvor/internal/gen"
	"github.com/ArtikGenius/zatvor/internal/geo/assets"
	"github.com/ArtikGenius/zatvor/internal/geo/merge"
	"github.com/ArtikGenius/zatvor/internal/happ"
	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/ports"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/sysproxy"
	"github.com/ArtikGenius/zatvor/internal/validate"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

const (
	stopTimeout     = 5 * time.Second
	driftInterval   = 5 * time.Second
	recheckInterval = 10 * time.Second // first re-check after a failed recovery
	recheckMax      = 5 * time.Minute  // the re-check backoff doubles up to this
	switchRetry     = time.Second      // an interrupted geo switch runs again
	// healthInterval is the tunnel check period while Connected (60 s, our
	// modes).
	healthInterval = 60 * time.Second
	// failoverAfter is how long the engine stays Degraded before it asks
	// Deps.Failover, and the period it asks again.
	failoverAfter = 30 * time.Second
	// maxStale is how often a check is run again because the network
	// generation changed under it.
	maxStale = 3
)

// Runner supervises one Xray process; *xrayrun.Runner implements it. After
// a GaveUp event the engine calls Stop.
type Runner interface {
	Start(ctx context.Context, cfg []byte, ready xrayrun.ReadyCheck) error
	Stop(timeout time.Duration) error
	Events() <-chan xrayrun.Event
}

// ProxyManager is the part of *sysproxy.Manager the engine uses.
type ProxyManager interface {
	Apply(ours sysapi.ProxyState, force bool) error
	Revert() error
	LastRevert() []journal.RevertResult
	Drifted() (bool, sysapi.ProxyState, error)
}

// Geo is the part of *assets.Assets the engine uses.
type Geo interface {
	Prepare(cfg []byte, pg *assets.ProfileGeo) (assetDir string, missing []merge.MissingTagError, err error)
	NeedsBootstrap(cfg []byte, pg assets.ProfileGeo) bool
	Fetch(ctx context.Context, pg assets.ProfileGeo, dial subfetch.Dialer) error
}

// Volume is the volume probe (D6): it moves a small amount of data through
// dial (the probe inbound) and returns an error when the tunnel answers but
// does not carry it.
type Volume func(ctx context.Context, dial subfetch.Dialer) error

// Checker runs a tunnel check through dial (the probe inbound).
type Checker func(ctx context.Context, dial subfetch.Dialer) CheckResult

// BuildOptions are the settings that shape the generated config.
type BuildOptions struct {
	DevTools bool // the feature: dev-tools inbound and AI-domain rule
	// DevToolsInbound builds the dev-tools inbound without the AI-domain
	// rule (gen.Input.DevToolsInbound).
	DevToolsInbound bool
	AIDomains       []string
	UserBlocks      []string
	SelectedSites   []string
	LogLevel        string
}

// Deps is everything the engine works with. Assets and Proxy are required;
// every nil func has the production default named on it.
type Deps struct {
	XrayPath string
	Assets   Geo
	Proxy    ProxyManager
	// NewRunner makes the runner of one Xray run with its geo set (default
	// xrayrun.New(XrayPath, assetDir, Clock)).
	NewRunner func(assetDir string) Runner
	// XrayTest validates a config (default validate.XrayTest with XrayPath).
	XrayTest func(ctx context.Context, cfg []byte, assetDir string) error
	// Ports re-validates the ports of the last connect (default ports.Pick
	// with ports.LoopbackProber); the bool reports a change.
	Ports func(prev gen.Ports) (gen.Ports, bool, error)
	// InitialPorts are the persisted ports.
	InitialPorts gen.Ports
	// SavePorts persists re-picked ports (optional).
	SavePorts func(gen.Ports) error
	// Ready waits until Xray serves the inbounds of in (default: a no-auth
	// SOCKS5 handshake on the mixed inbound, then a password one with the
	// probe credentials on the probe inbound, so a foreign listener on a
	// freed port never counts).
	Ready func(in gen.Input) xrayrun.ReadyCheck
	// Clock drives the drift poll and re-check timers (default wall clock).
	Clock xrayrun.Clock
	// Checker is the tunnel check (default TunnelCheck over
	// CheckServices).
	Checker Checker
	// CheckServices are the IP-check URLs (default DefaultCheckServices).
	CheckServices []string
	// CheckServices6 are the IPv6 IP-check URLs; with CheckServices left at
	// its default they default to probe.IPv6Services, otherwise to none
	// (no IPv6 check). Used only by the default Checker.
	CheckServices6 []string
	// Options returns the current build settings (default zero).
	Options func() BuildOptions
	// Safe is reported in State.
	Safe bool
	// Country maps the exit address to its country code (default none; State
	// then has no country). It runs under the engine mutex, so it must be an
	// in-memory lookup that never waits and never reads a file.
	Country func(netip.Addr) string
	// LoadCountry prepares what Country needs (optional). The engine runs it
	// once, in its own goroutine, when the first connect starts; when it
	// returns the state is derived again, so the country appears without
	// anything else changing.
	LoadCountry func()
	// NetEvents delivers network and power events (netwatch). net and wake
	// bump the network generation and re-check the tunnel at once; sleep
	// does nothing here (protection handles it). nil: no events. The engine
	// reads the channel until it is closed.
	NetEvents <-chan netwatch.Event
	// Volume is the volume probe run after every connect and recovery
	// (default DefaultVolume: GET VolumeURL through the probe inbound, read
	// VolumeBytes within VolumeTimeout).
	Volume Volume
	// Failover is asked after 30 s in Degraded (and every 30 s while that
	// lasts) and returns the profile to connect instead. Choosing it (listed
	// profiles, allowed exit country) is the caller's job; ok=false keeps
	// the engine Degraded. nil disables failover (the default, D7).
	Failover func() (next profile.Profile, ok bool)
}

func (d *Deps) defaults() {
	if d.Clock == nil {
		d.Clock = xrayrun.RealClock{}
	}
	if d.NewRunner == nil {
		path, clk := d.XrayPath, d.Clock
		d.NewRunner = func(dir string) Runner { return xrayrun.New(path, dir, clk) }
	}
	if d.XrayTest == nil {
		path := d.XrayPath
		d.XrayTest = func(ctx context.Context, cfg []byte, dir string) error {
			return validate.XrayTest(ctx, path, cfg, dir)
		}
	}
	if d.Ports == nil {
		var seed [8]byte
		_, _ = cryptorand.Read(seed[:])
		rnd := rand.New(rand.NewSource(int64(binary.LittleEndian.Uint64(seed[:]))))
		d.Ports = func(prev gen.Ports) (gen.Ports, bool, error) { return ports.Pick(prev, ports.LoopbackProber, rnd) }
	}
	if d.Ready == nil {
		d.Ready = func(in gen.Input) xrayrun.ReadyCheck {
			mixed := xrayrun.SOCKSReady(loopback(in.Ports.Mixed), "", "")
			probe := xrayrun.SOCKSReady(loopback(in.Ports.Probe), in.ProbeUser, in.ProbePass)
			return func(ctx context.Context) error {
				if err := mixed(ctx); err != nil {
					return err
				}
				return probe(ctx)
			}
		}
	}
	if d.CheckServices == nil {
		d.CheckServices = DefaultCheckServices
		if d.CheckServices6 == nil {
			d.CheckServices6 = slices.Clone(probe.IPv6Services)
		}
	}
	if d.Checker == nil {
		svcs4, svcs6 := d.CheckServices, d.CheckServices6
		d.Checker = func(ctx context.Context, dial subfetch.Dialer) CheckResult {
			return tunnelCheckBoth(ctx, dial, svcs4, svcs6)
		}
	}
	if d.Volume == nil {
		d.Volume = DefaultVolume
	}
	if d.Options == nil {
		d.Options = func() BuildOptions { return BuildOptions{} }
	}
}

// Engine runs one connection at a time. All methods are safe for
// concurrent use; operations are serialized.
type Engine struct {
	d      Deps
	events chan State

	countryOnce sync.Once // the load of the country table

	// opMu serializes operations: Connect, Disconnect, ResolveConflict and
	// the session loop's handlers.
	opMu     sync.Mutex
	ports    gen.Ports        // ports of the last connect
	conflict *profile.Profile // the profile a proxy conflict stopped

	mu      sync.Mutex // guards the fields below; held briefly
	st      State
	sess    *session // written under opMu and mu
	netGen  uint64
	connSeq uint64
	// intent counts the user's commands (Connect, Disconnect). A failover
	// connect carries the value seen when it was decided and is skipped if
	// it changed since.
	intent     uint64
	connCancel context.CancelCauseFunc
	// pendingConnects counts connects registered but not yet holding
	// opMu; while it is non-zero an interrupted work ctx stays cancelled.
	pendingConnects int
	lastRunner      Runner // the runner made last, for XrayOutput

	// beforeOpLock is a test hook run by connect between registering
	// (number seq) and taking opMu.
	beforeOpLock func(seq uint64)
	// afterFailover is a test hook run between a failover decision and its
	// connect.
	afterFailover func()
}

// session is one connected profile. Its fields are guarded by opMu;
// xrayUp and revertPending are also written under mu (ProbeDialer and the
// loop read them).
type session struct {
	ctx    context.Context // the loop's lifetime; cancelled by teardown and Disconnect
	cancel context.CancelFunc
	done   chan struct{} // closed when the loop has ended

	// work bounds the slow steps of one handler. A Connect waiting for
	// opMu cancels it (interruptWork, under mu); lock renews it. It is
	// always a child of ctx.
	work       context.Context
	workCancel context.CancelFunc

	prof      profile.Profile
	in        gen.Input // the profile's own build input (no bootstrap)
	pg        *assets.ProfileGeo
	cfg       []byte               // config running now; also written under mu (Config reads it)
	proxyTags []string             // outbounds that carry tunnel traffic (gen.Report.ProxyOutbounds)
	dir       string               // its geo set
	runner    Runner               // the adopted runner (Start succeeded)
	events    <-chan xrayrun.Event // its events; nil when none is adopted
	bootstrap bool                 // running the bootstrap config
	xrayUp    bool                 // a started Xray is supposed to run
	applied   bool                 // the system proxy is ours
	// revertPending: a revert failed; the re-check timer retries it at the
	// base interval. Also written under mu (the loop reads it to arm).
	revertPending bool
	// netKick asks the loop for a re-check after a network event.
	netKick chan struct{}
}

// New returns an Engine in phase Disconnected.
func New(d Deps) *Engine {
	d.defaults()
	e := &Engine{
		d:      d,
		events: make(chan State, eventBuf),
		ports:  d.InitialPorts,
		st:     State{Phase: Disconnected, Ports: d.InitialPorts, Safe: d.Safe},
	}
	if d.NetEvents != nil {
		go e.watchNet(d.NetEvents)
	}
	return e
}

// watchNet turns network events into a generation bump and a re-check of
// the current session. It never takes opMu, so a check in flight sees the
// new generation at once and its result is dropped as stale.
func (e *Engine) watchNet(ch <-chan netwatch.Event) {
	for ev := range ch {
		if ev.Kind != netwatch.KindNet && ev.Kind != netwatch.KindWake {
			continue // sleep: protection handles it
		}
		e.bumpGen()
		e.mu.Lock()
		s := e.sess
		e.mu.Unlock()
		if s != nil {
			select {
			case s.netKick <- struct{}{}:
			default: // one re-check is already pending
			}
		}
	}
}

// warmCountry starts the one-off load of the country table, off the mutex.
func (e *Engine) warmCountry() {
	if e.d.LoadCountry == nil {
		return
	}
	e.countryOnce.Do(func() {
		go func() {
			e.d.LoadCountry()
			e.update(func(*State) {}) // derive the country of a check already made
		}()
	})
}

func loopback(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := cryptorand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// socksDialer dials through the authenticated probe inbound.
func socksDialer(port int, user, pass string) subfetch.Dialer {
	addr, auth := loopback(port), &proxy.Auth{User: user, Password: pass}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		d, err := proxy.SOCKS5("tcp", addr, auth, proxy.Direct)
		if err != nil {
			return nil, err
		}
		cd, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("engine: socks dialer has no context support")
		}
		return cd.DialContext(ctx, network, address)
	}
}

// ProbeDialer returns a dialer through the authenticated probe inbound
// (SOCKS5 with this connect's credentials). ok is false unless the phase is
// Connected, or Degraded while Xray runs.
func (e *Engine) ProbeDialer() (subfetch.Dialer, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.sess
	if s == nil || !s.xrayUp || (e.st.Phase != Connected && e.st.Phase != Degraded) {
		return nil, false
	}
	return socksDialer(s.in.Ports.Probe, s.in.ProbeUser, s.in.ProbePass), true
}

// ProxyTags are the tags of the running config's outbounds that carry
// tunnel traffic, for the traffic counters; nil without a session.
func (e *Engine) ProxyTags() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess == nil {
		return nil
	}
	return slices.Clone(e.sess.proxyTags)
}

// newRunner makes the runner of one Xray run and remembers it for
// XrayOutput.
func (e *Engine) newRunner(dir string) Runner {
	r := e.d.NewRunner(dir)
	e.mu.Lock()
	e.lastRunner = r
	e.mu.Unlock()
	return r
}

// Config is the config Xray runs now (it holds secrets: callers only
// analyse it in memory and never log or return it); nil without a session.
func (e *Engine) Config() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess == nil || e.sess.cfg == nil {
		return nil
	}
	return slices.Clone(e.sess.cfg)
}

// XrayProc is the running Xray's PID and creation time, or the zero
// ProcID.
func (e *Engine) XrayProc() sysapi.ProcID {
	e.mu.Lock()
	r := e.lastRunner
	e.mu.Unlock()
	if p, ok := r.(interface{ Proc() sysapi.ProcID }); ok {
		return p.Proc()
	}
	return sysapi.ProcID{}
}

// XrayOutput is the output of the last Xray run (also after it ended)
// with the secrets of its config replaced by ***, when its runner keeps
// one (*xrayrun.Runner does); else "".
func (e *Engine) XrayOutput() string {
	e.mu.Lock()
	r := e.lastRunner
	e.mu.Unlock()
	if o, ok := r.(interface{ Output() string }); ok {
		return o.Output()
	}
	return ""
}

func (e *Engine) setSess(s *session) {
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()
}

func (e *Engine) setXrayUp(s *session, up bool) {
	e.mu.Lock()
	s.xrayUp = up
	e.mu.Unlock()
}

// setProxyTags changes s.proxyTags under mu, where ProxyTags reads it.
func (e *Engine) setProxyTags(s *session, tags []string) {
	e.mu.Lock()
	s.proxyTags = tags
	e.mu.Unlock()
}

func (e *Engine) bumpGen() {
	e.mu.Lock()
	e.netGen++
	e.st.NetGen = e.netGen
	e.mu.Unlock()
}

// check runs the tunnel check through the probe inbound of in. The result
// is tagged with the network generation it started in.
func (e *Engine) check(ctx context.Context, in gen.Input) CheckResult {
	e.mu.Lock()
	g := e.netGen
	e.mu.Unlock()
	res := e.d.Checker(ctx, socksDialer(in.Ports.Probe, in.ProbeUser, in.ProbePass))
	res.Gen, res.At = g, e.d.Clock.Now()
	return res
}

// checkFresh is check, but a result whose generation is older than the
// current one is dropped and the check runs again (at most maxStale times;
// then the answer is Unknown, never a stale OK).
func (e *Engine) checkFresh(ctx context.Context, in gen.Input) CheckResult {
	for range maxStale {
		res := e.check(ctx, in)
		e.mu.Lock()
		cur := e.netGen
		e.mu.Unlock()
		if res.Gen == cur || ctx.Err() != nil {
			return res
		}
	}
	e.mu.Lock()
	cur := e.netGen
	e.mu.Unlock()
	return CheckResult{Status: Unknown, At: e.d.Clock.Now(), Gen: cur}
}

// checkRetry is checkFresh with the K18 retry: an unknown answer is asked
// once more after 2 s (probe.WithRetryAfter on the engine clock).
func (e *Engine) checkRetry(ctx context.Context, in gen.Input) CheckResult {
	var res CheckResult
	probe.WithRetryAfter(ctx, e.d.Clock.After, func() probe.Result {
		res = e.checkFresh(ctx, in)
		if res.Status == Unknown {
			return probe.Result{Status: probe.StatusUnknown}
		}
		return probe.Result{Status: probe.StatusOK}
	})
	return res
}

func checkError(res CheckResult) *Error {
	if res.Status == Bad {
		return &Error{Code: CodeCheckBad, Message: "IP-check services disagree on the tunnel's exit address"}
	}
	return &Error{Code: CodeCheckUnknown, Message: "fewer than two IP-check services answered through the tunnel"}
}

func volumeError(err error) *Error {
	return newError(CodeCheckVolume, "the tunnel answers but does not carry data", err, nil)
}

// profileGeo returns the geo URLs of the Happ routing profile the build
// uses for p, or nil.
func profileGeo(p profile.Profile) *assets.ProfileGeo {
	src := p.RoutingSource
	kind := src.Kind
	if kind == "" {
		kind = profile.SourceProvider
	}
	if src.Happ == nil || !(kind == profile.SourceHapp || (kind == profile.SourceProvider && p.Node != nil)) {
		return nil
	}
	ip, site := happ.GeoURLs(*src.Happ)
	if ip == "" && site == "" {
		return nil
	}
	return &assets.ProfileGeo{GeoIPURL: ip, GeoSiteURL: site}
}

// bootstrapInput is in with everything through the tunnel: the all-proxy
// preset (so no tag the bundled set lacks is referenced) plus the
// prepended bootstrap rule (spec §16 Q2.10, B3).
func bootstrapInput(in gen.Input) gen.Input {
	in.Profile.RoutingSource = profile.Source{Kind: profile.SourcePreset, Preset: profile.PresetAllProxy}
	in.BootstrapAllProxy = true
	return in
}

// Connect connects p: pick ports, build (the bootstrap config when the
// profile's geo files must be downloaded first), prepare the geo set
// (missing tags fail here, before Xray starts), Schema and XrayTest, start
// Xray and wait until it is ready, run the tunnel check, and only when it
// is OK apply the system proxy. A running connection is torn down first.
// The error is an *Error, also kept in State.Err with phase Failed. On a
// proxy conflict Xray is stopped and ResolveConflict decides.
func (e *Engine) Connect(ctx context.Context, p profile.Profile) error {
	return e.connect(ctx, p, false, nil)
}

// Causes of a cancelled connect.
var (
	errSuperseded   = errors.New("engine: a newer connect replaced this one")
	errDisconnected = errors.New("engine: disconnected")
)

// abortError is the error of a connect whose ctx ended.
func abortError(ctx context.Context) *Error {
	if errors.Is(context.Cause(ctx), errSuperseded) {
		return &Error{Code: CodeSuperseded, Message: "a newer connect replaced this one"}
	}
	return newError(CodeCanceled, "connect canceled", context.Cause(ctx), nil)
}

// connect runs a connect. failover is nil for a user command; for a failover
// it is the intent value the decision was made under: the connect does
// nothing when the user has acted since.
func (e *Engine) connect(ctx context.Context, p profile.Profile, force bool, failover *uint64) error {
	if ctx.Err() != nil {
		// Dead on arrival: never registers, so it supersedes nothing and
		// leaves the connect in flight reachable by Disconnect.
		return abortError(ctx)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	e.warmCountry()
	e.mu.Lock()
	if failover != nil && *failover != e.intent {
		e.mu.Unlock()
		return &Error{Code: CodeSuperseded, Message: "the user acted since the failover was decided"}
	}
	if failover == nil {
		e.intent++
	}
	if e.connCancel != nil {
		e.connCancel(errSuperseded) // an older connect still in flight
	}
	if e.sess != nil {
		// Interrupt only its slow work (a recovery check, a geo prepare)
		// so opMu comes free; its loop keeps running until this connect
		// really replaces it.
		e.sess.interruptWork()
	}
	e.connSeq++
	seq := e.connSeq
	e.connCancel = cancel
	e.pendingConnects++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		if e.connSeq == seq {
			e.connCancel = nil
		}
		e.mu.Unlock()
	}()

	if e.beforeOpLock != nil {
		e.beforeOpLock(seq)
	}
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.mu.Lock()
	e.pendingConnects--
	e.mu.Unlock()
	if ctx.Err() != nil {
		// Aborted before it began: a newer operation may already own the
		// state and the session, so touch neither.
		return abortError(ctx)
	}
	warns, rerr := e.teardownLocked()
	if rerr != nil {
		warns = append(warns, rerr)
	}
	e.conflict = nil
	e.update(func(s *State) {
		*s = State{Phase: Connecting, Profile: p.ID, Ports: e.ports, Safe: e.d.Safe}
		for _, w := range warns {
			s.warn(w)
		}
	})
	sess, err := e.establish(ctx, p, force)
	if err == nil && ctx.Err() != nil {
		// Cancelled while the last step ran: undo it (revert, then stop).
		e.setSess(sess)
		w, rerr := e.teardownLocked()
		e.conflict = nil
		for _, x := range append(w, rerr) {
			if x != nil {
				e.warn(x)
			}
		}
		err = abortError(ctx)
	}
	if err != nil {
		if ctx.Err() != nil && err.Code != CodeProxyConflict {
			err = abortError(ctx)
		}
		e.update(func(s *State) { s.Phase, s.Err = Failed, err })
		return err
	}
	e.setSess(sess)
	e.update(func(s *State) { s.Phase, s.Err, s.GeoBootstrap = Connected, nil, sess.bootstrap })
	go e.loop(sess)
	return nil
}

// establish runs the connect steps; on failure nothing of ours is left
// running or applied.
func (e *Engine) establish(ctx context.Context, p profile.Profile, force bool) (*session, *Error) {
	pp, changed, err := e.d.Ports(e.ports)
	if err != nil {
		return nil, newError(CodePortsUnavailable, "no free loopback ports", err, nil)
	}
	if changed {
		e.ports = pp
		if e.d.SavePorts != nil {
			if err := e.d.SavePorts(pp); err != nil {
				e.warn(newError(WarnPortsNotSaved, "re-picked ports were not saved", err, nil))
			}
		}
	}
	e.update(func(s *State) { s.Ports = pp })

	o := e.d.Options()
	in := gen.Input{Profile: p, Ports: pp, ProbeUser: randHex(16), ProbePass: randHex(16),
		DevTools: o.DevTools, DevToolsInbound: o.DevToolsInbound, AIDomains: o.AIDomains, UserBlocks: o.UserBlocks,
		SelectedSites: o.SelectedSites, LogLevel: o.LogLevel}
	cfg, rep, err := gen.Build(in)
	if err != nil {
		return nil, profileError(CodeBuildFailed, "cannot build the Xray config", err, p)
	}
	pg := profileGeo(p)
	boot := pg != nil && e.d.Assets.NeedsBootstrap(cfg, *pg)
	if boot {
		if cfg, _, err = gen.Build(bootstrapInput(in)); err != nil {
			return nil, profileError(CodeBuildFailed, "cannot build the bootstrap config", err, p)
		}
	}
	dir, perr := e.prepare(ctx, cfg, pg)
	if perr != nil {
		return nil, perr
	}
	r := e.newRunner(dir)
	if err := r.Start(ctx, cfg, e.d.Ready(in)); err != nil {
		return nil, newError(CodeXrayStartFailed, "Xray did not start", err, cfg)
	}
	e.bumpGen()
	res := e.checkFresh(ctx, in)
	e.update(func(s *State) { s.Check = res })
	if res.Status != OK {
		_ = r.Stop(stopTimeout)
		return nil, checkError(res)
	}
	if err := e.d.Volume(ctx, socksDialer(in.Ports.Probe, in.ProbeUser, in.ProbePass)); err != nil {
		_ = r.Stop(stopTimeout)
		if ctx.Err() != nil {
			return nil, abortError(ctx)
		}
		return nil, volumeError(err)
	}
	if ctx.Err() != nil {
		_ = r.Stop(stopTimeout)
		return nil, abortError(ctx)
	}
	if err := e.d.Proxy.Apply(sysproxy.Ours(pp.Mixed), force); err != nil {
		if ce, ok := asConflict(err); ok {
			_ = r.Stop(stopTimeout)
			e.conflict = &p
			return nil, conflictError(CodeProxyConflict, ce)
		}
		// Apply may have set some connections: revert before stopping.
		warns, rerr := e.revertLocked()
		_ = r.Stop(stopTimeout)
		for _, w := range append(warns, rerr) {
			if w != nil {
				e.warn(w)
			}
		}
		return nil, newError(CodeProxyApplyFailed, "cannot set the system proxy", err, nil)
	}
	sctx, scancel := context.WithCancel(context.Background())
	work, workCancel := context.WithCancel(sctx)
	s := &session{ctx: sctx, cancel: scancel, done: make(chan struct{}),
		work: work, workCancel: workCancel,
		prof: p, in: in, pg: pg, cfg: cfg, dir: dir, proxyTags: rep.ProxyOutbounds,
		bootstrap: boot, xrayUp: true, applied: true, netKick: make(chan struct{}, 1)}
	s.adopt(r)
	return s, nil
}

// prepare builds the geo set for cfg and validates cfg against it.
func (e *Engine) prepare(ctx context.Context, cfg []byte, pg *assets.ProfileGeo) (string, *Error) {
	dir, missing, err := e.d.Assets.Prepare(cfg, pg)
	if err != nil {
		return "", newError(CodeGeoPrepareFailed, "cannot prepare the geo databases", err, cfg)
	}
	if len(missing) > 0 {
		msgs := make([]string, len(missing))
		for i := range missing {
			msgs[i] = missing[i].Error()
		}
		return "", &Error{Code: CodeGeoMissingTag, Message: strings.Join(msgs, "; ")}
	}
	if _, err := validate.Schema(cfg); err != nil {
		return "", newError(CodeConfigInvalid, "the Xray config is invalid", err, cfg)
	}
	if err := e.d.XrayTest(ctx, cfg, dir); err != nil {
		return "", newError(CodeXrayTestFailed, "Xray rejected the config", err, cfg)
	}
	return dir, nil
}

// revertLocked reverts the system proxy. It returns a warning per
// connection someone else changed after us (left as they set it) and the
// revert error, if any.
func (e *Engine) revertLocked() ([]*Error, *Error) {
	var rerr *Error
	if err := e.d.Proxy.Revert(); err != nil {
		rerr = newError(CodeProxyRevertFailed, "cannot restore the previous system proxy", err, nil)
	}
	var warns []*Error
	for _, r := range e.d.Proxy.LastRevert() {
		if r.Outcome == journal.SkippedChangedByOther {
			warns = append(warns, &Error{Code: WarnProxyKeptForeign,
				Message: "another program changed the system proxy while we were connected; its setting was kept"})
			break
		}
	}
	return warns, rerr
}

// teardownLocked ends the current session: revert the proxy, then stop
// Xray. It does not wait for the session loop. The revert runs even when
// the proxy is not applied now: it only touches our pending journal
// entries, so it retries a revert that failed after a crash and is a no-op
// otherwise.
func (e *Engine) teardownLocked() ([]*Error, *Error) {
	s := e.sess
	if s == nil {
		return nil, nil
	}
	e.setSess(nil)
	s.cancel()
	warns, rerr := e.revertLocked()
	s.applied = false
	_ = s.runner.Stop(stopTimeout)
	e.setXrayUp(s, false)
	return warns, rerr
}

// Disconnect cancels a connect in progress, reverts the system proxy and
// then stops Xray. A failed revert leaves phase Failed with
// proxy_revert_failed and is returned.
func (e *Engine) Disconnect(ctx context.Context) error {
	e.mu.Lock()
	e.intent++
	if e.connCancel != nil {
		e.connCancel(errDisconnected)
	}
	if e.sess != nil {
		e.sess.cancel()
	}
	e.mu.Unlock()

	e.opMu.Lock()
	s := e.sess
	e.conflict = nil
	warns, rerr := e.teardownLocked()
	e.update(func(st *State) {
		*st = State{Phase: Disconnected, Ports: e.ports, Safe: e.d.Safe}
		if rerr != nil {
			st.Phase, st.Err = Failed, rerr
		}
		for _, w := range warns {
			st.warn(w)
		}
	})
	e.opMu.Unlock()
	if s != nil {
		select {
		case <-s.done:
		case <-ctx.Done():
		}
	}
	if rerr != nil {
		return rerr
	}
	return nil
}

// ResolveConflict answers a proxy_conflict: force connects the same
// profile again and overwrites the foreign proxy; otherwise the engine
// disconnects and the foreign setting stays. It fails with no_conflict
// unless a conflict is pending.
func (e *Engine) ResolveConflict(ctx context.Context, force bool) error {
	e.opMu.Lock()
	p := e.conflict
	if p == nil {
		e.opMu.Unlock()
		return &Error{Code: CodeNoConflict, Message: "no system proxy conflict is pending"}
	}
	e.conflict = nil
	e.opMu.Unlock()
	if force {
		return e.connect(ctx, *p, true, nil)
	}
	return e.Disconnect(ctx)
}

// Recheck runs a fresh tunnel check through the probe inbound of the
// current connection, stores it in State.Check (with the usual state
// event) and returns it. Only the check changes: the phase stays and the
// system proxy is not touched. It fails with not_connected unless the
// phase is Connected. It is serialized with the other operations like the
// session loop's own re-check: a Connect or Disconnect that arrives while
// it runs interrupts it, and it then fails with canceled.
func (e *Engine) Recheck(ctx context.Context) (CheckResult, error) {
	notConnected := &Error{Code: CodeNotConnected, Message: "not connected"}
	e.mu.Lock()
	s := e.sess
	e.mu.Unlock()
	if s == nil || !e.lock(s) {
		return CheckResult{}, notConnected
	}
	defer e.opMu.Unlock()
	e.mu.Lock()
	up := s.xrayUp && e.st.Phase == Connected
	e.mu.Unlock()
	if !up {
		return CheckResult{}, notConnected
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.work, cancel)()
	res := e.checkFresh(cctx, s.in)
	if cctx.Err() != nil {
		return CheckResult{}, &Error{Code: CodeCanceled, Message: "tunnel check canceled"}
	}
	e.update(func(st *State) { st.Check = res })
	return res, nil
}
