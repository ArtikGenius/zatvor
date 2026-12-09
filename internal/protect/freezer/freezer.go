// Package freezer freezes, resumes and closes the process trees of protected
// groups, and keeps a journal of what it froze so a crash never leaves a
// frozen process nobody knows about.
//
// Every action goes through sysapi.ProcessControl (the Recorder in safe
// mode), which re-checks the ProcID's creation time on the handle it acts
// through. The freezer acts only on processes it is given (a matched rule's
// tree) and, for Resume and Close, only on the ProcIDs its own journal
// holds: the processes it suspended itself.
//
// The journal (JournalFile, written with atomicfile) holds one entry per
// frozen process: its group, ProcID, the number of suspends applied (always
// one) and the time. An entry is written before its Suspend call and
// removed only after its Resume or Terminate succeeded or the process is
// gone. At start-up Adopt drops the entries whose process is gone and keeps
// the rest frozen; it resumes nothing.
//
// Elevated processes (R3.8): when our own handle is refused (access denied)
// and the privileged helper is ok (SetHelper), the freezer acts through the
// helper's ProcessControl instead. Such an entry records via "helper"
// before the helper acts, so its Resume and Close go through the helper as
// well, also in a later run. Without a working helper nothing changes: the
// process is reported elevated (not protected).
//
// ClosePolitely is the close of a group whose network is cut (D6): it
// resumes the given processes the group has frozen, then asks them to
// close through their windows (proc/politeclose) and terminates nothing.
// A process it asked that is frozen again later (FreezePending) carries
// the mark pending in the journal: no Close, GiveUp or CloseAll ever
// terminates such an entry.
package freezer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/atomicfile"
	"github.com/ArtikGenius/zatvor/internal/proc/politeclose"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// JournalFile is the freeze journal's name in the data directory.
const JournalFile = "freezes.json"

// GiveUpFile is the marker the supervisor writes in the data directory when
// it gave up on the daemon and processes stay frozen; the UI shows it.
const GiveUpFile = "giveup.json"

// journalVersion is the format version of JournalFile.
const journalVersion = 1

// Reasons a process could not be protected (NotProtected.Why).
const (
	WhyElevated = "elevated" // access denied: elevated or protected process
	WhyGone     = "gone"     // exited, or its PID names another process now
	WhyError    = "error"    // any other failure
)

// ViaHelper is Entry.Via of a process frozen through the privileged helper.
const ViaHelper = "helper"

// Entry is one frozen process in the journal.
type Entry struct {
	Group string        `json:"group"`
	ID    sysapi.ProcID `json:"id"`
	// Suspends is how many suspends the freezer applied: always 1.
	Suspends int       `json:"suspends"`
	At       time.Time `json:"at"`
	// Via is ViaHelper when the helper suspended it (our own handle was
	// refused); "" for our own handle.
	Via string `json:"via,omitempty"`
	// Pending: a polite close asked this process to close (D6), so it is
	// never terminated (Close and GiveUp skip it, CloseAll resumes it).
	Pending bool `json:"pending,omitempty"`
}

// Helper is the privileged helper as the freezer uses it (a
// sysapi.NetBlocker is one).
type Helper interface {
	Status() sysapi.HelperStatus
	Elevated() sysapi.ProcessControl
}

// PoliteCloseFunc is politeclose.Close (replaced in tests).
type PoliteCloseFunc func(ids []sysapi.ProcID, grace time.Duration) (closed, remaining []sysapi.ProcID)

// NotProtected is a process Freeze could not freeze.
type NotProtected struct {
	ID  sysapi.ProcID
	Why string // WhyElevated, WhyGone or WhyError
}

type journalDoc struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Freezer acts on the process trees of protected groups. It is safe for
// concurrent use.
type Freezer struct {
	mu      sync.Mutex
	pc      sysapi.ProcessControl
	path    string
	entries []Entry // in suspend order
	held    []sysapi.ProcID
	now     func() time.Time
	logf    func(format string, args ...any)
	helper  Helper          // nil: none
	polite  PoliteCloseFunc // politeclose.Close
}

// New returns a freezer that acts through pc and keeps its journal at path.
// An existing journal is loaded as it is (see Adopt); a missing one is an
// empty journal, and nothing is written until the first Freeze. A journal
// that cannot be read is an error, never a fresh start.
func New(pc sysapi.ProcessControl, path string) (*Freezer, error) {
	es, err := Load(path)
	if err != nil {
		return nil, err
	}
	return &Freezer{pc: pc, path: path, entries: es, now: time.Now, logf: func(string, ...any) {}, polite: politeclose.Close}, nil
}

