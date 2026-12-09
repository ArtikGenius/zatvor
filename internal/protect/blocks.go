package protect

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	hrules "github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Per-app network blocks through the privileged helper (stage 3a, D1 to D4).
//
// Every scan computes the set the helper should hold (desiredBlocks) and
// sends it when it differs from the last set the helper confirmed. A group
// whose check fails is cut before anything else happens to it; when the cut
// cannot be confirmed the group is frozen as in stage 2 (fail closed).

// helperTimeout bounds one helper call made from the manager: the scan loop
// holds the manager's lock while it waits, and a timeout counts as a failure
// (the group is frozen instead).
const helperTimeout = 2 * time.Second

// helperRetry is the pause after a failed helper call: until it ends no new
// call is made, so a group that goes bad meanwhile is frozen at once instead
// of waiting for another timeout.
const helperRetry = time.Second

// Cut failure codes (GroupView.CutError): why a group that should have been
// cut was frozen instead. The UI keeps a text for each in both languages.
const (
	cutErrUnavailable = "helper_unavailable" // the helper is not running or not reachable
	cutErrTimeout     = "helper_timeout"     // it did not answer in time
	cutErrFailed      = "helper_failed"      // it refused or failed the change
)

// Isolation values (GroupView.Isolation).
const (
	isolationCut       = "cut"
	isolationFrozen    = "frozen"
	isolationCutFrozen = "cut+frozen"
)

var (
	errBlocksQuitting = errors.New("protect: quitting, the blocks are settled")
	errBlocksLater    = errors.New("protect: a helper call failed a moment ago")
	errNotCut         = errors.New("protect: the cut is not confirmed")
)

// blockGroup is what desiredBlocks needs of one group.
type blockGroup struct {
	ID    string
	Level hrules.Level
	Paths []string
}

