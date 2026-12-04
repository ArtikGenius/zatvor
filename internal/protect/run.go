package protect

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ArtikGenius/zatvor/internal/atomicfile"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/protect/match"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Error codes of "zatvor run".
const (
	// CodeRunNotAllowed: a command cannot be protected right now (protection
	// off, paused or on a trusted network, no such group, or no tunnel).
	CodeRunNotAllowed = "run_not_allowed"
	// CodeBadRun: the process to register is not a verified child of the
	// registering CLI (or the process table cannot say).
	CodeBadRun = "bad_run"
)

// RunsFile is the file of live run groups in the data directory (T11-3).
const RunsFile = "runs.json"

// runRecordKeep is how long the outcome of a finished run stays readable
// (the CLI reads it right after its child exits).
const runRecordKeep = 10 * time.Minute

// RunDecision answers "may this command run protected now?".
type RunDecision struct {
	Allowed bool `json:"allowed"`
	// Reason is a stable code when not allowed: protection_off,
	// protection_paused, trusted_network, no_group, tunnel_only_needs_tunnel.
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"` // one English line
	// Pending: not allowed only because the address is not verified yet
	// (no current verdict); asking again after a probe round can allow it.
	Pending bool `json:"pending,omitempty"`
}

// RunSpec registers a started command as an ad-hoc group (Task 11).
type RunSpec struct {
	// Group is the name or id of a configured group whose rule applies;
	// empty: "only through the Zatvor tunnel".
	Group string
	// Command is shown as the app's name (its base name is used).
	Command string
	// Root is the started process; CLI the "zatvor run" that started it.
	// Both are verified against the process table: Root must be a child of
	// CLI and both creation times must match.
	Root, CLI sysapi.ProcID
}

// RunHandle names the registered run.
type RunHandle struct {
	ID    string `json:"id"`
	Group string `json:"group"` // the ad-hoc group id, "run:<id>"
}

// RunStatus is what the CLI reads after its child exits.
type RunStatus struct {
	ID string `json:"id"`
	// Done: the group no longer holds a live process (it was removed).
	Done bool `json:"done"`
	// Closed: the daemon closed the run's processes in freeze (exit 75).
	Closed bool      `json:"closed"`
	State  fsm.State `json:"state,omitempty"`
}

// runState is the ad-hoc part of a group: the process tree it holds and the
// CLI it watches.
type runState struct {
	rec *runRec
	cli sysapi.ProcID
	// ref is the configured group whose rule it follows ("" : tunnel only).
	ref string
	// tracked is every process the run has seen (exited ones too, for a
	// while), so a child of an intermediate that died between two scans is
	// still adopted (T11-6).
	tracked []match.Seen
	seen    bool // a member was seen alive
	// holds are the handles on live tracked processes (T11-8); noHold are
	// the ones that could not be opened (not tried again).
	holds  map[sysapi.ProcID]*heldProc
	noHold map[sysapi.ProcID]bool
}

// heldProc is a tracked process the daemon holds a handle on. noticed is
// the scan that found it exited; the handle is released at the next one,
// after the orphans it left were collected.
type heldProc struct {
	h       ProcHold
	exitAt  time.Time
	noticed time.Time
}

type runRec struct {
	id     string
	closed bool
	done   bool
	doneAt time.Time
}

// runTrackedKeep is how long an exited process stays tracked.
const runTrackedKeep = 30 * time.Second

// maxTracked bounds the tracked list of one run.
const maxTracked = 4096

// RunCheck says whether a command may run protected with this group now. A
// pending answer (the address is not verified yet) makes the manager probe
// the group, so asking again after a moment can say yes.
func (m *Manager) RunCheck(group string) RunDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, _, d := m.runRule(group, m.d.Clock.Now())
	if d.Pending {
		m.poke()
	}
	return d
}

