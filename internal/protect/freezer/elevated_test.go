package freezer_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// fakeHelper is the privileged helper: its own fake ProcessControl and a
// status.
type fakeHelper struct {
	pc    *fakePC
	state string
}

func (h *fakeHelper) Status() sysapi.HelperStatus     { return sysapi.HelperStatus{State: h.state} }
func (h *fakeHelper) Elevated() sysapi.ProcessControl { return h.pc }

var denied = fmt.Errorf("OpenProcess: %w", sysapi.ErrAccessDenied)

// R3.8: a process our own handle may not touch is frozen through the
// helper when it is ok; its entry says so, and Resume and Close of it go
// through the helper too, also after a restart.
func TestElevatedViaHelper(t *testing.T) {
	own, hp := newFake(), newFake()
	f, path := newFreezer(t, own)
	f.SetHelper(&fakeHelper{pc: hp, state: sysapi.StatusOK})
	own.failOn("suspend", 101, denied)
	own.failOn("resume", 101, denied)
	own.failOn("terminate", 101, denied)
	marked := proc(102, 100)
	marked.Elevated = true // the table knows: straight to the helper

	// The helper's suspend sees the entry with via "helper" already on disk.
	hp.before = func(op string, id sysapi.ProcID) {
		if op != "suspend" {
			return
		}
		i := slices.IndexFunc(journal(t, path), func(e freezer.Entry) bool { return e.ID == id })
		if i < 0 || journal(t, path)[i].Via != freezer.ViaHelper {
			t.Errorf("helper suspend of %d before its entry said via helper: %+v", id.PID, journal(t, path))
		}
	}
	frozen, np := f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100), marked})
	if got := pids(frozen); !slices.Equal(got, []int{100, 101, 102}) || len(np) != 0 {
		t.Fatalf("frozen %v notProtected %+v", got, np)
	}
	if n := slices.IndexFunc(own.Calls(), func(c call) bool { return c.pid == 102 }); n >= 0 {
		t.Fatalf("own handle tried a process the table marks elevated: %s", own.callsString())
	}
	via := map[int]string{}
	for _, e := range journal(t, path) {
		via[e.ID.PID] = e.Via
	}
	if want := map[int]string{100: "", 101: "helper", 102: "helper"}; fmt.Sprint(via) != fmt.Sprint(want) {
		t.Fatalf("journal via = %v, want %v", via, want)
	}

	// A restart: a new freezer reads the journal and acts through the helper.
	f2, err := freezer.New(own, path)
	if err != nil {
		t.Fatal(err)
	}
	f2.SetHelper(&fakeHelper{pc: hp, state: sysapi.StatusOK})
	if err := f2.ResumeOnly("g", id(101)); err != nil {
		t.Fatalf("ResumeOnly: %v", err)
	}
	if hp.count("resume") != 1 || slices.Contains(own.Calls(), call{"resume", 101}) {
		t.Fatalf("resume of 101: helper %s / own %s", hp.callsString(), own.callsString())
	}
	n, err := f2.Close("g")
	if err != nil || n != 2 {
		t.Fatalf("Close = %d, %v", n, err)
	}
	if !slices.Contains(hp.Calls(), call{"terminate", 102}) || !slices.Contains(own.Calls(), call{"terminate", 100}) {
		t.Fatalf("terminate: helper %s / own %s", hp.callsString(), own.callsString())
	}
	if es := journal(t, path); len(es) != 0 {
		t.Fatalf("journal after close: %+v", es)
	}
}

// Without a working helper nothing changes from stage 2: access denied is
// "elevated", nothing goes to the helper.
func TestElevatedWithoutHelperNotProtected(t *testing.T) {
	for _, state := range []string{"", sysapi.StatusStopped, sysapi.StatusAbsent} {
		t.Run("state="+state, func(t *testing.T) {
			own, hp := newFake(), newFake()
			f, path := newFreezer(t, own)
			if state != "" {
				f.SetHelper(&fakeHelper{pc: hp, state: state})
			}
			own.failOn("suspend", 101, denied)
			marked := proc(102, 100)
			marked.Elevated = true
			frozen, np := f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100), marked})
			if got := pids(frozen); !slices.Equal(got, []int{100}) {
				t.Fatalf("frozen = %v", got)
			}
			why := map[int]string{}
			for _, n := range np {
				why[n.ID.PID] = n.Why
			}
			if want := map[int]string{101: freezer.WhyElevated, 102: freezer.WhyElevated}; fmt.Sprint(why) != fmt.Sprint(want) {
				t.Fatalf("notProtected = %v", why)
			}
			if len(hp.Calls()) != 0 {
				t.Fatalf("the helper was used: %s", hp.callsString())
			}
			if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{100}) {
				t.Fatalf("journal = %v", got)
			}
		})
	}
}

