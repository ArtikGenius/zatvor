package freezer_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ---- fake ProcessControl: records calls, can fail per PID ----

type call struct {
	op  string // "suspend", "resume", "terminate"
	pid int
}

func (c call) String() string { return fmt.Sprintf("%s %d", c.op, c.pid) }

type fakePC struct {
	mu     sync.Mutex
	calls  []call
	fail   map[string]map[int]error // op -> pid -> error
	reused map[int]bool             // creation time no longer matches
	before func(op string, id sysapi.ProcID)
}

func newFake() *fakePC {
	return &fakePC{fail: map[string]map[int]error{}, reused: map[int]bool{}}
}

func (f *fakePC) failOn(op string, pid int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[op] == nil {
		f.fail[op] = map[int]error{}
	}
	f.fail[op][pid] = err
}

func (f *fakePC) reuse(pid int) { f.mu.Lock(); f.reused[pid] = true; f.mu.Unlock() }

func (f *fakePC) do(op string, id sysapi.ProcID) error {
	if f.before != nil {
		f.before(op, id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{op, id.PID})
	if f.reused[id.PID] {
		return fmt.Errorf("fake: %s pid %d: creation time differs (pid reused?): %w", op, id.PID, sysapi.ErrGone)
	}
	if err := f.fail[op][id.PID]; err != nil {
		return err
	}
	return nil
}

func (f *fakePC) Suspend(id sysapi.ProcID) error   { return f.do("suspend", id) }
func (f *fakePC) Resume(id sysapi.ProcID) error    { return f.do("resume", id) }
func (f *fakePC) Terminate(id sysapi.ProcID) error { return f.do("terminate", id) }

func (f *fakePC) Calls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakePC) callsString() string {
	var s []string
	for _, c := range f.Calls() {
		s = append(s, c.String())
	}
	return strings.Join(s, ", ")
}

func (f *fakePC) count(op string) int {
	n := 0
	for _, c := range f.Calls() {
		if c.op == op {
			n++
		}
	}
	return n
}

// ---- helpers ----

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func id(pid int) sysapi.ProcID {
	return sysapi.ProcID{PID: pid, Created: t0.Add(time.Duration(pid) * time.Millisecond)}
}

func proc(pid, ppid int) ptable.Proc {
	return ptable.Proc{ID: id(pid), PPID: ppid, Image: `C:\Apps\app.exe`}
}

func newFreezer(t *testing.T, pc sysapi.ProcessControl) (*freezer.Freezer, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), freezer.JournalFile)
	f, err := freezer.New(pc, path)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return f, path
}

func journal(t *testing.T, path string) []freezer.Entry {
	t.Helper()
	es, err := freezer.Load(path)
	if err != nil {
		t.Fatalf("Load(%s): %v", path, err)
	}
	return es
}

func pids(ids []sysapi.ProcID) []int {
	out := make([]int, 0, len(ids))
	for _, i := range ids {
		out = append(out, i.PID)
	}
	slices.Sort(out)
	return out
}

func entryPIDs(es []freezer.Entry, group string) []int {
	var out []int
	for _, e := range es {
		if e.Group == group {
			out = append(out, e.ID.PID)
		}
	}
	slices.Sort(out)
	return out
}

// ---- tests ----

