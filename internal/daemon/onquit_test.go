package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// recControl is a ProcessControl that only records its calls; it touches
// nothing, so no real process is ever acted on.
type recControl struct {
	mu    sync.Mutex
	calls []string
}

func (c *recControl) rec(op string, id sysapi.ProcID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, fmt.Sprintf("%s %d", op, id.PID))
	return nil
}
func (c *recControl) Suspend(id sysapi.ProcID) error   { return c.rec("suspend", id) }
func (c *recControl) Resume(id sysapi.ProcID) error    { return c.rec("resume", id) }
func (c *recControl) Terminate(id sysapi.ProcID) error { return c.rec("terminate", id) }
func (c *recControl) got() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// frozenJournal freezes two apps of group a and one of b through the fake
// control and returns the journal path; the control's record is then reset.
func frozenJournal(t *testing.T, c *recControl) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "freezes.json")
	fz, err := freezer.New(c, path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0)
	mk := func(pid int) ptable.Proc {
		return ptable.Proc{ID: sysapi.ProcID{PID: pid, Created: at}, PPID: 1, Image: `C:\Apps\x.exe`}
	}
	fz.Freeze("a", []ptable.Proc{mk(101), mk(102)})
	fz.Freeze("b", []ptable.Proc{mk(201)})
	c.mu.Lock()
	c.calls = nil
	c.mu.Unlock()
	if len(fz.Frozen()) != 2 {
		t.Fatalf("setup: frozen %v", fz.Frozen())
	}
	return path
}

func journalLeft(t *testing.T, path string) int {
	t.Helper()
	es, err := freezer.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return len(es)
}

func TestSettleOnQuit(t *testing.T) {
	logf := func(string, ...any) {}
	for _, tc := range []struct {
		name  string
		p     settings.Protection
		calls []string
		left  int
	}{
		{"close terminates while frozen", settings.Protection{OnQuit: "close"},
			[]string{"terminate 101", "terminate 102", "terminate 201"}, 0},
		{"missing value reads close", settings.Protection{},
			[]string{"terminate 101", "terminate 102", "terminate 201"}, 0},
		{"close with KeepFrozen leaves them frozen", settings.Protection{OnQuit: "close", KeepFrozen: true}, nil, 3},
		{"keep leaves them frozen and journaled", settings.Protection{OnQuit: "keep"}, nil, 3},
		{"keep ignores KeepFrozen off too", settings.Protection{OnQuit: "keep", KeepFrozen: false}, nil, 3},
		{"resume resumes each once and clears the journal", settings.Protection{OnQuit: "resume"},
			[]string{"resume 101", "resume 102", "resume 201"}, 0},
		{"resume wins over KeepFrozen", settings.Protection{OnQuit: "resume", KeepFrozen: true},
			[]string{"resume 101", "resume 102", "resume 201"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &recControl{}
			path := frozenJournal(t, c)
			settleFrozenOnQuit(c, nil, path, tc.p, logf)
			if got := c.got(); !slices.Equal(got, tc.calls) {
				t.Fatalf("calls %v, want %v", got, tc.calls)
			}
			if n := journalLeft(t, path); n != tc.left {
				t.Fatalf("journal has %d entries, want %d", n, tc.left)
			}
		})
	}
}

// TestSettleOnQuitEmptyJournal: nothing journaled, nothing done.
func TestSettleOnQuitEmptyJournal(t *testing.T) {
	c := &recControl{}
	for _, v := range []string{"close", "keep", "resume"} {
		settleFrozenOnQuit(c, nil, filepath.Join(t.TempDir(), "none.json"), settings.Protection{OnQuit: v}, func(string, ...any) {})
	}
	if got := c.got(); len(got) != 0 {
		t.Fatalf("calls %v", got)
	}
}

// TestQuitAppliesOnQuitOnlyOnUserQuit: through the daemon, POST /v1/quit
// resumes the frozen app once with onQuit "resume", while ending the
// daemon's context (a service stop or a signal) leaves it frozen.
func TestQuitAppliesOnQuitOnlyOnUserQuit(t *testing.T) {
	for _, viaQuit := range []bool{true, false} {
		t.Run(fmt.Sprintf("userQuit=%v", viaQuit), func(t *testing.T) {
			r := newRig(t)
			c := &recControl{}
			r.opts.hooks.procs = c
			tbl := &stubTable{procs: []ptable.Proc{{ID: sysapi.ProcID{PID: 999999, Created: time.Unix(1_700_000_000, 0)}, PPID: 1,
				Image: `C:\Apps\Fake\fake.exe`}}}
			r.opts.hooks.protect = func(d *protect.Deps) {
				d.Table = tbl
				d.Probe = stubProbes{}
				d.Gateway = func() (string, error) { return "", netwatch.ErrNoGateway }
				d.Bypass = func([]int) map[int]bool { return nil }
			}
			run := r.start()
			p := settings.Protection{Enabled: true, Mode: settings.ModeTunnel, CloseAfterSec: 3600, OnQuit: settings.OnQuitResume,
				Groups: []settings.Group{{ID: "fake", Name: "Fake", Apps: []settings.AppRef{{Path: `C:\Apps\Fake\fake.exe`}},
					Rule: settings.Rule{Countries: []string{"NL"}}}}}
			if st, body := run.call("PUT", "/v1/protection", p); st != 200 {
				t.Fatalf("put = %d %s", st, body)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !slices.Contains(c.got(), "suspend 999999") {
				if time.Now().After(deadline) {
					t.Fatalf("not frozen: %v", c.got())
				}
				time.Sleep(20 * time.Millisecond)
			}
			if viaQuit {
				if st, body := run.call("POST", "/v1/quit", nil); st != 202 {
					t.Fatalf("quit = %d %s", st, body)
				}
				select {
				case err := <-run.done:
					run.done <- err
				case <-time.After(30 * time.Second):
					t.Fatal("no exit after quit")
				}
			} else if err := run.stop(); err != nil {
				t.Fatal(err)
			}
			resumes := strings.Count(strings.Join(c.got(), ","), "resume 999999")
			want := 0
			if viaQuit {
				want = 1
			}
			if resumes != want {
				t.Fatalf("resumes = %d, want %d (calls %v)", resumes, want, c.got())
			}
			if n := journalLeft(t, FreezeJournal(r.dirs, r.opts.Mode)); (n == 0) != viaQuit {
				t.Fatalf("journal entries after exit = %d (userQuit %v)", n, viaQuit)
			}
		})
	}
}

// recBlocker is a NetBlocker that answers ok and records each set.
type recBlocker struct {
	mu   sync.Mutex
	sets [][]sysapi.BlockRule
}

func (b *recBlocker) SetBlocks(_ context.Context, bs []sysapi.BlockRule) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sets = append(b.sets, slices.Clone(bs))
	return nil
}
func (b *recBlocker) ResetConns(context.Context, []int) ([]int, error) { return nil, nil }
func (b *recBlocker) Elevated() sysapi.ProcessControl                  { return nil }
func (b *recBlocker) Status() sysapi.HelperStatus {
	return sysapi.HelperStatus{State: sysapi.StatusOK}
}
func (b *recBlocker) last() ([]sysapi.BlockRule, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.sets) == 0 {
		return nil, 0
	}
	return b.sets[len(b.sets)-1], len(b.sets)
}