// runRule picks the rule an ad-hoc group gets, or why it cannot be had. The
// rule's verdict must be ok now (T11-2): a named group needs a current ok
// verdict of its own; without a group the tunnel check must be ok.
func (m *Manager) runRule(group string, now time.Time) (settings.Rule, string, RunDecision) {
	no := func(code, msg string) (settings.Rule, string, RunDecision) {
		return settings.Rule{}, "", RunDecision{Reason: code, Message: msg}
	}
	switch {
	case !m.p.Enabled:
		return no("protection_off", "app protection is off")
	case !m.pausedUntil.IsZero():
		return no("protection_paused", "app protection is paused")
	case m.trusted:
		return no("trusted_network", "this network is trusted: protection stands down")
	}
	if group = strings.TrimSpace(group); group != "" {
		var gc *settings.Group
		for i := range m.p.Groups {
			if m.p.Groups[i].ID == group || strings.EqualFold(m.p.Groups[i].Name, group) {
				gc = &m.p.Groups[i]
				break
			}
		}
		if gc == nil {
			return no("no_group", "no such protection group")
		}
		g := m.find(gc.ID)
		if g == nil {
			return no("no_group", "no such protection group")
		}
		switch g.currentVerdict() {
		case rules.OK:
			return gc.Rule, gc.ID, RunDecision{Allowed: true}
		case rules.Bad:
			return no("exit_not_allowed", "the exit address is not allowed for this group right now")
		}
		m.wantGroup(g, now)
		_, _, d := no("address_unverified", "the exit address is not verified yet")
		d.Pending = true
		return settings.Rule{}, "", d
	}
	if m.p.Mode != settings.ModeTunnel || !m.engKnown || !m.engUp {
		return no("tunnel_only_needs_tunnel", "without --group the command runs only through the Zatvor tunnel, which is not connected")
	}
	switch m.eng.Check.Status {
	case engine.OK:
		return settings.Rule{TunnelOnly: true}, "", RunDecision{Allowed: true}
	case engine.Bad:
		return no("exit_not_allowed", "the tunnel check is bad: traffic does not go through Zatvor")
	}
	_, _, d := no("address_unverified", "the tunnel check has not confirmed the exit address yet")
	d.Pending = true
	return settings.Rule{}, "", d
}

// wantGroup asks for a probe round of g alone, also when it is idle.
func (m *Manager) wantGroup(g *group, now time.Time) {
	m.wantGroups[g.cfg.ID] = true
}

// currentVerdict is g's verdict of the current generation ("" when none).
func (g *group) currentVerdict() rules.Verdict {
	if g.verdict == "" || g.verdictGen != g.fsm.View().Gen {
		return ""
	}
	return g.verdict
}

// StartRun registers the command the CLI started as an ad-hoc group
// "run:<id>" (not persisted) and protects its process tree like any group.
// Registration is synchronous: when it returns, the group has seen the
// process and, if its state calls for it, frozen it, so the CLI can resume
// a process it started suspended (T11-1) without an unprotected window.
func (m *Manager) StartRun(spec RunSpec) (RunHandle, error) {
	bad := func(msg string) (RunHandle, error) { return RunHandle{}, &Error{CodeBadRun, msg} }
	m.mu.Lock()
	defer m.mu.Unlock()
	// Read under the lock, as scan does: nothing older is ever applied.
	procs, err := m.d.Table.Snapshot()
	if err != nil {
		return bad("the process table cannot be read")
	}
	rootP, _, ok := runProcs(procs, spec)
	if !ok {
		return bad("the process is not a running child of the registering command")
	}
	if m.d.Own().IsOwn(rootP) {
		return bad("the process is one of Zatvor's own")
	}
	now := m.d.Clock.Now()
	rule, ref, dec := m.runRule(spec.Group, now)
	if !dec.Allowed {
		return RunHandle{}, &Error{CodeRunNotAllowed, dec.Message}
	}
	id := m.newRunID()
	app := settings.AppRef{Exe: runName(spec.Command)}
	gc := settings.Group{ID: "run:" + id, Name: "run: " + app.Exe, Apps: []settings.AppRef{app}, Rule: rule}
	g := m.newGroup(gc, now)
	rec := &runRec{id: id}
	g.run = &runState{rec: rec, cli: spec.CLI, ref: ref, tracked: []match.Seen{{ID: spec.Root, At: now}}}
	m.groups = append(m.groups, g)
	m.runs[id] = rec
	m.lastProcs = procs
	m.applyProcs(now, procs)
	// Only the new group needs evidence; the others keep their cadence (M6).
	m.wantGroups[gc.ID] = true
	m.nextScan = now
	m.saveRuns(now, true)
	m.changed()
	return RunHandle{ID: id, Group: gc.ID}, nil
}