// The journal entry of a process is on disk before its Suspend call, so a
// crash between the two never leaves a frozen process nobody knows about.
// The tree is suspended root first; a second Freeze of the same group
// suspends only processes not yet journaled (one suspend per process).
func TestFreezeWholeTreeJournaledFirst(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	pc.before = func(op string, pid sysapi.ProcID) {
		if op != "suspend" {
			return
		}
		var found *freezer.Entry
		for _, e := range journal(t, path) {
			if e.ID.PID == pid.PID && e.ID.Created.Equal(pid.Created) {
				found = &e
			}
		}
		if found == nil {
			t.Errorf("Suspend(%d) called before its journal entry was written", pid.PID)
			return
		}
		if found.Group != "g" || found.Suspends != 1 || found.At.IsZero() {
			t.Errorf("journal entry for %d = %+v, want group g, 1 suspend, a time", pid.PID, *found)
		}
	}

	// Given leaf first: the freezer orders the tree root first.
	frozen, np := f.Freeze("g", []ptable.Proc{proc(102, 101), proc(100, 4), proc(101, 100)})
	if len(np) != 0 {
		t.Fatalf("notProtected = %+v, want none", np)
	}
	if got := pids(frozen); !slices.Equal(got, []int{100, 101, 102}) {
		t.Fatalf("frozen = %v, want 100 101 102", got)
	}
	if got := pc.callsString(); got != "suspend 100, suspend 101, suspend 102" {
		t.Fatalf("calls = %s, want the tree root first", got)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100, 101, 102}) {
		t.Fatalf("journal = %v, want 100 101 102", got)
	}

	// A new process appears while the group is frozen: only it is suspended.
	frozen, np = f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100), proc(102, 101), proc(103, 100)})
	if len(np) != 0 || !slices.Equal(pids(frozen), []int{103}) {
		t.Fatalf("second Freeze = %v, %+v; want only 103", pids(frozen), np)
	}
	if n := pc.count("suspend"); n != 4 {
		t.Fatalf("suspend calls = %d (%s), want 4: never twice on one process", n, pc.callsString())
	}
	if got := pids(f.Frozen()["g"]); !slices.Equal(got, []int{100, 101, 102, 103}) {
		t.Fatalf("Frozen()[g] = %v", got)
	}
}

func TestResumeExactlyOnce(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
	f.Freeze("other", []ptable.Proc{proc(200, 4)})

	if err := f.Resume("g"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if err := f.Resume("g"); err != nil {
		t.Fatalf("second Resume: %v", err)
	}
	if err := f.Resume("nobody"); err != nil {
		t.Fatalf("Resume(unknown group) = %v, want nil", err)
	}
	if got := pc.callsString(); got != "suspend 100, suspend 101, suspend 200, resume 100, resume 101" {
		t.Fatalf("calls = %s; want each process of g resumed exactly once, other untouched", got)
	}
	if got := entryPIDs(journal(t, path), "g"); len(got) != 0 {
		t.Fatalf("journal still holds g: %v", got)
	}
	if got := entryPIDs(journal(t, path), "other"); !slices.Equal(got, []int{200}) {
		t.Fatalf("journal other = %v, want 200", got)
	}
	if _, ok := f.Frozen()["g"]; ok {
		t.Fatal("Frozen() still lists g")
	}

	// A failed Resume keeps the entry (the process may still be frozen);
	// the next Resume retries only it.
	f.Freeze("h", []ptable.Proc{proc(300, 4), proc(301, 300)})
	pc.failOn("resume", 301, errors.New("boom"))
	if err := f.Resume("h"); err == nil {
		t.Fatal("Resume with a failing process = nil, want an error")
	}
	if got := entryPIDs(journal(t, path), "h"); !slices.Equal(got, []int{301}) {
		t.Fatalf("journal h after a partial Resume = %v, want 301", got)
	}
	pc.failOn("resume", 301, nil)
	if err := f.Resume("h"); err != nil {
		t.Fatalf("retry Resume: %v", err)
	}
	resumes := map[int]int{}
	for _, c := range pc.Calls() {
		if c.op == "resume" {
			resumes[c.pid]++
		}
	}
	if resumes[300] != 1 || resumes[301] != 2 {
		t.Fatalf("resume counts = %v, want 300 once, 301 twice (one failure, one retry)", resumes)
	}
}

func TestCloseWhileFrozenNeverResumes(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
	closed, err := f.Close("g")
	if err != nil || closed != 2 {
		t.Fatalf("Close = %d, %v; want 2, nil", closed, err)
	}
	if got := pc.callsString(); got != "suspend 100, suspend 101, terminate 100, terminate 101" {
		t.Fatalf("calls = %s; want Suspend..., Terminate... and no Resume", got)
	}
	if es := journal(t, path); len(es) != 0 {
		t.Fatalf("journal after Close = %+v, want empty", es)
	}
	if closed, err := f.Close("g"); err != nil || closed != 0 {
		t.Fatalf("Close of an empty group = %d, %v; want 0, nil", closed, err)
	}
	if n := pc.count("resume"); n != 0 {
		t.Fatalf("resume calls = %d, want 0", n)
	}
}

func TestElevatedNotProtected(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	pc.failOn("suspend", 101, fmt.Errorf("OpenProcess: %w", sysapi.ErrAccessDenied))
	pc.failOn("suspend", 102, fmt.Errorf("exited: %w", sysapi.ErrGone))
	pc.failOn("suspend", 103, errors.New("something else"))
	elevated := proc(104, 100)
	elevated.Elevated = true // the table already knows: not even tried

	frozen, np := f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100), proc(102, 100), proc(103, 100), elevated})
	if got := pids(frozen); !slices.Equal(got, []int{100}) {
		t.Fatalf("frozen = %v, want 100", got)
	}
	why := map[int]string{}
	for _, n := range np {
		why[n.ID.PID] = n.Why
	}
	want := map[int]string{101: "elevated", 102: "gone", 103: "error", 104: "elevated"}
	if fmt.Sprint(why) != fmt.Sprint(want) {
		t.Fatalf("notProtected = %v, want %v", why, want)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100}) {
		t.Fatalf("journal = %v, want only 100", got)
	}
	for _, c := range pc.Calls() {
		if c.pid == 104 {
			t.Fatalf("a process the table marks elevated was acted on: %s", pc.callsString())
		}
	}
}