// TestQuitSettlesBlocks: the daemon hands its NetBlocker to protection
// (the tunnel is down, so the group is cut), and only a user quit applies
// OnQuit to the cut (D4): "resume" lifts it; a stop leaves it.
func TestQuitSettlesBlocks(t *testing.T) {
	for _, viaQuit := range []bool{true, false} {
		t.Run(fmt.Sprintf("userQuit=%v", viaQuit), func(t *testing.T) {
			r := newRig(t)
			c := &recControl{}
			blk := &recBlocker{}
			r.opts.hooks.procs = c
			r.opts.hooks.netBlocker = blk
			tbl := &stubTable{procs: []ptable.Proc{{ID: sysapi.ProcID{PID: 999999, Created: time.Unix(1_700_000_000, 0)}, PPID: 1,
				Image: `C:\Apps\Fake\fake.exe`}}}
			r.opts.hooks.protect = func(d *protect.Deps) {
				d.Table = tbl
				d.Probe = stubProbes{}
				d.Gateway = func() (string, error) { return "", netwatch.ErrNoGateway }
				d.Bypass = func([]int) map[int]bool { return nil }
			}
			run := r.start()
			p := settings.Protection{Enabled: true, Mode: settings.ModeTunnel, CloseAfterSec: 3600, OnQuit: settings.OnQuitResume,
				Groups: []settings.Group{{ID: "fake", Name: "Fake", Apps: []settings.AppRef{{Path: `C:\Apps\Fake\fake.exe`}},
					Rule: settings.Rule{Countries: []string{"NL"}}}}}
			if st, body := run.call("PUT", "/v1/protection", p); st != 200 {
				t.Fatalf("put = %d %s", st, body)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				if bs, _ := blk.last(); len(bs) == 1 && bs[0].Group == "fake" && bs[0].Level == "cut" {
					break
				}
				if time.Now().After(deadline) {
					bs, _ := blk.last()
					t.Fatalf("not cut: %+v", bs)
				}
				time.Sleep(20 * time.Millisecond)
			}
			if slices.Contains(c.got(), "suspend 999999") {
				t.Fatal("frozen under OnProblem block")
			}
			_, n := blk.last()
			if viaQuit {
				if st, body := run.call("POST", "/v1/quit", nil); st != 202 {
					t.Fatalf("quit = %d %s", st, body)
				}
				select {
				case err := <-run.done:
					run.done <- err
				case <-time.After(30 * time.Second):
					t.Fatal("no exit after quit")
				}
			} else if err := run.stop(); err != nil {
				t.Fatal(err)
			}
			bs, m := blk.last()
			if viaQuit && (m == n || len(bs) != 0) {
				t.Fatalf("after the quit: %+v (%d sets, %d before)", bs, m, n)
			}
			if !viaQuit && (len(bs) != 1 || bs[0].Level != "cut") {
				t.Fatalf("after a stop: %+v, want the cut left in place", bs)
			}
		})
	}
}

// D6 (task 7 findings r1 I1): a process a polite close asked, frozen again
// while the cut was in doubt (journal mark pending), is never terminated by
// the quit settle: it stays frozen and journaled; the others close.
func TestSettleOnQuitNeverTerminatesPending(t *testing.T) {
	c := &recControl{}
	path := frozenJournal(t, c)
	fz, err := freezer.New(c, path)
	if err != nil {
		t.Fatal(err)
	}
	asked := ptable.Proc{ID: sysapi.ProcID{PID: 103, Created: time.Unix(1_700_000_000, 0)}, PPID: 1, Image: `C:\Apps\x.exe`}
	fz.FreezePending("a", []ptable.Proc{asked})
	c.mu.Lock()
	c.calls = nil
	c.mu.Unlock()
	settleFrozenOnQuit(c, nil, path, settings.Protection{OnQuit: "close"}, func(string, ...any) {})
	if got := c.got(); !slices.Equal(got, []string{"terminate 101", "terminate 102", "terminate 201"}) {
		t.Fatalf("calls %v", got)
	}
	if es, _ := freezer.Load(path); len(es) != 1 || es[0].ID.PID != 103 || !es[0].Pending {
		t.Fatalf("journal %+v", es)
	}
}