// desiredBlocks is the set for the helper: one rule per group whose level is
// not none, with its paths de-duplicated case-insensitively (the first
// spelling wins) and sorted, so that equal sets compare equal. Paths the
// helper would refuse (not an absolute Windows path) are left out, at most
// MaxPathsPerGroup are kept, and the loopback ports in deny are closed only
// for a cut (D2). Groups come out in the order given.
func desiredBlocks(groups []blockGroup, deny []uint16) []sysapi.BlockRule {
	out := []sysapi.BlockRule{}
	var ports []uint16
	for _, p := range deny {
		if p != 0 && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	slices.Sort(ports)
	for _, g := range groups {
		if g.Level == hrules.LevelNone || g.Level == "" || len(out) >= hrules.MaxGroups {
			continue
		}
		r := sysapi.BlockRule{Group: g.ID, Level: g.Level, Paths: blockPaths(g.Paths)}
		if g.Level == hrules.LevelCut && len(ports) > 0 {
			r.DenyLoopbackPorts = slices.Clone(ports)
		}
		out = append(out, r)
	}
	return out
}

// blockPaths de-duplicates (case-insensitively) and sorts ps, keeping only
// paths the helper accepts.
func blockPaths(ps []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, p := range ps {
		k := strings.ToLower(p)
		if p == "" || seen[k] || !blockablePath(p) {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	if len(out) > hrules.MaxPathsPerGroup {
		out = out[:hrules.MaxPathsPerGroup]
	}
	return out
}

// blockablePath: the helper would accept p as an app path (an absolute
// Windows path, no "..", no NUL).
func blockablePath(p string) bool {
	return hrules.Validate([]hrules.GroupBlock{{Group: "x", Paths: []string{p}, Level: hrules.LevelNone}}) == nil
}

// catalogExePaths are the files among a catalog app's paths that exist now
// (expanded; no folders, no "*" patterns): an app ID is an executable path,
// and a folder or pattern is matched only through the processes seen in it.
func catalogExePaths(a catalog.App, env func(string) string, exists func(string) bool) []string {
	var out []string
	for _, p := range a.Paths {
		if strings.Contains(p, "*") || !strings.HasSuffix(strings.ToLower(p), ".exe") {
			continue
		}
		// Expand gives the host OS separator; the helper wants the Windows
		// form, which is also what the process table reports on Windows.
		full, ok := catalog.Expand(p, env)
		if !ok || !exists(full) {
			continue
		}
		out = append(out, strings.ReplaceAll(full, "/", `\`))
	}
	return out
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// blockState is the manager's side of the helper's blocks.
type blockState struct {
	// last is the set the helper last confirmed; known: the helper holds it
	// (no call failed since), so an equal desired set needs no call.
	last  []sysapi.BlockRule
	known bool
	// read: the blocks an earlier run left with the helper were read (or
	// there is no way to read them). Nothing is sent before that, so a cut
	// that outlived a crash is never lifted without a fresh ok verdict (K11).
	read bool
	// retryAt: no helper call before it, after a failure (helperRetry).
	retryAt time.Time
	// quitting: the user quit and the final set was sent; nothing more is.
	quitting bool
}

// ---- the manager's part ----

// helperOK: a helper is there and answers (D1: otherwise every OnProblem
// value acts as freeze).
func (m *Manager) helperOK() bool {
	return m.d.Blocker != nil && m.d.Blocker.Status().State == sysapi.StatusOK
}

func (m *Manager) onProblem() string { return settings.NormalizeOnProblem(m.p.OnProblem) }

// cuts: a failed check cuts the network of a group (D1), the helper willing.
// "zatvor run" groups are never cut: their trees are tracked by process,
// and their executables are mostly interpreters shared with everything else
// (D3); they freeze as in stage 2.
func (m *Manager) cuts(g *group) bool {
	return g.run == nil && m.onProblem() != settings.OnProblemFreeze
}

// wantLevel is the level g should have now (D2).
func (m *Manager) wantLevel(g *group) hrules.Level {
	if g.run != nil || !m.p.Enabled {
		return hrules.LevelNone
	}
	switch g.fsm.View().State {
	case fsm.StateOff, fsm.StatePaused:
		return hrules.LevelNone
	case fsm.StateSuspect, fsm.StateClosed:
		if m.cuts(g) {
			return hrules.LevelCut
		}
	}
	if m.p.Mode == settings.ModeTunnel {
		return hrules.LevelProxyOnly
	}
	return hrules.LevelNone
}

// heldLevel is g's level in the set the helper last confirmed.
func (m *Manager) heldLevel(g *group) hrules.Level {
	for _, r := range m.blk.last {
		if r.Group == g.cfg.ID {
			return r.Level
		}
	}
	return hrules.LevelNone
}

// covered: p's network is decided by the kernel for g now (a confirmed
// level other than none and a path in the block), so neither bypass
// detection nor freezing needs to look at it.
func (m *Manager) covered(g *group, p sysapi.ProcID) bool {
	return !g.argsOnly[p] && m.heldLevel(g) != hrules.LevelNone
}

// blockPathsOf are g's paths (D3): the catalog's installed executables,
// exact-path rules and every image seen in its trees except those matched
// through the command line only.
func (g *group) blockPathsOf() []string {
	out := slices.Clone(g.static)
	for _, p := range g.seen {
		out = append(out, p)
	}
	return out
}

// staticPaths are the paths of g's configuration: exact-path rules (not
// those that also need args) and installed catalog executables.
func (m *Manager) staticPaths(apps []settings.AppRef) []string {
	var out []string
	for _, ref := range apps {
		switch {
		case ref.Path != "" && ref.Args == "":
			out = append(out, ref.Path)
		case ref.Catalog != "":
			if a, ok := m.cat[ref.Catalog]; ok {
				out = append(out, catalogExePaths(a, os.Getenv, fileExists)...)
			}
		}
	}
	return out
}

// notePaths remembers the images of g's processes (D3), on the scan that
// sees them; they stay while the configuration does, so a relaunch is
// blocked before the scan that sees it.
func (g *group) notePaths() {
	if g.seen == nil {
		g.seen = map[string]string{}
	}
	for _, p := range g.procs {
		if p.Image == "" || g.argsOnly[p.ID] {
			continue
		}
		if k := strings.ToLower(p.Image); g.seen[k] == "" && blockablePath(p.Image) {
			g.seen[k] = p.Image
		}
	}
}

func (m *Manager) desiredSet() []sysapi.BlockRule {
	var gs []blockGroup
	for _, g := range m.groups {
		if g.run != nil {
			continue
		}
		gs = append(gs, blockGroup{ID: g.cfg.ID, Level: m.wantLevel(g), Paths: g.blockPathsOf()})
	}
	var deny []uint16
	for _, p := range []int{m.eng.Ports.Mixed, m.eng.Ports.DevTools} {
		if p > 0 && p < 1<<16 {
			deny = append(deny, uint16(p))
		}
	}
	return desiredBlocks(gs, deny)
}

func helperCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), helperTimeout)
}

// cutError is the code of a failed cut.
func cutError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return cutErrTimeout
	case errors.Is(err, sysapi.ErrHelperUnavailable), errors.Is(err, errBlocksLater), errors.Is(err, errBlocksQuitting):
		return cutErrUnavailable
	}
	return cutErrFailed
}

// pushBlocks brings the helper to the desired set: it reads what an earlier
// run left first (once), sends the set when it differs from the confirmed
// one, and resets the connections of every group that became cut or whose
// cut gained a path. Called with the lock held; each call is bounded by
// helperTimeout.
func (m *Manager) pushBlocks(now time.Time) error {
	switch {
	case m.blk.quitting:
		return errBlocksQuitting
	case !m.helperOK():
		return sysapi.ErrHelperUnavailable
	case now.Before(m.blk.retryAt):
		return errBlocksLater
	}
	if !m.blk.read {
		if err := m.readHeld(now); err != nil {
			return err
		}
	}
	want := m.desiredSet()
	if !m.blk.known || !equalBlocks(want, m.blk.last) {
		ctx, cancel := helperCtx()
		err := m.d.Blocker.SetBlocks(ctx, want)
		cancel()
		if err != nil {
			m.blk.known, m.blk.retryAt = false, now.Add(helperRetry)
			m.d.Logf("protect: the helper did not take the block set (%s)", cutError(err))
			return err
		}
		prev := m.blk.last
		m.blk.last, m.blk.known = want, true
		m.markResets(prev)
	}
	return m.resetConns(now)
}

// markResets flags each group whose cut is new or gained a path: its open
// connections must be reset before it counts as cut.
func (m *Manager) markResets(prev []sysapi.BlockRule) {
	for _, g := range m.groups {
		if g.run != nil {
			continue
		}
		cur := ruleOf(m.blk.last, g.cfg.ID)
		if cur.Level != hrules.LevelCut {
			g.cut, g.needReset = false, false
			continue
		}
		old := ruleOf(prev, g.cfg.ID)
		if old.Level != hrules.LevelCut || slices.ContainsFunc(cur.Paths, func(p string) bool {
			return !slices.ContainsFunc(old.Paths, func(q string) bool { return strings.EqualFold(p, q) })
		}) {
			g.needReset = true
		}
	}
}

// resetConns resets the TCP connections of the groups that need it; a group
// counts as cut only after its reset returned (D1 step 1).
func (m *Manager) resetConns(now time.Time) error {
	for _, g := range m.groups {
		if !g.needReset {
			continue
		}
		var pids []int
		for _, p := range g.procs {
			if p.ID.PID > 0 && !slices.Contains(pids, p.ID.PID) {
				pids = append(pids, p.ID.PID)
			}
		}
		if len(pids) > 4096 {
			pids = pids[:4096]
		}
		if len(pids) > 0 {
			ctx, cancel := helperCtx()
			err := m.d.Blocker.ResetConns(ctx, pids)
			cancel()
			if err != nil {
				m.blk.retryAt = now.Add(helperRetry)
				m.d.Logf("protect: group %q: the helper did not reset its connections (%s)", g.cfg.ID, cutError(err))
				return err
			}
		}
		g.needReset, g.cut = false, true
	}
	return nil
}

// readHeld reads the blocks an earlier run left with the helper (D4: they
// outlive zatvord). A group it holds cut is taken over like an adopted
// freeze: it stays cut until a fresh ok verdict (K11).
func (m *Manager) readHeld(now time.Time) error {
	br, ok := m.d.Blocker.(sysapi.BlockReader)
	if !ok {
		m.blk.read = true
		return nil
	}
	ctx, cancel := helperCtx()
	held, err := br.HeldBlocks(ctx)
	cancel()
	if err != nil {
		m.blk.retryAt = now.Add(helperRetry)
		m.d.Logf("protect: the helper's blocks cannot be read (%s)", cutError(err))
		return err
	}
	m.blk.read = true
	m.blk.last, m.blk.known = held, true
	for _, g := range m.groups {
		if g.run != nil || ruleOf(held, g.cfg.ID).Level != hrules.LevelCut {
			continue
		}
		g.cut = true
		st := g.fsm.View().State
		if !g.running || st == fsm.StateOff || st == fsm.StatePaused || st == fsm.StateSuspect || st == fsm.StateClosed {
			continue
		}
		m.d.Logf("protect: group %q: still cut from the last run; it stays cut until a fresh check", g.cfg.ID)
		m.do(g, g.fsm.Step(fsm.Input{Kind: fsm.Adopt, At: now}), now)
	}
	return nil
}

func ruleOf(bs []sysapi.BlockRule, id string) sysapi.BlockRule {
	for _, r := range bs {
		if r.Group == id {
			return r
		}
	}
	return sysapi.BlockRule{Group: id, Level: hrules.LevelNone}
}

func equalBlocks(a, b []sysapi.BlockRule) bool {
	return slices.EqualFunc(a, b, func(x, y sysapi.BlockRule) bool {
		return x.Group == y.Group && x.Level == y.Level && slices.Equal(x.Paths, y.Paths) && slices.Equal(x.DenyLoopbackPorts, y.DenyLoopbackPorts)
	})
}

// syncBlocks brings the helper up to date at the end of a scan or command.
// A failure leaves the blocks as the helper holds them; groups that are not
// confirmed cut freeze on the next scan (applyProcs).
func (m *Manager) syncBlocks(now time.Time) {
	if m.d.Blocker != nil && !m.blk.quitting && m.helperOK() && !now.Before(m.blk.retryAt) {
		_ = m.pushBlocks(now)
	}
	for _, g := range m.groups {
		m.configureFSM(g)
	}
}

// configureFSM sets g's close timer: with OnProblem "block" and a confirmed
// cut nothing is closed automatically while nothing of the group but its
// args-only processes is frozen (D1).
func (m *Manager) configureFSM(g *group) {
	keep := m.p.KeepFrozen || m.blockOnly(g) && !m.frozenCovered(g)
	g.fsm.Configure(m.closeAfter(), keep)
}

// blockOnly: OnProblem "block" and g's cut is confirmed, so only processes
// the cut cannot cover are frozen.
func (m *Manager) blockOnly(g *group) bool {
	return g.cut && g.run == nil && m.onProblem() == settings.OnProblemBlock
}

// frozenCovered: a process of g that the cut covers is frozen (a fallback
// freeze from before the cut was confirmed).
func (m *Manager) frozenCovered(g *group) bool {
	return slices.ContainsFunc(m.d.Freezer.Frozen()[g.cfg.ID], func(id sysapi.ProcID) bool { return !g.argsOnly[id] })
}

// isolate is the fsm Freeze action (D1): cut the network first when the
// helper works and OnProblem allows it; then freeze what the cut does not
// cover (args-only processes, and with "block+freeze" everything). A cut that
// fails for any reason freezes the whole group as in stage 2, and the view
// says why.
func (m *Manager) isolate(g *group, now time.Time) (frozen []sysapi.ProcID, allFailed bool) {
	g.cutErr = ""
	if m.cuts(g) {
		switch err := m.pushBlocks(now); {
		case err != nil:
			if m.d.Blocker != nil && (m.helperOK() || m.d.Blocker.Status().State != sysapi.StatusAbsent) {
				g.cutErr = cutError(err)
			}
		case !g.cut:
			g.cutErr = cutError(errNotCut)
		}
	}
	frozen, allFailed = m.freeze(g, m.freezeTargets(g, now), now)
	m.configureFSM(g)
	return frozen, allFailed
}

// freezeTargets are the processes of a frozen group to freeze now: all of
// them, unless OnProblem is "block" and the cut is confirmed, then only the
// ones it cannot cover (D3).
func (m *Manager) freezeTargets(g *group, now time.Time) []ptable.Proc {
	ts := g.targets(now)
	if m.blockOnly(g) {
		ts = slices.DeleteFunc(ts, func(p ptable.Proc) bool { return !g.argsOnly[p.ID] })
	}
	return ts
}

// liftThenResume is the fsm Resume action: the cut is lifted (back to the
// group's base level) before any process of it is resumed. A lift that fails
// leaves the cut; the processes are resumed all the same (the cut only errs
// toward no network) and the next scan tries again.
func (m *Manager) liftThenResume(g *group, now time.Time) {
	if g.cut || m.heldLevel(g) != m.wantLevel(g) {
		if err := m.pushBlocks(now); err != nil && m.d.Blocker != nil {
			m.d.Logf("protect: group %q: the cut could not be lifted yet (%s)", g.cfg.ID, cutError(err))
		}
	}
	g.cutErr = ""
	m.resume(g, g.cfg.ID, now)
	m.configureFSM(g)
}

// isolation is GroupView.Isolation.
func (m *Manager) isolation(g *group) string {
	frozen := len(m.d.Freezer.Frozen()[g.cfg.ID]) > 0
	cut := g.cut && m.heldLevel(g) == hrules.LevelCut
	switch {
	case cut && frozen:
		return isolationCutFrozen
	case cut:
		return isolationCut
	case frozen:
		return isolationFrozen
	}
	return ""
}

// QuitBlocks applies Protection.OnQuit to the groups that are cut when the
// user quits (D4): "keep" leaves their cut until Zatvor starts again,
// "resume" lifts it, and "close" closes them (while frozen, as in stage 2;
// with KeepFrozen they stay cut, like frozen apps stay frozen). Every other
// block is lifted. Only the user's quit calls it; nothing is sent after it.
func (m *Manager) QuitBlocks() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.d.Clock.Now()
	policy := settings.NormalizeOnQuit(m.p.OnQuit)
	var final []sysapi.BlockRule
	for _, g := range m.groups {
		if g.run != nil || !g.cut || m.heldLevel(g) != hrules.LevelCut {
			continue
		}
		keep := policy == settings.OnQuitKeep
		if policy == settings.OnQuitClose {
			if m.p.KeepFrozen {
				keep = true
			} else {
				m.freeze(g, g.targets(now), now)
				if _, err := m.d.Freezer.Close(g.cfg.ID); err != nil {
					m.d.Logf("protect: quit: close group: %v", err)
					keep = true // what did not close stays cut
				}
			}
		}
		if keep {
			final = append(final, ruleOf(m.blk.last, g.cfg.ID))
		}
	}
	if final == nil {
		final = []sysapi.BlockRule{}
	}
	// Before the blocks of an earlier run were read nothing was ever sent:
	// what the helper holds stays as it is.
	if m.d.Blocker != nil && m.blk.read && m.helperOK() && (!m.blk.known || !equalBlocks(final, m.blk.last)) {
		ctx, cancel := helperCtx()
		if err := m.d.Blocker.SetBlocks(ctx, final); err != nil {
			m.d.Logf("protect: quit: the blocks could not be settled (%s)", cutError(err))
		} else {
			m.blk.last, m.blk.known = final, true
		}
		cancel()
	}
	m.blk.quitting = true
}