func TestAdoptKeepsFrozen(t *testing.T) {
	// The crashed run froze three processes.
	path := filepath.Join(t.TempDir(), freezer.JournalFile)
	crashed, err := freezer.New(newFake(), path)
	if err != nil {
		t.Fatal(err)
	}
	crashed.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
	crashed.Freeze("h", []ptable.Proc{proc(200, 4)})

	// The new run: 101 is gone.
	pc := newFake()
	f, err := freezer.New(pc, path)
	if err != nil {
		t.Fatalf("New over an existing journal: %v", err)
	}
	var asked []int
	got := f.Adopt(func(i sysapi.ProcID) bool {
		asked = append(asked, i.PID)
		return !(i.PID == 101 && i.Created.Equal(id(101).Created))
	})
	if len(pc.Calls()) != 0 {
		t.Fatalf("Adopt acted on processes: %s", pc.callsString())
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []int{100, 101, 200}) {
		t.Fatalf("alive asked for %v, want every entry", asked)
	}
	if len(got) != 2 || !slices.Equal(pids(got["g"]), []int{100}) || !slices.Equal(pids(got["h"]), []int{200}) {
		t.Fatalf("Adopt = %v, want g:[100] h:[200]", got)
	}
	es := journal(t, path)
	if !slices.Equal(entryPIDs(es, "g"), []int{100}) || !slices.Equal(entryPIDs(es, "h"), []int{200}) {
		t.Fatalf("journal after Adopt = %+v, want the gone entry dropped", es)
	}
	if fz := f.Frozen(); !slices.Equal(pids(fz["g"]), []int{100}) || !slices.Equal(pids(fz["h"]), []int{200}) {
		t.Fatalf("Frozen() = %v", fz)
	}
	// An adopted process is already frozen: freezing its group again does
	// not suspend it a second time.
	f.Freeze("g", []ptable.Proc{proc(100, 4)})
	if n := pc.count("suspend"); n != 0 {
		t.Fatalf("adopted process suspended again: %s", pc.callsString())
	}
}