// SetHelper sets the privileged helper that acts on the processes our own
// handle may not touch (nil: none).
func (f *Freezer) SetHelper(h Helper) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.helper = h
}

// SetPoliteClose replaces politeclose.Close (tests).
func (f *Freezer) SetPoliteClose(fn PoliteCloseFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polite = fn
}

// elevated is the helper's ProcessControl when the helper is ok now, else
// nil; f.mu must be held.
func (f *Freezer) elevated() sysapi.ProcessControl {
	if f.helper == nil || f.helper.Status().State != sysapi.StatusOK {
		return nil
	}
	return f.helper.Elevated()
}

// SetLogf sets the logger for failures that have no caller to return to (a
// journal write after a failed Suspend, or in Adopt). Nothing secret is
// passed to it. The default discards.
func (f *Freezer) SetLogf(logf func(format string, args ...any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if logf == nil {
		logf = func(string, ...any) {}
	}
	f.logf = logf
}

// Load reads the journal at path. A missing file is an empty journal.
func Load(path string) ([]Entry, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("freezer: read the journal: %w", err)
	}
	var d journalDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("freezer: the journal is not valid JSON: %w", err)
	}
	if d.Version != journalVersion {
		return nil, fmt.Errorf("freezer: journal version %d, want %d", d.Version, journalVersion)
	}
	return d.Entries, nil
}

// save writes the journal; f.mu must be held.
func (f *Freezer) save() error {
	d := journalDoc{Version: journalVersion, Entries: f.entries}
	if d.Entries == nil {
		d.Entries = []Entry{}
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(f.path, b, 0o600); err != nil {
		return fmt.Errorf("freezer: write the journal: %w", err)
	}
	return nil
}

// has reports whether the journal holds id in any group; f.mu must be held.
func (f *Freezer) has(id sysapi.ProcID) bool {
	return slices.ContainsFunc(f.entries, func(e Entry) bool { return sameProc(e.ID, id) })
}

func sameProc(a, b sysapi.ProcID) bool { return a.PID == b.PID && a.Created.Equal(b.Created) }

// Freeze suspends every process of procs that the journal does not hold
// yet, root first, and returns the ones it froze now. A process already
// frozen (in any group) is never suspended a second time. Each entry is
// written to the journal just before its own Suspend call (never earlier,
// for a process later in the batch); a failed Suspend removes it again and
// reports the process in notProtected. A process the table
// marks Elevated is reported without an attempt, unless the helper is ok:
// then the helper suspends it. A Suspend our own handle may not do (access
// denied) is done again through the helper when it is ok; the entry says
// via "helper" before the helper acts.
func (f *Freezer) Freeze(group string, procs []ptable.Proc) (frozen []sysapi.ProcID, notProtected []NotProtected) {
	return f.freeze(group, procs, false)
}

// FreezePending is Freeze for processes a polite close asked to close and
// left running (D6): their entries carry the mark pending, on disk before
// their Suspend, so no terminate ever acts on them.
func (f *Freezer) FreezePending(group string, procs []ptable.Proc) (frozen []sysapi.ProcID, notProtected []NotProtected) {
	return f.freeze(group, procs, true)
}

func (f *Freezer) freeze(group string, procs []ptable.Proc, pending bool) (frozen []sysapi.ProcID, notProtected []NotProtected) {
	f.mu.Lock()
	defer f.mu.Unlock()

	type job struct {
		id  sysapi.ProcID
		via string
	}
	var todo []job
	helperOK := f.elevated() != nil
	for _, p := range rootFirst(procs) {
		switch {
		case f.has(p.ID) || slices.ContainsFunc(todo, func(j job) bool { return sameProc(j.id, p.ID) }):
		case p.Elevated && helperOK:
			todo = append(todo, job{p.ID, ViaHelper})
		case p.Elevated:
			notProtected = append(notProtected, NotProtected{ID: p.ID, Why: WhyElevated})
		default:
			todo = append(todo, job{p.ID, ""})
		}
	}
	if len(todo) == 0 {
		return nil, notProtected
	}

	// Journal first, one process at a time: each entry is on disk just
	// before its own Suspend, so the journal never names a process whose
	// Suspend was not called (a crash mid-batch would otherwise leave
	// entries a later Resume acts on; final review M3). If a write fails,
	// that process and the rest of the batch are not suspended.
	at := f.now().UTC()
	for i, j := range todo {
		id := j.id
		f.entries = append(f.entries, Entry{Group: group, ID: id, Suspends: 1, At: at, Via: j.via, Pending: pending})
		if err := f.save(); err != nil {
			f.logf("freezer: group %q: not frozen: %v", group, err)
			f.entries = f.entries[:len(f.entries)-1]
			for _, rest := range todo[i:] {
				notProtected = append(notProtected, NotProtected{ID: rest.id, Why: WhyError})
			}
			break
		}
		if err := f.suspend(group, id, j.via); err != nil {
			notProtected = append(notProtected, NotProtected{ID: id, Why: why(err)})
			f.entries = slices.DeleteFunc(f.entries, func(e Entry) bool { return e.Group == group && sameProc(e.ID, id) })
			// If this write fails, the entry stays on disk only until the
			// next successful write, which drops it.
			if err := f.save(); err != nil {
				f.logf("freezer: group %q: drop the entry of a failed suspend: %v", group, err)
			}
			continue
		}
		frozen = append(frozen, id)
	}
	return frozen, notProtected
}

// suspend suspends id, whose entry (last in f.entries) is on disk: through
// the helper for via "helper", else through our own handle, and once more
// through the helper when that is refused and the helper is ok (the entry
// is marked via "helper" on disk first). f.mu must be held.
func (f *Freezer) suspend(group string, id sysapi.ProcID, via string) error {
	if via == ViaHelper {
		el := f.elevated()
		if el == nil {
			return fmt.Errorf("freezer: suspend pid %d: %w", id.PID, sysapi.ErrHelperUnavailable)
		}
		return el.Suspend(id)
	}
	err := f.pc.Suspend(id)
	el := f.elevated()
	if err == nil || !errors.Is(err, sysapi.ErrAccessDenied) || el == nil {
		return err
	}
	e := &f.entries[len(f.entries)-1]
	e.Via = ViaHelper
	if serr := f.save(); serr != nil {
		f.logf("freezer: group %q: not frozen through the helper: %v", group, serr)
		return err // still the access denial: the process is reported elevated
	}
	return el.Suspend(id)
}

func why(err error) string {
	switch {
	case errors.Is(err, sysapi.ErrAccessDenied):
		return WhyElevated
	case errors.Is(err, sysapi.ErrGone):
		return WhyGone
	}
	return WhyError
}

// rootFirst orders procs so that a parent in procs comes before its
// children; among unrelated processes the given order stays.
func rootFirst(procs []ptable.Proc) []ptable.Proc {
	byPID := make(map[int]int, len(procs))
	for i, p := range procs {
		byPID[p.ID.PID] = i
	}
	depth := make([]int, len(procs))
	for i, p := range procs {
		d, ppid := 0, p.PPID
		for d < len(procs) { // a cycle cannot loop forever
			j, ok := byPID[ppid]
			if !ok || j == i {
				break
			}
			d++
			ppid = procs[j].PPID
		}
		depth[i] = d
	}
	idx := make([]int, len(procs))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int { return depth[a] - depth[b] })
	out := make([]ptable.Proc, len(procs))
	for i, j := range idx {
		out[i] = procs[j]
	}
	return out
}

