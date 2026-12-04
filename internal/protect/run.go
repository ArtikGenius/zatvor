package protect

import (
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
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

// runState is the ad-hoc part of a group: the process tree it follows and
// the CLI it watches.
type runState struct {
	rec     *runRec
	cli     sysapi.ProcID
	members []sysapi.ProcID // tree of the last scan (root, then descendants)
	seen    bool            // a member was seen alive
}

type runRec struct {
	id     string
	closed bool
	done   bool
	doneAt time.Time
}

// RunCheck says whether a command may run protected with this group now.
func (m *Manager) RunCheck(group string) RunDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, d := m.runRule(group)
	return d
}

// runRule picks the rule an ad-hoc group gets, or why it cannot be had.
func (m *Manager) runRule(group string) (settings.Rule, RunDecision) {
	no := func(code, msg string) (settings.Rule, RunDecision) {
		return settings.Rule{}, RunDecision{Reason: code, Message: msg}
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
		for _, gc := range m.p.Groups {
			if gc.ID == group || strings.EqualFold(gc.Name, group) {
				return gc.Rule, RunDecision{Allowed: true}
			}
		}
		return no("no_group", "no such protection group")
	}
	if m.p.Mode != settings.ModeTunnel || !m.engKnown || !m.engUp {
		return no("tunnel_only_needs_tunnel", "without --group the command runs only through the Zatvor tunnel, which is not connected")
	}
	return settings.Rule{TunnelOnly: true}, RunDecision{Allowed: true}
}

// StartRun registers the command the CLI started as an ad-hoc group
// "run:<id>" (not persisted) and protects its process tree like any group.
// Registration is synchronous: when it returns, the group has seen the
// process and, if its state calls for it, frozen it, so the CLI can resume
// a process it started suspended (T11-1) without an unprotected window.
func (m *Manager) StartRun(spec RunSpec) (RunHandle, error) {
	bad := func(msg string) (RunHandle, error) { return RunHandle{}, &Error{CodeBadRun, msg} }
	procs, err := m.d.Table.Snapshot()
	if err != nil {
		return bad("the process table cannot be read")
	}
	rootP, _, ok := runProcs(procs, spec)
	if !ok {
		return bad("the process is not a running child of the registering command")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.d.Own().IsOwn(rootP) {
		return bad("the process is one of Zatvor's own")
	}
	rule, dec := m.runRule(spec.Group)
	if !dec.Allowed {
		return RunHandle{}, &Error{CodeRunNotAllowed, dec.Message}
	}
	now := m.d.Clock.Now()
	id := newRunID()
	app := settings.AppRef{Exe: runName(spec.Command)}
	gc := settings.Group{ID: "run:" + id, Name: "run: " + app.Exe, Apps: []settings.AppRef{app}, Rule: rule}
	g := m.newGroup(gc, now)
	rec := &runRec{id: id}
	g.run = &runState{rec: rec, cli: spec.CLI, members: []sysapi.ProcID{spec.Root}}
	m.groups = append(m.groups, g)
	m.runs[id] = rec
	m.lastProcs = procs
	m.applyProcs(now, procs)
	m.routeDue, m.wantProbe, m.nextScan = true, true, now
	m.changed()
	return RunHandle{ID: id, Group: gc.ID}, nil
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

// finishRuns removes the run groups that are over: no live process
// (gone, or closed in freeze), or the CLI is gone and the group is not
// frozen. A frozen group whose CLI vanished is left to the automaton: it
// is resumed only by an ok verdict, and closed by its timer otherwise, never
// resumed just because the CLI is gone.
func (m *Manager) finishRuns(now time.Time, procs []ptable.Proc) {
	var done []*group
	for _, g := range m.groups {
		if g.run == nil {
			continue
		}
		cliGone := !slices.ContainsFunc(procs, func(p ptable.Proc) bool { return sameID(p.ID, g.run.cli) })
		st := g.fsm.View().State
		frozen := st == fsm.StateSuspect || st == fsm.StateClosed
		if g.run.seen && len(g.procs) == 0 || cliGone && !frozen {
			done = append(done, g)
		}
	}
	for _, g := range done {
		m.resume(g, g.cfg.ID, now)
		g.run.rec.done, g.run.rec.doneAt = true, now
	}
	if len(done) > 0 {
		m.groups = slices.DeleteFunc(m.groups, func(g *group) bool { return slices.Contains(done, g) })
	}
}

// pruneRuns forgets the outcomes that nobody read in time.
func (m *Manager) pruneRuns(now time.Time) {
	for id, rec := range m.runs {
		if rec.done && now.Sub(rec.doneAt) > runRecordKeep {
			delete(m.runs, id)
		}
	}
}

func newRunID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func runName(cmd string) string {
	cmd = strings.ReplaceAll(cmd, `\`, "/")
	if n := cmd[strings.LastIndexByte(cmd, '/')+1:]; n != "" {
		return filepath.Base(n)
	}
	return "command"
}