func TestPidReuseRefused(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})

	// 101 exited and its PID now names another process.
	pc.reuse(101)
	closed, err := f.Close("g")
	if err != nil || closed != 1 {
		t.Fatalf("Close = %d, %v; want 1 closed, nil (the reused pid is dropped)", closed, err)
	}
	if es := journal(t, path); len(es) != 0 {
		t.Fatalf("journal = %+v, want the mismatched entry dropped", es)
	}
	n101 := 0
	for _, c := range pc.Calls() {
		if c.pid == 101 {
			n101++
		}
	}
	// One suspend (when it was ours) and one refused terminate; nothing after.
	if n101 != 2 || pc.count("resume") != 0 {
		t.Fatalf("calls = %s; want 101 refused once and never retried, no resume", pc.callsString())
	}
	if err := f.Resume("g"); err != nil || len(pc.Calls()) != 4 {
		t.Fatalf("Resume after the drop = %v, calls %s; want nothing acted on", err, pc.callsString())
	}

	// Freezing a process whose PID was reused before we got to it: gone.
	pc.reuse(300)
	frozen, np := f.Freeze("h", []ptable.Proc{proc(300, 4)})
	if len(frozen) != 0 || len(np) != 1 || np[0].Why != "gone" {
		t.Fatalf("Freeze(reused) = %v, %+v; want gone", frozen, np)
	}
	if got := entryPIDs(journal(t, path), "h"); len(got) != 0 {
		t.Fatalf("journal h = %v, want empty", got)
	}
}

// A journal that cannot be parsed is an error: the freezer must not start
// over and forget processes that may still be frozen.
func TestNewRefusesCorruptJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), freezer.JournalFile)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := freezer.New(newFake(), path); err == nil {
		t.Fatal("New(corrupt) = nil, want an error")
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Fatal("New changed a journal it could not read")
	}
}

func TestGiveUpPolicy(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		dir := t.TempDir()
		path := filepath.Join(dir, freezer.JournalFile)
		f, err := freezer.New(newFake(), path)
		if err != nil {
			t.Fatal(err)
		}
		f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
		return path, filepath.Join(dir, freezer.GiveUpFile)
	}
	t.Run("close", func(t *testing.T) {
		path, marker := setup(t)
		pc := newFake()
		res, err := freezer.GiveUp(pc, path, marker, false, t0)
		if err != nil || res.Closed != 2 || res.Kept != 0 {
			t.Fatalf("GiveUp = %+v, %v; want 2 closed", res, err)
		}
		if got := pc.callsString(); got != "terminate 100, terminate 101" {
			t.Fatalf("calls = %s", got)
		}
		if es := journal(t, path); len(es) != 0 {
			t.Fatalf("journal = %+v, want empty", es)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker written although nothing stays frozen: %v", err)
		}
	})
	t.Run("close fails", func(t *testing.T) {
		path, marker := setup(t)
		pc := newFake()
		pc.failOn("terminate", 101, errors.New("boom"))
		res, err := freezer.GiveUp(pc, path, marker, false, t0)
		if err == nil || res.Closed != 1 || res.Kept != 1 {
			t.Fatalf("GiveUp = %+v, %v; want 1 closed, 1 kept and an error", res, err)
		}
		m, err := freezer.LoadGiveUp(marker)
		if err != nil || !slices.Equal(pids(m.Groups["g"]), []int{101}) {
			t.Fatalf("marker = %+v, %v; want g:[101] still frozen", m, err)
		}
	})
	t.Run("keep", func(t *testing.T) {
		path, marker := setup(t)
		pc := newFake()
		res, err := freezer.GiveUp(pc, path, marker, true, t0)
		if err != nil || res.Closed != 0 || res.Kept != 2 {
			t.Fatalf("GiveUp = %+v, %v; want 2 kept", res, err)
		}
		if len(pc.Calls()) != 0 {
			t.Fatalf("keep frozen acted on processes: %s", pc.callsString())
		}
		if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100, 101}) {
			t.Fatalf("journal = %v, want both kept for the next start's Adopt", got)
		}
		m, err := freezer.LoadGiveUp(marker)
		if err != nil || !m.At.Equal(t0) || !slices.Equal(pids(m.Groups["g"]), []int{100, 101}) {
			t.Fatalf("marker = %+v, %v; want the time and g:[100 101]", m, err)
		}
	})
	t.Run("no journal", func(t *testing.T) {
		dir := t.TempDir()
		pc := newFake()
		res, err := freezer.GiveUp(pc, filepath.Join(dir, freezer.JournalFile), filepath.Join(dir, freezer.GiveUpFile), false, t0)
		if err != nil || res != (freezer.GiveUpResult{}) || len(pc.Calls()) != 0 {
			t.Fatalf("GiveUp without a journal = %+v, %v, calls %s", res, err, pc.callsString())
		}
		if _, err := os.Stat(filepath.Join(dir, freezer.JournalFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("GiveUp created a journal")
		}
	})
}

