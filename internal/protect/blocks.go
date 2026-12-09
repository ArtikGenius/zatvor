package protect

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	hrules "github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/history"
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
	errBlocksNotYet   = errors.New("protect: no process snapshot applied yet")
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
	// (no call failed since and the helper stayed up), so an equal desired
	// set needs no call. paths are last's paths per group, lower-cased.
	last  []sysapi.BlockRule
	known bool
	paths map[string]map[string]bool
	// seq counts the sets the helper confirmed (setLast).
	seq uint64
	// begun: begin applied a first process snapshot. Nothing is read or
	// sent before it: a held cut is adopted only for a group seen running
	// (K11).
	begun bool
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
	if g.run != nil {
		return hrules.LevelNone
	}
	if g.closing {
		return hrules.LevelCut // D6: never lifted while a polite close waits
	}
	if !m.p.Enabled {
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

// heldLevel is g's level in the set the helper last confirmed (it may be
// stale: see levelOf).
func (m *Manager) heldLevel(g *group) hrules.Level {
	return ruleOf(m.blk.last, g.cfg.ID).Level
}

// confirmed: the set in last is what the helper holds now.
func (m *Manager) confirmed() bool { return m.blk.known && m.helperOK() }

// levelOf is g's level as far as the helper confirmed it: none while that
// is in doubt.
func (m *Manager) levelOf(g *group) hrules.Level {
	if !m.confirmed() {
		return hrules.LevelNone
	}
	return m.heldLevel(g)
}

// setLast records bs as the set the helper confirmed.
func (m *Manager) setLast(bs []sysapi.BlockRule) {
	m.blk.last, m.blk.known = bs, true
	m.blk.seq++
	m.blk.paths = map[string]map[string]bool{}
	for _, r := range bs {
		set := map[string]bool{}
		for _, p := range r.Paths {
			set[strings.ToLower(p)] = true
		}
		m.blk.paths[r.Group] = set
	}
}

// coveredAt: the kernel holds p at level lv for g now. That is the only
// thing that spares a process the freeze (and bypass detection): the
// helper is up and confirmed g's rule at lv with p's image among its
// paths, p was not matched through its command line only, and p holds no
// connection from before its path was blocked (cutCovers). Any doubt is
// "not covered" (fail closed).
func (m *Manager) coveredAt(g *group, p ptable.Proc, lv hrules.Level) bool {
	if p.Image == "" || g.argsOnly[p.ID] || m.levelOf(g) != lv || lv == hrules.LevelNone {
		return false
	}
	return m.cutCovers(g, p)
}

// cutCovers: p's image is in g's confirmed block (cut or proxy-only) and p
// can hold no connection opened before: this very process (PID and
// creation time) had all of its connections reset since its path joined
// the block, or it started after the set that added its path was
// confirmed. An unknown creation time proves nothing; a reset that left a
// connection in place (IPv6) proves nothing either.
func (m *Manager) cutCovers(g *group, p ptable.Proc) bool {
	if p.Image == "" {
		return false
	}
	k := strings.ToLower(p.Image)
	seq, ok := g.cutSeq[k]
	if !ok || !m.blk.paths[g.cfg.ID][k] {
		return false
	}
	if rs, ok := g.resetSeq[p.ID]; ok && rs >= seq {
		return true
	}
	return !p.ID.Created.IsZero() && p.ID.Created.After(g.cutTime[k])
}

// needsReset: p's image is in g's block, but p is not covered by it yet.
func (m *Manager) needsReset(g *group, p ptable.Proc) bool {
	return p.Image != "" && m.blk.paths[g.cfg.ID][strings.ToLower(p.Image)] && !m.cutCovers(g, p)
}

// covered: p's network is decided by the kernel for g now (cut or
// proxy-only), so bypass detection need not look at it.
func (m *Manager) covered(g *group, p ptable.Proc) bool {
	return m.coveredAt(g, p, hrules.LevelCut) || m.coveredAt(g, p, hrules.LevelProxyOnly)
}

// cutComplete: g is confirmed cut and every process of it whose image is
// in the cut is covered (no reset is due).
func (m *Manager) cutComplete(g *group) bool {
	return m.levelOf(g) == hrules.LevelCut && !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return m.needsReset(g, p) })
}