// newRunID is a fresh id that no known run uses.
func (m *Manager) newRunID() string {
	for {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		if id := hex.EncodeToString(b); m.runs[id] == nil {
			return id
		}
	}
}

// runProcs finds the run's root and CLI in a snapshot, verified by PID and
// creation time, the root being a child of the CLI.
func runProcs(procs []ptable.Proc, spec RunSpec) (root, cli ptable.Proc, ok bool) {
	if spec.Root.Created.IsZero() || spec.CLI.Created.IsZero() {
		return root, cli, false
	}
	for _, p := range procs {
		switch {
		case p.ID.PID == spec.Root.PID && p.ID.Created.Equal(spec.Root.Created):
			root = p
		case p.ID.PID == spec.CLI.PID && p.ID.Created.Equal(spec.CLI.Created):
			cli = p
		}
	}
	return root, cli, root.ID.PID != 0 && cli.ID.PID != 0 && root.PPID == cli.ID.PID
}

// RunStatus is the outcome of a run; ErrNoGroup when the id is unknown (or
// older than runRecordKeep after it finished).
func (m *Manager) RunStatus(id string) (RunStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.runs[id]
	if rec == nil {
		return RunStatus{}, ErrNoGroup
	}
	st := RunStatus{ID: id, Done: rec.done, Closed: rec.closed}
	if g := m.find("run:" + id); g != nil {
		st.State = g.fsm.View().State
	}
	return st, nil
}

// holdRuns follows every run's tree in procs: it updates what each has
// tracked and returns the processes of all runs (own ones included), which
// the configured groups must not match (T11-4: a run tree belongs to its run
// group only).
func (m *Manager) holdRuns(now time.Time, procs []ptable.Proc, own match.Own) (trees map[*group][]ptable.Proc, claimed map[int]bool) {
	claimed = map[int]bool{}
	for _, g := range m.groups {
		if g.run == nil {
			continue
		}
		if trees == nil {
			trees = map[*group][]ptable.Proc{}
		}
		exited := m.syncHolds(g, now, procs)
		for _, p := range match.Held(procs, g.run.tracked, exited, match.Own{}) {
			claimed[p.ID.PID] = true
		}
		tree := match.Held(procs, g.run.tracked, exited, own)
		trees[g] = tree
		if len(tree) > 0 {
			g.run.seen = true
		}
		m.track(g, now, procs, tree)
		m.openHolds(g, procs)
	}
	return trees, claimed
}

// syncHolds notices the exits of held processes, releases the handles of
// the ones noticed at an earlier scan, and returns the exited ones whose
// orphans this scan collects (T11-8).
func (m *Manager) syncHolds(g *group, now time.Time, procs []ptable.Proc) []match.Exit {
	var out []match.Exit
	for id, hp := range g.run.holds {
		switch {
		case hp.noticed.IsZero():
			// Noticed only once the snapshot too has lost the process, so
			// its orphans are collected from the same view (T11-11).
			if !slices.ContainsFunc(procs, func(p ptable.Proc) bool { return sameID(p.ID, id) }) {
				if at, ex := hp.h.Exited(); ex {
					hp.exitAt, hp.noticed = at, now
				}
			}
		case hp.noticed.Before(now):
			hp.h.Close()
			delete(g.run.holds, id)
			continue
		}
		if !hp.noticed.IsZero() && !hp.exitAt.IsZero() {
			out = append(out, match.Exit{ID: id, At: hp.exitAt})
		}
	}
	return out
}