// logs collects what the freezer logs.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// Final review M3: the journal never names a process whose Suspend was
// not called yet. A crash in the middle of a batch must not leave entries
// for processes that were never suspended: a later Resume would release
// threads the app had suspended itself. Each entry is written just before
// its own Suspend.
func TestJournalHoldsOnlyAttemptedSuspends(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	var called []int
	pc.before = func(op string, pid sysapi.ProcID) {
		if op != "suspend" {
			return
		}
		called = append(called, pid.PID)
		for _, e := range journal(t, path) {
			if !slices.Contains(called, e.ID.PID) {
				t.Errorf("at Suspend(%d) the journal already names %d, not suspended yet", pid.PID, e.ID.PID)
			}
		}
	}
	frozen, np := f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100), proc(102, 101)})
	if len(np) != 0 || !slices.Equal(pids(frozen), []int{100, 101, 102}) {
		t.Fatalf("Freeze = %v, %+v", pids(frozen), np)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100, 101, 102}) {
		t.Fatalf("journal = %v", got)
	}
}

// When the journal cannot be written nothing is suspended (journal first),
// and a failed write after a failed Suspend is logged, not swallowed.
func TestJournalWriteFailure(t *testing.T) {
	t.Run("before suspend", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		pc := newFake()
		f, err := freezer.New(pc, filepath.Join(dir, freezer.JournalFile))
		if err != nil {
			t.Fatal(err)
		}
		var l logs
		f.SetLogf(l.logf)
		if err := os.RemoveAll(dir); err != nil { // every write now fails
			t.Fatal(err)
		}
		frozen, np := f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
		if len(frozen) != 0 || len(pc.Calls()) != 0 {
			t.Fatalf("Freeze without a writable journal = %v, calls %s; want nothing suspended", frozen, pc.callsString())
		}
		if len(np) != 2 || np[0].Why != "error" || np[1].Why != "error" {
			t.Fatalf("notProtected = %+v, want both error", np)
		}
		if len(f.Frozen()) != 0 {
			t.Fatalf("Frozen() = %v, want empty", f.Frozen())
		}
		if !strings.Contains(l.String(), "journal") {
			t.Fatalf("log = %q, want the journal write failure", l.String())
		}
	})
	t.Run("after a failed suspend", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		pc := newFake()
		f, err := freezer.New(pc, filepath.Join(dir, freezer.JournalFile))
		if err != nil {
			t.Fatal(err)
		}
		var l logs
		f.SetLogf(l.logf)
		pc.failOn("suspend", 101, errors.New("boom"))
		pc.before = func(op string, i sysapi.ProcID) {
			if i.PID == 101 {
				_ = os.RemoveAll(dir) // the removal write will fail
			}
		}
		frozen, np := f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
		if !slices.Equal(pids(frozen), []int{100}) || len(np) != 1 {
			t.Fatalf("Freeze = %v, %+v", pids(frozen), np)
		}
		if got := pids(f.Frozen()["g"]); !slices.Equal(got, []int{100}) {
			t.Fatalf("Frozen()[g] = %v, want 100 (the failed one dropped in memory)", got)
		}
		if !strings.Contains(l.String(), "journal") {
			t.Fatalf("log = %q, want the failed journal write logged", l.String())
		}
	})
}