// The helper refuses too (another user's process): elevated, no entry.
func TestElevatedHelperRefuses(t *testing.T) {
	own, hp := newFake(), newFake()
	f, path := newFreezer(t, own)
	f.SetHelper(&fakeHelper{pc: hp, state: sysapi.StatusOK})
	own.failOn("suspend", 101, denied)
	hp.failOn("suspend", 101, fmt.Errorf("helper: %w", sysapi.ErrAccessDenied))
	_, np := f.Freeze("g", []ptable.Proc{proc(101, 4)})
	if len(np) != 1 || np[0].Why != freezer.WhyElevated {
		t.Fatalf("notProtected = %+v", np)
	}
	if es := journal(t, path); len(es) != 0 {
		t.Fatalf("journal = %+v", es)
	}
}

// An entry via the helper whose helper is gone now stays journaled (the
// own handle is tried, and refused): it is never dropped unresumed.
func TestHelperEntryWithoutHelperStays(t *testing.T) {
	own, hp := newFake(), newFake()
	f, path := newFreezer(t, own)
	h := &fakeHelper{pc: hp, state: sysapi.StatusOK}
	f.SetHelper(h)
	own.failOn("suspend", 101, denied)
	own.failOn("resume", 101, denied)
	f.Freeze("g", []ptable.Proc{proc(101, 4)})
	h.state = sysapi.StatusStopped
	if err := f.Resume("g"); !errors.Is(err, sysapi.ErrAccessDenied) {
		t.Fatalf("Resume = %v, want access denied", err)
	}
	if got := entryPIDs(journal(t, path), "g"); !slices.Equal(got, []int{101}) {
		t.Fatalf("journal = %v", got)
	}
	if hp.count("resume") != 0 {
		t.Fatal("a stopped helper was used")
	}
}

// D6: ClosePolitely resumes what the group has frozen (journal updated),
// then asks every given process and every frozen one to close, with the
// 30 s grace, and terminates nothing.
func TestClosePolitely(t *testing.T) {
	own := newFake()
	f, path := newFreezer(t, own)
	f.Freeze("g", []ptable.Proc{proc(100, 4), proc(101, 100)})
	f.Freeze("other", []ptable.Proc{proc(200, 4)})
	var asked []sysapi.ProcID
	var grace time.Duration
	f.SetPoliteClose(func(ids []sysapi.ProcID, g time.Duration) (closed, remaining []sysapi.ProcID) {
		if own.count("resume") != 2 {
			t.Errorf("asked before the frozen were resumed: %s", own.callsString())
		}
		if got := entryPIDs(journal(t, path), "g"); len(got) != 0 {
			t.Errorf("journal still holds %v when asked", got)
		}
		asked, grace = slices.Clone(ids), g
		return []sysapi.ProcID{id(100), id(102)}, []sysapi.ProcID{id(101)}
	})
	closed, remaining, notAsked, err := f.ClosePolitely("g", []sysapi.ProcID{id(100), id(101), id(102)})
	if err != nil || len(notAsked) != 0 {
		t.Fatal(notAsked, err)
	}
	if got := pids(asked); !slices.Equal(got, []int{100, 101, 102}) || grace != 30*time.Second {
		t.Fatalf("asked %v with %s", got, grace)
	}
	if !slices.Equal(pids(closed), []int{100, 102}) || !slices.Equal(pids(remaining), []int{101}) {
		t.Fatalf("closed %v remaining %v", closed, remaining)
	}
	if own.count("terminate") != 0 || own.count("suspend") != 3 {
		t.Fatalf("calls: %s", own.callsString())
	}
	if got := entryPIDs(journal(t, path), "other"); !slices.Equal(got, []int{200}) {
		t.Fatalf("another group's entry was touched: %v", got)
	}
}