// openHolds holds every live tracked process, so its PID stays its own.
func (m *Manager) openHolds(g *group, procs []ptable.Proc) {
	for _, s := range g.run.tracked {
		if g.run.holds[s.ID] != nil || g.run.noHold[s.ID] || m.d.Hold == nil {
			continue
		}
		if !slices.ContainsFunc(procs, func(p ptable.Proc) bool { return sameID(p.ID, s.ID) }) {
			continue
		}
		h, err := m.d.Hold(s.ID)
		if err != nil {
			if g.run.noHold == nil {
				g.run.noHold = map[sysapi.ProcID]bool{}
			}
			g.run.noHold[s.ID] = true
			continue
		}
		if g.run.holds == nil {
			g.run.holds = map[sysapi.ProcID]*heldProc{}
		}
		g.run.holds[s.ID] = &heldProc{h: h}
	}
}

// closeHolds releases every handle of g.
func (g *group) closeHolds() {
	for id, hp := range g.run.holds {
		hp.h.Close()
		delete(g.run.holds, id)
	}
}

// track refreshes the tracked list of g: the tree's processes were seen now,
// exited ones are forgotten after runTrackedKeep. Past maxTracked only
// exited ones are dropped (oldest first); a live one never is.
func (m *Manager) track(g *group, now time.Time, procs []ptable.Proc, tree []ptable.Proc) {
	changed := false
	for _, p := range tree {
		i := slices.IndexFunc(g.run.tracked, func(s match.Seen) bool { return sameID(s.ID, p.ID) })
		if i < 0 {
			g.run.tracked = append(g.run.tracked, match.Seen{ID: p.ID, At: now})
			changed = true
			continue
		}
		g.run.tracked[i].At = now
	}
	before := len(g.run.tracked)
	alive := func(s match.Seen) bool {
		return slices.ContainsFunc(procs, func(p ptable.Proc) bool { return sameID(p.ID, s.ID) })
	}
	drop := func(s match.Seen) { delete(g.run.noHold, s.ID) }
	g.run.tracked = slices.DeleteFunc(g.run.tracked, func(s match.Seen) bool {
		if !alive(s) && now.Sub(s.At) > runTrackedKeep && g.run.holds[s.ID] == nil {
			drop(s)
			return true
		}
		return false
	})
	if over := len(g.run.tracked) - maxTracked; over > 0 {
		g.run.tracked = slices.DeleteFunc(g.run.tracked, func(s match.Seen) bool {
			if over > 0 && !alive(s) && g.run.holds[s.ID] == nil {
				over--
				drop(s)
				return true
			}
			return false
		})
	}
	if changed || len(g.run.tracked) != before {
		m.runsDirty = true
	}
}

// finishRuns removes the run groups that are over: no live tracked process
// is left (they exited, or were closed in freeze). The CLI does not matter
// (T11-10): a group whose CLI vanished keeps protecting what still runs, and
// the automaton alone decides about a frozen one (resumed only by an ok
// verdict, closed by its timer otherwise).
func (m *Manager) finishRuns(now time.Time, procs []ptable.Proc) {
	var done []*group
	for _, g := range m.groups {
		if g.run != nil && g.run.seen && len(g.procs) == 0 {
			done = append(done, g)
		}
	}
	for _, g := range done {
		m.resume(g, g.cfg.ID, now)
		g.closeHolds()
		g.run.rec.done, g.run.rec.doneAt = true, now
	}
	if len(done) > 0 {
		m.groups = slices.DeleteFunc(m.groups, func(g *group) bool { return slices.Contains(done, g) })
	}
	m.saveRuns(now, len(done) > 0)
}