// Adopt(nil) verifies nothing, so it changes nothing: every entry is kept
// and returned, no process is acted on.
func TestAdoptNilKeepsAll(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
	n := len(pc.Calls())
	got := f.Adopt(nil)
	if !slices.Equal(pids(got["g"]), []int{100, 101}) || len(pc.Calls()) != n {
		t.Fatalf("Adopt(nil) = %v, calls %s", got, pc.callsString())
	}
	if es := journal(t, path); len(es) != 2 {
		t.Fatalf("journal = %+v, want both kept", es)
	}
}

// CloseAll is the uninstaller's settle: every verified entry is terminated
// (never resumed), gone or reused ones are dropped without action, and the
// journal file is removed whatever happened.
func TestCloseAllClearsJournal(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
	f.Freeze("h", []ptable.Proc{proc(200, 4), proc(201, 200)})

	ctl := newFake()
	ctl.reuse(101)
	ctl.failOn("terminate", 201, errors.New("boom"))
	closed, err := freezer.CloseAll(ctl, path)
	if closed != 2 || err == nil {
		t.Fatalf("CloseAll = %d, %v; want 2 closed and the failure reported", closed, err)
	}
	if got := ctl.callsString(); got != "terminate 100, terminate 101, terminate 200, terminate 201" {
		t.Fatalf("calls = %s; want one terminate attempt each, no resume", got)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal still there after CloseAll: %v", err)
	}
	// No journal: nothing to do.
	if closed, err := freezer.CloseAll(ctl, path); closed != 0 || err != nil {
		t.Fatalf("CloseAll without a journal = %d, %v", closed, err)
	}
}

// A held entry (adopted but not verified alive) stays in the journal and is
// never acted on: Resume and Close skip it, Frozen leaves it out.
func TestHoldLeavesEntryAlone(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	a, b := proc(100, 4), proc(101, 100)
	f.Freeze("g", []ptable.Proc{a, b})
	n := len(pc.Calls())
	f.Hold(a.ID)
	if got := pids(f.Frozen()["g"]); !slices.Equal(got, []int{101}) {
		t.Fatalf("Frozen = %v, want the held entry left out", got)
	}
	if err := f.Resume("g"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Close("g"); err != nil {
		t.Fatal(err)
	}
	if got := pc.Calls()[n:]; len(got) != 1 || got[0].op != "resume" || got[0].pid != 101 {
		t.Fatalf("calls after hold %v, want only resume 101", got)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100}) {
		t.Fatalf("journal g = %v, want the held 100 kept", got)
	}
	f.Release(a.ID)
	if err := f.Resume("g"); err != nil {
		t.Fatal(err)
	}
	if got := entryPIDs(journal(t, path), "g"); len(got) != 0 {
		t.Fatalf("journal g after release and resume = %v, want empty", got)
	}
}

// ResumeOnly resumes only the named entries of the group (by PID and
// creation time); the rest stay frozen and journaled.
func TestResumeOnly(t *testing.T) {
	pc := newFake()
	f, path := newFreezer(t, pc)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100), proc(102, 100)})
	f.Freeze("other", []ptable.Proc{proc(200, 4)})
	stale := proc(102, 100).ID
	stale.Created = stale.Created.Add(time.Second) // another process with that PID
	if err := f.ResumeOnly("g", proc(101, 100).ID, stale, proc(200, 4).ID); err != nil {
		t.Fatalf("ResumeOnly: %v", err)
	}
	if got := pc.callsString(); got != "suspend 100, suspend 101, suspend 102, suspend 200, resume 101" {
		t.Fatalf("calls = %s", got)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100, 102}) {
		t.Fatalf("journal g = %v, want 100 102", got)
	}
	if err := f.ResumeOnly("g"); err != nil || len(pc.Calls()) != 5 {
		t.Fatalf("an empty ResumeOnly acted: %v", err)
	}
}
