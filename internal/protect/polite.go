package protect

import (
	"slices"
	"time"

	hrules "github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Polite close (D6). A group whose network the confirmed cut holds
// completely (politeOK: every process of it covered) is closed the way a user would close it: the
// freezer resumes what it froze, WM_CLOSE goes to every visible top-level
// window, and up to 30 s pass for the processes to exit. Nothing is
// terminated afterwards: a process that waits on a "save?" prompt stays
// running with its network cut, and the view says so (close_pending).
// Without a complete cut the close is the stage 2 one (terminate while
// frozen).
//
// The wait runs in its own goroutine, off the manager's lock; the outcome
// comes back under the lock (politeDone). While it runs the group keeps
// its cut whatever happens (wantLevel), and another Close of the group
// waits for it (closeAgain).

// closeGroup is the fsm Close action.
func (m *Manager) closeGroup(g *group, now time.Time) {
	if g.closing {
		g.closeAgain = true // one close at a time; this one follows it
		return
	}
	if m.politeOK(g) {
		m.closePolitely(g, now)
		return
	}
	if m.cuts(g) {
		// Part of the group is not under the cut (or the cut is in doubt):
		// the stage 2 close, terminate while frozen, never resumed first.
		m.freeze(g, g.targets(now), now)
	}
	g.closed = append(g.closed, m.d.Freezer.Frozen()[g.cfg.ID]...)
	n, err := m.d.Freezer.Close(g.cfg.ID)
	if err != nil {
		m.d.Logf("protect: close group: %v", err)
	}
	if g.run != nil && n > 0 {
		g.run.rec.closed = true // "zatvor run" exits 75
		m.saveRuns(now, true)   // a restart before the CLI reads it keeps it
	}
	if names := g.runningNames(m.cat); n > 0 && len(names) > 0 {
		m.d.Record(history.Event{At: now, Kind: history.KindClosed, Group: g.name(), Apps: names, Reason: g.fsm.View().Reason})
	}
}

// politeOK: g is closed politely. Its cut is complete (cutComplete) and
// covers every one of its processes (coveredAt), so none of them has a
// network while it is resumed to answer WM_CLOSE: not one matched by its
// command line only, nor one whose image is outside the cut's paths (those
// are frozen instead, and a group with one is closed as in stage 2).
func (m *Manager) politeOK(g *group) bool {
	return m.cuts(g) && m.cutComplete(g) && len(g.procs) > 0 &&
		!slices.ContainsFunc(g.procs, func(p ptable.Proc) bool { return !m.coveredAt(g, p, hrules.LevelCut) })
}

// politeIDs are the processes a polite close of g asks: every process of
// the group now (an earlier close's leftovers too).
func (g *group) politeIDs() []sysapi.ProcID {
	ids := make([]sysapi.ProcID, 0, len(g.procs))
	for _, p := range g.procs {
		ids = append(ids, p.ID)
	}
	return ids
}

// closePolitely starts the polite close of g. Its processes join g.closed
// at once: they are never frozen or counted as a new run again, whatever
// the close's outcome.
func (m *Manager) closePolitely(g *group, now time.Time) {
	ids := g.politeIDs()
	g.closing, g.closeAgain, g.pending = true, false, nil
	g.closed = addIDs(g.closed, ids...)
	names, reason := g.runningNames(m.cat), g.fsm.View().Reason
	m.d.Logf("protect: group %q: asking %d processes to close", g.cfg.ID, len(ids))
	go func() {
		closed, remaining, notAsked, err := m.d.Freezer.ClosePolitely(g.cfg.ID, ids)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.politeDone(g, closed, remaining, notAsked, err, names, reason)
	}()
}

// politeDone takes the outcome of g's polite close (with the lock held).
// What remains stays running and cut (g.pending); a Close that came in the
// meantime runs now.
func (m *Manager) politeDone(g *group, closed, remaining, notAsked []sysapi.ProcID, err error, names []string, reason string) {
	g.closing = false
	if !slices.Contains(m.groups, g) {
		return // the group was removed meanwhile
	}
	now := m.d.Clock.Now()
	if err != nil {
		m.d.Logf("protect: group %q: polite close: %v", g.cfg.ID, err)
	}
	m.notAsked(g, notAsked)
	g.closed = addIDs(g.closed, closed...)
	g.closed = addIDs(g.closed, remaining...)
	g.pending = slices.Clone(remaining)
	if len(remaining) > 0 {
		m.d.Logf("protect: group %q: %d processes did not close; they stay cut", g.cfg.ID, len(remaining))
	}
	if len(closed) > 0 && len(names) > 0 {
		m.d.Record(history.Event{At: now, Kind: history.KindClosed, Group: g.name(), Apps: names, Reason: reason})
	}
	if st := g.fsm.View().State; st != fsm.StateClosed && st != fsm.StateSuspect {
		m.endPending(g) // a fresh ok verdict came while it waited
	}
	if g.closeAgain {
		g.closeAgain = false
		m.closeGroup(g, now)
	}
	m.changed()
}

// notAsked takes back what a polite close of g did not ask (its resume
// failed, or its entry is held): it stays frozen and cut, leaves g.closed
// and so is not shown as asked, and the group's automaton owns it again
// (the next close tries it once more).
func (m *Manager) notAsked(g *group, ids []sysapi.ProcID) {
	if len(ids) == 0 {
		return
	}
	m.d.Logf("protect: group %q: %d processes could not be resumed to be asked to close; they stay frozen", g.cfg.ID, len(ids))
	g.closed = slices.DeleteFunc(g.closed, func(id sysapi.ProcID) bool {
		return slices.ContainsFunc(ids, func(x sysapi.ProcID) bool { return sameID(x, id) })
	})
}

// addIDs adds the ids that to does not hold yet.
func addIDs(to []sysapi.ProcID, ids ...sysapi.ProcID) []sysapi.ProcID {
	for _, id := range ids {
		if !slices.ContainsFunc(to, func(x sysapi.ProcID) bool { return sameID(x, id) }) {
			to = append(to, id)
		}
	}
	return to
}

// isPending: id is one a polite close of g left running.
func (g *group) isPending(id sysapi.ProcID) bool {
	return slices.ContainsFunc(g.pending, func(x sysapi.ProcID) bool { return sameID(x, id) })
}

// holdPending keeps what a polite close left running (g.pending) under the
// cut, fail closed: while the confirmed cut does not cover one of them (the
// helper failed or stopped) it is frozen, marked pending in the journal so
// that it is never terminated, and it is resumed once the cut covers it
// again. Only while the group is closed or suspect; what leaves
// that episode is settled by endPending.
func (m *Manager) holdPending(g *group, now time.Time) {
	if len(g.pending) == 0 || g.closing {
		return
	}
	if st := g.fsm.View().State; st != fsm.StateClosed && st != fsm.StateSuspect {
		return
	}
	frozen := m.d.Freezer.Frozen()[g.cfg.ID]
	isFrozen := func(id sysapi.ProcID) bool {
		return slices.ContainsFunc(frozen, func(x sysapi.ProcID) bool { return sameID(x, id) })
	}
	var freeze []ptable.Proc
	var thaw []sysapi.ProcID
	for _, p := range g.procs {
		if !g.isPending(p.ID) {
			continue
		}
		switch covered := m.coveredAt(g, p, hrules.LevelCut); {
		case !covered && !isFrozen(p.ID):
			freeze = append(freeze, p)
		case covered && isFrozen(p.ID):
			thaw = append(thaw, p.ID)
		}
	}
	if len(freeze) > 0 {
		m.d.Logf("protect: group %q: the cut no longer covers what did not close; frozen", g.cfg.ID)
		// Marked pending in the journal: it was asked to close, so no
		// terminate (a later close, a quit, a give-up) ever touches it (D6).
		m.freezeWith(m.d.Freezer.FreezePending, g, freeze, now)
	}
	if len(thaw) > 0 {
		if err := m.d.Freezer.ResumeOnly(g.cfg.ID, thaw...); err != nil {
			m.d.Logf("protect: group %q: resume under the cut: %v", g.cfg.ID, err)
		}
	}
}

// endPending: the episode of g's polite close is over (the group left
// closed and suspect): what it left running is an ordinary process of the
// group again, frozen only by a later problem; one that holdPending froze
// is resumed.
func (m *Manager) endPending(g *group) {
	if len(g.pending) == 0 {
		return
	}
	g.closed = slices.DeleteFunc(g.closed, g.isPending)
	if err := m.d.Freezer.ResumeOnly(g.cfg.ID, g.pending...); err != nil {
		m.d.Logf("protect: group %q: resume what a polite close left: %v", g.cfg.ID, err)
	}
	g.pending = nil
}