// Resume resumes every process the journal holds for group, once each, and
// removes the entries that were resumed or whose process is gone (a
// mismatched creation time is gone: it is dropped, never acted on again).
// An entry whose Resume failed otherwise stays, and the error is returned.
// A group with no entries is a no-op.
func (f *Freezer) Resume(group string) error {
	_, _, err := f.act(group, "resume", nil, sysapi.ProcessControl.Resume)
	return err
}

// ResumeOnly is Resume for the entries of group among ids only (matched
// with their creation time); the group's other entries stay frozen.
func (f *Freezer) ResumeOnly(group string, ids ...sysapi.ProcID) error {
	if len(ids) == 0 {
		return nil
	}
	_, _, err := f.act(group, "resume", among(ids), sysapi.ProcessControl.Resume)
	return err
}

// among accepts the entries whose process is one of ids.
func among(ids []sysapi.ProcID) func(Entry) bool {
	return func(e Entry) bool {
		return slices.ContainsFunc(ids, func(x sysapi.ProcID) bool { return sameProc(x, e.ID) })
	}
}

// Close terminates every process the journal holds for group while it is
// still frozen: never Resume first. It returns how many it terminated.
// Entries are removed like in Resume. An entry marked pending (a polite
// close asked it, D6) is never terminated: it stays frozen and journaled.
func (f *Freezer) Close(group string) (closed int, err error) {
	closed, _, err = f.act(group, "terminate", func(e Entry) bool { return !e.Pending }, sysapi.ProcessControl.Terminate)
	return closed, err
}