// blockPathsOf are g's paths (D3): the catalog's installed executables,
// exact-path rules and the images seen in its trees inside the install
// directory of the tree's root (R6-1).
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
// blocked before the scan that sees it. Only images inside the install
// directory of their tree's root join (pathOK, R6-1), and only the root's
// own image when that directory is a broad one (broadDir, R6-4): a shared
// tool the app starts (git.exe, node.exe) is never blocked for everything
// else; it is frozen on a cut and bypass-checked under proxy-only like any
// process the kernel does not cover.
func (g *group) notePaths() {
	if g.seen == nil {
		g.seen = map[string]string{}
	}
	for _, p := range g.procs {
		if p.Image == "" || !g.pathOK[p.ID] || g.argsOnly[p.ID] || g.dropped[p.ID] {
			continue
		}
		if k := strings.ToLower(p.Image); g.seen[k] == "" && blockablePath(p.Image) {
			g.seen[k] = p.Image
		}
	}
}

// installDir is the directory of a tree root's image, lower-cased with a
// trailing separator ("" when unknown).
func installDir(image string) string {
	image = strings.ReplaceAll(image, "/", `\`)
	i := strings.LastIndex(image, `\`)
	if i <= 0 {
		return ""
	}
	return strings.ToLower(image[:i+1])
}

// inDir: image lies in dir (from installDir) or below it.
func inDir(image, dir string) bool {
	return dir != "" && strings.HasPrefix(strings.ToLower(strings.ReplaceAll(image, "/", `\`)), dir)
}

// samePath: a and b name the same file (case-insensitive, either
// separator); an empty path is nobody's.
func samePath(a, b string) bool {
	return a != "" && strings.EqualFold(strings.ReplaceAll(a, "/", `\`), strings.ReplaceAll(b, "/", `\`))
}

// desiredSet is the set for the helper now. Paths in Zatvor's own install
// directory (zatvord, zatvor, xray, the helper) are left out, whether they
// come from the configuration or from a process seen: Zatvor never blocks
// itself (the helper refuses them too).
func (m *Manager) desiredSet() []sysapi.BlockRule {
	ownDir := m.d.Own().InstallDir
	var gs []blockGroup
	for _, g := range m.groups {
		if g.run != nil {
			continue
		}
		paths := slices.DeleteFunc(g.blockPathsOf(), func(p string) bool { return hrules.InDir(p, ownDir) })
		gs = append(gs, blockGroup{ID: g.cfg.ID, Level: m.wantLevel(g), Paths: paths})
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
	case errors.Is(err, sysapi.ErrHelperUnavailable), errors.Is(err, errBlocksLater), errors.Is(err, errBlocksQuitting), errors.Is(err, errBlocksNotYet):
		return cutErrUnavailable
	}
	return cutErrFailed
}

// pushBlocks brings the helper to the desired set (pushSet) and records,
// for every group that should be cut and is not fully, why (cutErr).
func (m *Manager) pushBlocks(now time.Time) error {
	err := m.pushSet(now)
	m.noteCutErrors(err)
	return err
}

// noteCutErrors gives every group that should be cut but is not (fully)
// covered the reason, unless it has one, and clears it once the cut is
// complete again; with no helper installed there is nothing to say (stage
// 2 as before).
func (m *Manager) noteCutErrors(err error) {
	for _, g := range m.groups {
		if g.cutErr != "" && m.cutComplete(g) {
			g.cutErr = ""
		}
	}
	if m.d.Blocker == nil || m.blk.quitting || !m.blk.begun ||
		(!m.helperOK() && m.d.Blocker.Status().State == sysapi.StatusAbsent) {
		return
	}
	if err == nil {
		err = errNotCut
	}
	for _, g := range m.groups {
		if g.run == nil && g.cutErr == "" && m.wantLevel(g) == hrules.LevelCut && !m.cutComplete(g) {
			g.cutErr = cutError(err)
		}
	}
}

// pushSet reads what an earlier run left first (once), sends the set when
// it differs from the confirmed one or that is in doubt, and resets the
// connections of every cut path that was not reset yet. Called with the
// lock held; each call is bounded by helperTimeout.
func (m *Manager) pushSet(now time.Time) error {
	switch {
	case m.blk.quitting:
		return errBlocksQuitting
	case !m.blk.begun:
		return errBlocksNotYet
	case !m.helperOK():
		m.blk.known = false // what it holds when it is back is unknown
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
	if wasKnown := m.blk.known; !wasKnown || !equalBlocks(want, m.blk.last) {
		ctx, cancel := helperCtx()
		err := m.d.Blocker.SetBlocks(ctx, want)
		cancel()
		if err != nil {
			m.blk.known, m.blk.retryAt = false, now.Add(helperRetry)
			m.d.Logf("protect: the helper did not take the block set (%s)", cutError(err))
			return err
		}
		prev := m.blk.last
		m.setLast(want)
		// After a doubt (a failed call, the helper down) nothing the helper
		// held before is trusted: every cut path joins anew.
		m.markResets(prev, !wasKnown)
	}
	return m.resetConns(now)
}

// markResets records, for each blocked group (cut or proxy-only), when
// each path of its block joined: a path that is new to the block (all of
// them for a new level, or when fresh) joins with the set just confirmed,
// at the time it was confirmed; a process of that path is covered only
// after its own connections are reset, unless it started later (D1 step 1,
// cutCovers). Proxy-only resets too: a direct connection opened before it
// would otherwise outlive it.
func (m *Manager) markResets(prev []sysapi.BlockRule, fresh bool) {
	at := m.d.Clock.Now() // after the helper confirmed the set
	for _, g := range m.groups {
		lv := ruleOf(m.blk.last, g.cfg.ID).Level
		if g.run != nil || lv == hrules.LevelNone {
			g.cutSeq, g.cutTime, g.resetSeq, g.unresetAt = nil, nil, nil, nil
			continue
		}
		if fresh || ruleOf(prev, g.cfg.ID).Level != lv || g.cutSeq == nil {
			g.cutSeq, g.cutTime, g.resetSeq = map[string]uint64{}, map[string]time.Time{}, map[sysapi.ProcID]uint64{}
			g.unresetAt = map[sysapi.ProcID]time.Time{}
		}
		cur := m.blk.paths[g.cfg.ID]
		for k := range g.cutSeq {
			if !cur[k] {
				delete(g.cutSeq, k)
				delete(g.cutTime, k)
			}
		}
		for k := range cur {
			if _, ok := g.cutSeq[k]; !ok {
				g.cutSeq[k], g.cutTime[k] = m.blk.seq, at
			}
		}
	}
}

// maxResetPIDs is the most PIDs one ResetConns call takes.
const maxResetPIDs = 4096

// unresetRetry is the pause before a process whose last reset left a
// connection in place (IPv6) is reset again; meanwhile it stays not
// covered (frozen on a cut, bypass-checked under proxy-only).
const unresetRetry = 5 * time.Second

// resetConns resets the TCP connections of every process of a blocked
// group (cut or proxy-only) that its block does not cover yet, when one of
// them has its image in the block (needsReset); each process counts as
// reset only after the call returned and only if the helper reset all of
// its connections (cutCovers).
func (m *Manager) resetConns(now time.Time) error {
	for _, g := range m.groups {
		if g.run != nil || ruleOf(m.blk.last, g.cfg.ID).Level == hrules.LevelNone {
			continue
		}
		gone := func(id sysapi.ProcID) bool {
			return !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return p.ID == id })
		}
		for id := range g.resetSeq {
			if gone(id) {
				delete(g.resetSeq, id)
			}
		}
		for id := range g.unresetAt {
			if gone(id) {
				delete(g.unresetAt, id)
			}
		}
		if !slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return m.needsReset(g, p) }) {
			continue
		}
		var ids []sysapi.ProcID
		var pids []int
		for _, p := range g.procs {
			if p.ID.PID <= 0 || m.cutCovers(g, p) {
				continue
			}
			if at, ok := g.unresetAt[p.ID]; ok && now.Before(at.Add(unresetRetry)) {
				continue // its IPv6 connection was there a moment ago
			}
			if !slices.Contains(pids, p.ID.PID) {
				if len(pids) == maxResetPIDs {
					continue // left uncovered: frozen, and reset on a later scan
				}
				pids = append(pids, p.ID.PID)
			}
			ids = append(ids, p.ID)
		}
		if len(pids) == 0 {
			continue
		}
		ctx, cancel := helperCtx()
		unreset, err := m.d.Blocker.ResetConns(ctx, pids)
		cancel()
		if err != nil {
			m.blk.retryAt = now.Add(helperRetry)
			m.d.Logf("protect: group %q: the helper did not reset its connections (%s)", g.cfg.ID, cutError(err))
			return err
		}
		for _, id := range ids {
			if slices.Contains(unreset, id.PID) {
				g.unresetAt[id] = now
				continue
			}
			delete(g.unresetAt, id)
			g.resetSeq[id] = m.blk.seq
		}
		if len(unreset) > 0 {
			m.d.Logf("protect: group %q: %d processes keep connections that cannot be reset (IPv6); they are not covered yet", g.cfg.ID, len(unreset))
		}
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
	m.setLast(held)
	m.markResets(nil, true) // a held cut is reset again before it covers anything
	for _, g := range m.groups {
		if g.run != nil || ruleOf(held, g.cfg.ID).Level != hrules.LevelCut {
			continue
		}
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
// After a failure nothing counts as covered (levelOf); the processes of a
// group that should be cut freeze on the next scan (applyProcs).
func (m *Manager) syncBlocks(now time.Time) {
	if m.d.Blocker != nil {
		_ = m.pushBlocks(now)
	}
	for _, g := range m.groups {
		m.thawCovered(g, now)
		m.holdPending(g, now)
		m.configureFSM(g)
	}
}

// thawCovered: with OnProblem "block", a process of a suspect group that was
// frozen while its cut was in doubt is resumed once the confirmed cut
// covers it again (its own connections reset, coveredAt); the cut is in
// place, so nothing needs lifting first. What the cut does not cover
// (args-only, outside the paths, not reset) stays frozen. "block+freeze"
// keeps everything frozen, as in stage 2.
func (m *Manager) thawCovered(g *group, now time.Time) {
	if !m.cuts(g) || m.onProblem() != settings.OnProblemBlock || g.fsm.View().State != fsm.StateSuspect {
		return
	}
	var ids []sysapi.ProcID
	for _, id := range m.d.Freezer.Frozen()[g.cfg.ID] {
		i := slices.IndexFunc(g.procs, func(p ptable.Proc) bool { return sameID(p.ID, id) })
		if i >= 0 && m.coveredAt(g, g.procs[i], hrules.LevelCut) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	if err := m.d.Freezer.ResumeOnly(g.cfg.ID, ids...); err != nil {
		m.d.Logf("protect: group %q: resume under the cut: %v", g.cfg.ID, err)
	}
	m.d.Record(history.Event{At: now, Kind: history.KindResumed, Group: g.name(), Apps: g.runningNames(m.cat)})
}

// configureFSM sets g's close timer: with OnProblem "block" and a confirmed
// cut nothing is closed automatically while nothing of the group that the
// cut covers is frozen (D1).
func (m *Manager) configureFSM(g *group) {
	keep := m.p.KeepFrozen || m.blockOnly(g) && !m.frozenCovered(g)
	g.fsm.Configure(m.closeAfter(), keep)
}

// blockOnly: OnProblem "block" and g's cut is confirmed, so only processes
// the cut does not cover are frozen.
func (m *Manager) blockOnly(g *group) bool {
	return m.cuts(g) && m.onProblem() == settings.OnProblemBlock && m.levelOf(g) == hrules.LevelCut
}

// frozenCovered: a process of g that the cut covers now is frozen (a
// fallback freeze from while the cut was in doubt).
func (m *Manager) frozenCovered(g *group) bool {
	return slices.ContainsFunc(m.d.Freezer.Frozen()[g.cfg.ID], func(id sysapi.ProcID) bool {
		i := slices.IndexFunc(g.procs, func(p ptable.Proc) bool { return sameID(p.ID, id) })
		return i >= 0 && m.coveredAt(g, g.procs[i], hrules.LevelCut)
	})
}

// isolate is the fsm Freeze action (D1): cut the network first when the
// helper works and OnProblem allows it; then freeze what the cut does not
// cover (args-only processes, and with "block+freeze" everything). A cut that
// fails for any reason freezes the whole group as in stage 2, and the view
// says why.
func (m *Manager) isolate(g *group, now time.Time) (frozen []sysapi.ProcID, allFailed bool) {
	g.cutErr = ""
	if m.cuts(g) {
		_ = m.pushBlocks(now) // sets cutErr when the cut is not complete
	}
	frozen, allFailed = m.freeze(g, m.freezeTargets(g, now), now)
	m.configureFSM(g)
	return frozen, allFailed
}

// freezeTargets are the processes of a frozen group to freeze now: all of
// them, unless OnProblem is "block"; then every one the confirmed cut does
// not cover (coveredAt), so any doubt freezes.
func (m *Manager) freezeTargets(g *group, now time.Time) []ptable.Proc {
	ts := g.targets(now)
	if m.cuts(g) && m.onProblem() == settings.OnProblemBlock {
		ts = slices.DeleteFunc(ts, func(p ptable.Proc) bool { return m.coveredAt(g, p, hrules.LevelCut) })
	}
	return ts
}

// liftThenResume is the fsm Resume action: the cut is lifted (back to the
// group's base level) before any process of it is resumed. A lift that fails
// leaves the cut; the processes are resumed all the same (the cut only errs
// toward no network) and the next scan tries again.
func (m *Manager) liftThenResume(g *group, now time.Time) {
	if !m.blk.known || m.heldLevel(g) != m.wantLevel(g) {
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
	cut := m.levelOf(g) == hrules.LevelCut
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
// "resume" lifts it, and "close" closes them: politely when the cut covers
// every process of the group (D6; it waits up to 30 s, off the lock), else
// while frozen as in stage 2. With KeepFrozen they stay cut, like frozen
// apps stay frozen; a group with a process that survived the close stays
// cut too, and so does a group whose polite close is still under way.
// "close" first reads the process table afresh, so a process that started
// after the last scan is closed too or keeps the cut; when that read fails
// every cut stays. Every other block is lifted. Only the user's quit calls
// it; the scan loop sends nothing from its start on, and nothing is sent
// after it.
//
// It runs in three phases: quitDecide and quitSettle hold the manager's
// lock (each with its own deferred unlock), the polite closes between them
// wait without it.
func (m *Manager) QuitBlocks() {
	jobs, keeps := m.quitDecide()
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j.closed, j.remaining, j.notAsked, j.err = m.d.Freezer.ClosePolitely(j.g.cfg.ID, j.ids)
		}()
	}
	wg.Wait()
	m.quitSettle(jobs, keeps)
}

// quitPolite is one polite close of QuitBlocks and its outcome.
type quitPolite struct {
	g                           *group
	ids                         []sysapi.ProcID
	closed, remaining, notAsked []sysapi.ProcID
	err                         error
}

// quitDecide is the first phase of QuitBlocks: it decides for each cut
// group whether its cut stays (keeps), closes the groups that close as in
// stage 2, and returns the polite closes to run. From its end on the scan
// loop sends nothing.
func (m *Manager) quitDecide() ([]*quitPolite, map[*group]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.d.Clock.Now()
	policy := settings.NormalizeOnQuit(m.p.OnQuit)
	seen := true // the processes of every group are known as of now
	if policy == settings.OnQuitClose && !m.p.KeepFrozen && slices.ContainsFunc(m.groups, func(g *group) bool {
		return g.run == nil && m.heldLevel(g) == hrules.LevelCut
	}) {
		procs, err := m.d.Table.Snapshot()
		switch {
		case err != nil:
			m.d.Logf("protect: quit: process table: %v; the cut groups stay cut", err)
			seen = false
		case m.adoptPending:
			seen = false // the journal was never adopted: nothing to trust
		default:
			m.lastProcs = procs
			m.applyProcs(now, procs)
		}
	}
	var jobs []*quitPolite
	keeps := map[*group]bool{}
	for _, g := range m.groups {
		if g.run != nil || m.heldLevel(g) != hrules.LevelCut {
			continue
		}
		keep := policy == settings.OnQuitKeep || g.closing // D6: never lifted while a polite close waits
		if policy == settings.OnQuitClose && !keep {
			switch {
			case m.p.KeepFrozen || !seen:
				keep = true
			case m.politeOK(g):
				ids := g.politeIDs()
				g.closing = true
				g.closed = addIDs(g.closed, ids...)
				jobs = append(jobs, &quitPolite{g: g, ids: ids})
				continue // decided by its outcome
			default:
				m.freeze(g, g.targets(now), now)
				frozen := m.d.Freezer.Frozen()[g.cfg.ID]
				// A process that is not frozen is not terminated: it would
				// run on with its network back.
				survivor := slices.ContainsFunc(g.procs, func(p ptable.Proc) bool {
					return !slices.ContainsFunc(frozen, func(id sysapi.ProcID) bool { return sameID(id, p.ID) })
				})
				if _, err := m.d.Freezer.Close(g.cfg.ID); err != nil {
					m.d.Logf("protect: quit: close group: %v", err)
					survivor = true
				}
				if survivor || len(m.d.Freezer.Frozen()[g.cfg.ID]) > 0 {
					keep = true // what did not close stays cut
				}
			}
		}
		keeps[g] = keep
	}
	// From here on the scan loop sends nothing: the helper keeps the set it
	// holds while the polite closes wait.
	m.blk.quitting = true
	return jobs, keeps
}

// quitSettle is the last phase of QuitBlocks: it takes the outcome of the
// polite closes and sends the blocks that stay.
func (m *Manager) quitSettle(jobs []*quitPolite, keeps map[*group]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range jobs {
		j.g.closing = false
		if j.err != nil {
			m.d.Logf("protect: quit: polite close: %v", j.err)
		}
		m.notAsked(j.g, j.notAsked)
		j.g.closed = addIDs(addIDs(j.g.closed, j.closed...), j.remaining...)
		j.g.pending = slices.Clone(j.remaining)
		// What did not close, or was not asked, stays cut.
		keeps[j.g] = len(j.remaining) > 0 || len(j.notAsked) > 0 || j.err != nil
	}
	var final []sysapi.BlockRule
	for _, g := range m.groups {
		if keeps[g] && m.heldLevel(g) == hrules.LevelCut {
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
			m.setLast(final)
		}
		cancel()
	}
}

// broadDir (ruling R6-4): dir (from installDir) is a folder that holds
// unrelated programs, so a tree root lying directly in it says nothing
// about its children: a drive or share root, the program files folders,
// the user's profile, AppData, temp and Users folders, WindowsApps, or
// Windows itself or anything below it. Missing variables fall back to
// C:\Users and C:\Windows.
func broadDir(dir string, env func(string) string) bool {
	norm := func(v string) string {
		v = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(v, "/", `\`)))
		switch {
		case strings.HasPrefix(v, `\\?\unc\`):
			v = `\\` + v[len(`\\?\unc\`):]
		case strings.HasPrefix(v, `\\?\`), strings.HasPrefix(v, `\\.\`):
			v = v[4:]
		}
		if v != "" && !strings.HasSuffix(v, `\`) {
			v += `\`
		}
		return v
	}
	d := norm(dir)
	if len(d) == 3 && d[1] == ':' && d[2] == '\\' {
		return true // a drive root
	}
	if strings.HasPrefix(d, `\\`) && len(strings.Split(strings.Trim(d, `\`), `\`)) <= 2 {
		return true // a share root
	}
	exact := []string{}
	for _, k := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "TEMP", "TMP"} {
		if v := norm(env(k)); v != "" {
			exact = append(exact, v)
		}
	}
	if up := norm(env("USERPROFILE")); up != "" {
		exact = append(exact, installDir(strings.TrimSuffix(up, `\`))) // the Users folder
	}
	sys := env("SystemDrive")
	if sys == "" {
		sys = "C:"
	}
	exact = append(exact, norm(sys+`\Users`))
	if pf := norm(env("ProgramFiles")); pf != "" {
		exact = append(exact, pf+`windowsapps\`)
	}
	if slices.Contains(exact, d) {
		return true
	}
	win := []string{norm(env("WINDIR")), norm(env("SystemRoot"))}
	if win[0] == "" && win[1] == "" {
		win = []string{norm(sys + `\Windows`)}
	}
	return slices.ContainsFunc(win, func(w string) bool { return w != "" && strings.HasPrefix(d, w) })
}