// pruneRuns forgets the outcomes that nobody read in time.
func (m *Manager) pruneRuns(now time.Time) {
	for id, rec := range m.runs {
		if rec.done && now.Sub(rec.doneAt) > runRecordKeep {
			delete(m.runs, id)
		}
	}
}

func runName(cmd string) string {
	cmd = strings.ReplaceAll(cmd, `\`, "/")
	if n := cmd[strings.LastIndexByte(cmd, '/')+1:]; n != "" {
		return filepath.Base(n)
	}
	return "command"
}

// runFile is one run in runs.json (T11-3).
type runFile struct {
	ID      string         `json:"id"`
	Group   settings.Group `json:"group"`
	Ref     string         `json:"ref,omitempty"`
	CLI     sysapi.ProcID  `json:"cli"`
	Closed  bool           `json:"closed,omitempty"`
	Tracked []match.Seen   `json:"tracked"`
}

// saveRuns writes the live run groups to RunsPath, at once when force,
// else at most once a second.
func (m *Manager) saveRuns(now time.Time, force bool) {
	if m.d.RunsPath == "" || !(force || m.runsDirty && now.Sub(m.runsSaved) >= time.Second) {
		return
	}
	m.runsDirty, m.runsSaved = false, now
	doc := []runFile{}
	for _, g := range m.groups {
		if g.run != nil {
			doc = append(doc, runFile{ID: g.run.rec.id, Group: g.cfg, Ref: g.run.ref, CLI: g.run.cli,
				Closed: g.run.rec.closed, Tracked: g.run.tracked})
		}
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.MkdirAll(filepath.Dir(m.d.RunsPath), 0o700); err == nil {
		if err = atomicfile.Write(m.d.RunsPath, b, 0o600); err == nil {
			return
		}
	}
	m.d.Logf("protect: cannot save %s", RunsFile)
}

// loadRuns restores the runs of the previous daemon before Adopt, so what
// they froze stays frozen under its own group until a fresh ok verdict
// (never resumed because the daemon restarted), and runs that were not
// frozen stay protected while their CLI waits.
func (m *Manager) loadRuns(now time.Time) {
	if m.d.RunsPath == "" {
		return
	}
	b, err := os.ReadFile(m.d.RunsPath)
	if err != nil {
		return
	}
	var doc []runFile
	if json.Unmarshal(b, &doc) != nil {
		m.d.Logf("protect: %s is damaged; ignored", RunsFile)
		return
	}
	for _, f := range doc {
		if f.ID == "" || m.runs[f.ID] != nil || len(f.Tracked) == 0 {
			continue
		}
		g := m.newGroup(f.Group, now)
		rec := &runRec{id: f.ID, closed: f.Closed}
		g.run = &runState{rec: rec, cli: f.CLI, ref: f.Ref, tracked: f.Tracked, seen: true}
		m.groups = append(m.groups, g)
		m.runs[f.ID] = rec
	}
}

// adoptLostRun takes over the frozen processes of a run whose record is
// lost (runs.json missing or damaged) into an orphan run group: it is shown
// in the View, stays frozen under the normal automaton (an empty rule allows
// nothing, so no verdict resumes it), and is closed after the close timer
// unless "keep frozen" is set (T11-10).
func (m *Manager) adoptLostRun(now time.Time, id string, ids []sysapi.ProcID) {
	gc := settings.Group{ID: id, Name: "run: (record lost)", Apps: []settings.AppRef{{Exe: "run"}}}
	g := m.newGroup(gc, now)
	rec := &runRec{id: strings.TrimPrefix(id, "run:")}
	g.run = &runState{rec: rec, seen: true}
	for _, p := range ids {
		g.run.tracked = append(g.run.tracked, match.Seen{ID: p, At: now})
	}
	m.groups = append(m.groups, g)
	m.runs[rec.id] = rec
	m.d.Logf("protect: run %s has no record; its frozen processes are held in an orphan group", rec.id)
	m.saveRuns(now, true)
}