// ClosePolitely closes group the polite way (D6), for a group whose
// network is cut: it resumes the processes among ids that the journal
// holds for the group (entries removed like in Resume), then asks ids to
// close through their windows (politeclose.Close) and waits up to
// politeclose.Grace. It never terminates. Only ids are resumed and asked:
// the group's other entries stay frozen, since the caller checked only ids
// against the cut. closed are the processes that exited (or were gone),
// remaining those that still run, notAsked those it did not ask: a failed
// resume (err says why; that process stays frozen and journaled) or a held
// entry. The freezer's lock is not held during the wait.
func (f *Freezer) ClosePolitely(group string, ids []sysapi.ProcID) (closed, remaining, notAsked []sysapi.ProcID, err error) {
	f.mu.Lock()
	polite := f.polite
	held := slices.Clone(f.held)
	f.mu.Unlock()
	_, failed, err := f.act(group, "resume", among(ids), sysapi.ProcessControl.Resume)
	var ask []sysapi.ProcID
	for _, id := range ids {
		is := func(x sysapi.ProcID) bool { return sameProc(x, id) }
		if slices.ContainsFunc(held, is) || slices.ContainsFunc(failed, is) {
			notAsked = append(notAsked, id)
			continue
		}
		ask = append(ask, id)
	}
	if len(ask) > 0 {
		closed, remaining = polite(ask, politeclose.Grace)
	}
	return closed, remaining, notAsked, err
}

// act does do to the entries of group (only those only accepts, when not
// nil), through the ProcessControl of each entry (doOn). failed are the
// processes whose action failed (their entries stay).
func (f *Freezer) act(group, what string, only func(Entry) bool, do func(sysapi.ProcessControl, sysapi.ProcID) error) (done int, failed []sysapi.ProcID, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var errs []error
	changed := false
	kept := f.entries[:0:0]
	for _, e := range f.entries {
		if e.Group != group || f.isHeld(e.ID) || only != nil && !only(e) {
			kept = append(kept, e)
			continue
		}
		switch aerr := f.doOn(e, do); {
		case aerr == nil:
			done++
			changed = true
		case errors.Is(aerr, sysapi.ErrGone):
			changed = true
		default:
			kept = append(kept, e)
			failed = append(failed, e.ID)
			errs = append(errs, aerr)
		}
	}
	if changed {
		f.entries = kept
		if serr := f.save(); serr != nil {
			errs = append(errs, serr)
		}
	}
	if len(errs) > 0 {
		return done, failed, fmt.Errorf("freezer: %s group %q: %w", what, group, errors.Join(errs...))
	}
	return done, nil, nil
}

// doOn does do to e: through the helper for an entry via "helper" while the
// helper is ok, otherwise through our own handle, and through the helper
// once more when that is refused and the helper is ok. f.mu must be held.
func (f *Freezer) doOn(e Entry, do func(sysapi.ProcessControl, sysapi.ProcID) error) error {
	el := f.elevated()
	if e.Via == ViaHelper && el != nil {
		return do(el, e.ID)
	}
	err := do(f.pc, e.ID)
	if err != nil && errors.Is(err, sysapi.ErrAccessDenied) && el != nil {
		return do(el, e.ID)
	}
	return err
}

// Adopt takes over the journal of a previous run: entries whose process
// alive reports gone (alive must verify the creation time) are dropped,
// the rest stay frozen and are returned per group. Nothing is resumed or
// suspended. A nil alive verifies nothing, so every entry is kept.
func (f *Freezer) Adopt(alive func(sysapi.ProcID) bool) map[string][]sysapi.ProcID {
	f.mu.Lock()
	defer f.mu.Unlock()
	if alive == nil {
		return byGroup(f.entries)
	}
	n := len(f.entries)
	f.entries = slices.DeleteFunc(f.entries, func(e Entry) bool { return !alive(e.ID) })
	if len(f.entries) != n {
		// If this write fails the dropped entries come back next start, where
		// Adopt drops them again.
		if err := f.save(); err != nil {
			f.logf("freezer: adopt: drop the entries of gone processes: %v", err)
		}
	}
	return byGroup(f.entries)
}

// Hold leaves the journal entries of ids alone for the rest of this run:
// they stay in the journal, Resume and Close skip them and Frozen leaves
// them out. Adopt's caller holds the entries it could not verify alive (a
// process whose creation time could not be read): nothing is done to them,
// and the next start looks at them again.
func (f *Freezer) Hold(ids ...sysapi.ProcID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		if !f.isHeld(id) {
			f.held = append(f.held, id)
		}
	}
}

