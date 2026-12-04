//go:build systemtest && windows

package daemon

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/proc/testguard"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

// guardedProcs is the live process control behind testguard: anything this
// test did not spawn is refused before any OS call.
type guardedProcs struct{}

func (guardedProcs) Suspend(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return freeze.Suspend(id)
}

func (guardedProcs) Resume(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return freeze.Resume(id)
}

func (guardedProcs) Terminate(id sysapi.ProcID) error {
	if err := testguard.Check(id); err != nil {
		return err
	}
	return freeze.Terminate(id)
}

// switchProbes answers the IP checks with an allowed (NL) or a home (RU)
// address.
type switchProbes struct{ bad atomic.Bool }

var (
	sysNL = netip.MustParseAddr("203.0.113.10")
	sysRU = netip.MustParseAddr("198.51.100.7")
)

func (s *switchProbes) IP(_ context.Context, _ protect.PathSpec, family int, gen uint64) probe.Result {
	if family == 6 {
		return probe.Result{Gen: gen, Status: probe.StatusNone}
	}
	a := sysNL
	if s.bad.Load() {
		a = sysRU
	}
	return probe.Result{Gen: gen, Status: probe.StatusOK, Answers: []rules.Answer{{Service: "a", Addr: a}, {Service: "b", Addr: a}}}
}
func (*switchProbes) Trace(_ context.Context, _ protect.PathSpec, _ string, gen uint64) probe.TraceResult {
	return probe.TraceResult{Gen: gen, Status: probe.StatusUnknown}
}
func (*switchProbes) Resolver(context.Context, uint64) probe.DNSResult {
	return probe.DNSResult{Status: probe.StatusUnknown}
}
func (*switchProbes) TimeZone() string                               { return "" }
func (*switchProbes) SystemProxyURL() string                         { return "" }
func (*switchProbes) Proxied(context.Context, protect.PathSpec) bool { return true }
func (*switchProbes) Country(a netip.Addr) string {
	if a == sysNL {
		return "NL"
	}
	return "RU"
}

// TestLiveProtectionFreezesAndClosesOwnChild runs the whole daemon (safe
// mode for everything else) with the live process control behind
// testguard and the real process table: a group whose rule is the path of
// this test's own testguard child freezes it when the exit goes bad (its
// counter stops) and "close now" ends it while frozen.
func TestLiveProtectionFreezesAndClosesOwnChild(t *testing.T) {
	systest.Require(t)
	counter := filepath.Join(t.TempDir(), "counter")
	id := testguard.Spawn(t, "child", "-counter", counter)
	waitCounter(t, counter, 0)
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(id.PID))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	image := ""
	procs, err := ptable.New().Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		if p.ID.PID == id.PID && p.ID.Created.Equal(id.Created) {
			image = p.Image
		}
	}
	if image == "" {
		t.Fatal("the child is not in the process table")
	}

	r := newRig(t)
	ps := &switchProbes{}
	r.opts.hooks.procs = guardedProcs{}
	r.opts.hooks.protect = func(d *protect.Deps) {
		d.Probe = ps
		d.Gateway = func() (string, error) { return "", netwatch.ErrNoGateway }
	}
	run := r.start()
	p := settings.Protection{Enabled: true, Mode: settings.ModeProtectionOnly, CloseAfterSec: 600,
		Groups: []settings.Group{{ID: "child", Name: "Child", Apps: []settings.AppRef{{Path: image}},
			Rule: settings.Rule{Countries: []string{"NL"}}}}}
	if st, body := run.call("PUT", "/v1/protection", p); st != 200 {
		t.Fatalf("put = %d %s", st, body)
	}
	state := func() protect.GroupView {
		var v protect.View
		_, body := run.call("GET", "/v1/protection", nil)
		if json.Unmarshal(body, &v) != nil || len(v.Groups) != 1 {
			t.Fatalf("view %s", body)
		}
		return v.Groups[0]
	}
	waitGroup := func(want string) {
		deadline := time.Now().Add(30 * time.Second)
		for string(state().State) != want {
			if time.Now().After(deadline) {
				t.Fatalf("group %+v, want %s", state(), want)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitGroup("ok")
	ps.bad.Store(true)
	waitGroup("suspect")
	if a := state().Apps; len(a) != 1 || a[0].Status != protect.StatusFrozen || a[0].Procs != 1 {
		t.Fatalf("apps %+v, want one frozen", a)
	}
	b1 := readCounterRaw(t, counter)
	time.Sleep(time.Second)
	if b2 := readCounterRaw(t, counter); b2 != b1 {
		t.Fatalf("counter moved while frozen: %q -> %q", b1, b2)
	}
	if st, body := run.call("POST", "/v1/protection/close", map[string]string{"group": "child"}); st != 200 {
		t.Fatalf("close = %d %s", st, body)
	}
	if ev, err := windows.WaitForSingleObject(h, 10_000); err != nil || ev != windows.WAIT_OBJECT_0 {
		t.Fatalf("the child did not exit after close: %d %v", ev, err)
	}
	if es, err := freezer.Load(FreezeJournal(r.dirs, r.opts.Mode)); err != nil || len(es) != 0 {
		t.Fatalf("journal after close: %+v %v", es, err)
	}
}

func readCounterRaw(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func waitCounter(t *testing.T, path string, last int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > last {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("counter %s did not advance", path)
}