// Release ends Hold for ids.
func (f *Freezer) Release(ids ...sysapi.ProcID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = slices.DeleteFunc(f.held, func(h sysapi.ProcID) bool {
		return slices.ContainsFunc(ids, func(id sysapi.ProcID) bool { return sameProc(h, id) })
	})
}

func (f *Freezer) isHeld(id sysapi.ProcID) bool {
	return slices.ContainsFunc(f.held, func(h sysapi.ProcID) bool { return sameProc(h, id) })
}

// Frozen returns the frozen processes per group (held entries left out).
func (f *Freezer) Frozen() map[string][]sysapi.ProcID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return byGroup(slices.DeleteFunc(slices.Clone(f.entries), func(e Entry) bool { return f.isHeld(e.ID) }))
}

func byGroup(es []Entry) map[string][]sysapi.ProcID {
	out := map[string][]sysapi.ProcID{}
	for _, e := range es {
		out[e.Group] = append(out[e.Group], e.ID)
	}
	return out
}

// GiveUpMarker is the content of GiveUpFile: when the supervisor gave up and
// which processes stay frozen, per group.
type GiveUpMarker struct {
	At     time.Time                  `json:"at"`
	Groups map[string][]sysapi.ProcID `json:"groups"`
}

// GiveUpResult counts what GiveUp did.
type GiveUpResult struct {
	Closed int // terminated while frozen
	Kept   int // still frozen afterwards
}

// GiveUp applies the give-up policy to the journal at journalPath when the
// daemon cannot come back: with keepFrozen false every journaled process is
// terminated (on its verified handle, never resumed), except one marked
// pending (a polite close asked it, D6), which stays frozen; with
// keepFrozen true none is touched. Whatever stays frozen afterwards is written to
// markerPath for the UI. Without journal entries nothing is done.
func GiveUp(pc sysapi.ProcessControl, journalPath, markerPath string, keepFrozen bool, now time.Time) (GiveUpResult, error) {
	f, err := New(pc, journalPath)
	if err != nil {
		return GiveUpResult{}, err
	}
	var res GiveUpResult
	var errs []error
	if !keepFrozen {
		res.Closed, errs = f.closeEvery()
	}
	left := f.Frozen()
	for _, ids := range left {
		res.Kept += len(ids)
	}
	if res.Kept > 0 {
		b, err := json.MarshalIndent(GiveUpMarker{At: now.UTC(), Groups: left}, "", "  ")
		if err == nil {
			err = atomicfile.Write(markerPath, b, 0o600)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("freezer: write the give-up marker: %w", err))
		}
	}
	return res, errors.Join(errs...)
}

// closeEvery closes every group of the journal, in name order.
func (f *Freezer) closeEvery() (closed int, errs []error) {
	groups := f.Frozen()
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	slices.Sort(names)
	for _, g := range names {
		n, err := f.Close(g)
		closed += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return closed, errs
}

// CloseAll is the settle for removing Zatvor (the uninstaller's revert):
// every journaled process is terminated while frozen (on its verified
// handle, never resumed), gone or reused ones are dropped without action,
// and then the journal file is removed whatever the outcome, since nothing
// will adopt it any more. A process marked pending (a polite close asked
// it, D6) is never terminated: it is resumed instead, since nothing would
// ever resume it once the journal is gone. It returns how many processes it terminated and
// the failures. Without a journal nothing is done.
func CloseAll(pc sysapi.ProcessControl, journalPath string) (closed int, err error) {
	f, err := New(pc, journalPath)
	if err != nil {
		return 0, err
	}
	if len(f.entries) == 0 {
		if err := os.Remove(journalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		return 0, nil
	}
	closed, errs := f.closeEvery()
	for g := range f.Frozen() {
		if _, _, err := f.act(g, "resume", func(e Entry) bool { return e.Pending }, sysapi.ProcessControl.Resume); err != nil {
			errs = append(errs, err)
		}
	}
	if err := os.Remove(journalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("freezer: remove the journal: %w", err))
	}
	return closed, errors.Join(errs...)
}

// LoadGiveUp reads the give-up marker at path.
func LoadGiveUp(path string) (GiveUpMarker, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return GiveUpMarker{}, err
	}
	var m GiveUpMarker
	if err := json.Unmarshal(b, &m); err != nil {
		return GiveUpMarker{}, fmt.Errorf("freezer: the give-up marker is not valid JSON: %w", err)
	}
	return m, nil
}
