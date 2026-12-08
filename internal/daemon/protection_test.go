package daemon

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// TestWebViewDataDirNeverEmpty: an empty web-view folder would let a user
// rule match our own WebView2 (K1); it is derived for every environment.
func TestWebViewDataDirNeverEmpty(t *testing.T) {
	envs := []map[string]string{
		{"LOCALAPPDATA": `C:\Users\u\AppData\Local`},
		{"LOCALAPPDATA": `C:\Users\u\AppData\Local\`},
		{"USERPROFILE": `C:\Users\u`},
		{},
	}
	for i, e := range envs {
		got := webViewDataDir(func(k string) string { return e[k] })
		if got == "" || !strings.HasSuffix(got, `\dev.zatvor.ui\EBWebView`) {
			t.Errorf("env %d: %q", i, got)
		}
		if i < 3 && got != `C:\Users\u\AppData\Local\dev.zatvor.ui\EBWebView` {
			t.Errorf("env %d: %q, want the LOCALAPPDATA folder", i, got)
		}
	}
	at := time.Unix(1_700_000_000, 0)
	o := ownProcs(`C:\Program Files\Zatvor\zatvord.exe`, func(string) string { return "" },
		sysapi.ProcID{PID: os.Getpid(), Created: at}, sysapi.ProcID{PID: 77, Created: at}, sysapi.ProcID{PID: 88, Created: at})
	if o.WebViewDataDir == "" || o.InstallDir == "" {
		t.Fatalf("own %+v has an empty folder", o)
	}
	pids := map[int]bool{}
	for _, id := range o.PIDs {
		pids[id.PID] = true
	}
	if !pids[os.Getpid()] || !pids[77] || !pids[88] || len(pids) != 3 {
		t.Fatalf("own PIDs %+v, want this daemon, the supervisor and Xray", o.PIDs)
	}
	for _, id := range o.PIDs {
		if !id.Created.Equal(at) {
			t.Fatalf("own PID %+v lost its creation time", id)
		}
	}
	// A supervisor PID that names no older process matches nothing.
	if s := supervisorProc(os.Getpid(), time.Unix(1, 0)); !s.Created.IsZero() {
		t.Fatalf("supervisor %+v: not older than the daemon, yet pinned", s)
	}
	if o := ownProcs("", func(string) string { return "" }, sysapi.ProcID{PID: os.Getpid()}, sysapi.ProcID{}, sysapi.ProcID{}); len(o.PIDs) != 1 {
		t.Fatalf("without supervisor and Xray: %+v", o.PIDs)
	}
}

type stubTable struct {
	mu    sync.Mutex
	procs []ptable.Proc
}

func (s *stubTable) Snapshot() ([]ptable.Proc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ptable.Proc(nil), s.procs...), nil
}

type stubProbes struct{}

func (stubProbes) IP(_ context.Context, _ protect.PathSpec, family int, gen uint64) probe.Result {
	return probe.Result{Gen: gen, Status: probe.StatusNone}
}
func (stubProbes) Trace(_ context.Context, _ protect.PathSpec, _ string, gen uint64) probe.TraceResult {
	return probe.TraceResult{Gen: gen, Status: probe.StatusUnknown}
}
func (stubProbes) Resolver(context.Context, uint64) probe.DNSResult {
	return probe.DNSResult{Status: probe.StatusUnknown}
}
func (stubProbes) TimeZone() string                               { return "" }
func (stubProbes) Country(netip.Addr) string                      { return "" }
func (stubProbes) SystemProxyURL() string                         { return "" }
func (stubProbes) Proxied(context.Context, protect.PathSpec) bool { return true }

// TestProtectionWired: the API reaches the manager, a configuration is
// saved to settings.json and undone, PUT /v1/settings leaves protection
// alone, a freeze in safe mode only goes to the Recorder's log and the
// manager's events reach the history, and the engine has its failover.
func TestProtectionWired(t *testing.T) {
	r := newRig(t)
	tbl := &stubTable{procs: []ptable.Proc{{ID: sysapi.ProcID{PID: 999999, Created: time.Unix(1_700_000_000, 0)}, PPID: 1,
		Image: `C:\Apps\Fake\fake.exe`}}}
	r.opts.hooks.protect = func(d *protect.Deps) {
		d.Table = tbl
		d.Probe = stubProbes{}
		d.Gateway = func() (string, error) { return "", netwatch.ErrNoGateway }
		d.Bypass = func([]int) map[int]bool { return nil }
	}
	var failover bool
	prev := r.opts.hooks.engine
	r.opts.hooks.engine = func(d *engine.Deps) { prev(d); failover = d.Failover != nil }
	run := r.start()
	if !failover {
		t.Fatal("the engine has no failover")
	}

	p := settings.Protection{Enabled: true, Mode: settings.ModeTunnel, CloseAfterSec: 60,
		Groups: []settings.Group{{ID: "fake", Name: "Fake", Apps: []settings.AppRef{{Path: `C:\Apps\Fake\fake.exe`}},
			Rule: settings.Rule{Countries: []string{"NL"}}}}}
	if st, body := run.call("PUT", "/v1/protection", p); st != 200 || !strings.Contains(string(body), `"id":"fake"`) {
		t.Fatalf("put = %d %s", st, body)
	}
	disk, err := settings.Load(filepath.Join(r.dirs.Data, SettingsFile))
	if err != nil || len(disk.Protection.Groups) != 1 {
		t.Fatalf("settings.json protection %+v %v", disk.Protection, err)
	}
	// The tunnel is down (never connected): the group freezes; safe mode
	// records the suspend only.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var v protect.View
		_, body := run.call("GET", "/v1/protection", nil)
		if json.Unmarshal(body, &v) == nil && len(v.Groups) == 1 && v.Groups[0].State == "suspect" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not frozen: %s", body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	logb, _ := os.ReadFile(filepath.Join(r.dirs.Logs, SafeModeLog))
	if !strings.Contains(string(logb), `"op":"proc.suspend"`) {
		t.Fatalf("safe-mode log lacks proc.suspend: %s", logb)
	}
	var hist struct{ Events []history.Event }
	_, body := run.call("GET", "/v1/history", nil)
	if json.Unmarshal(body, &hist) != nil || len(hist.Events) == 0 {
		t.Fatalf("history %s", body)
	}
	found := false
	for _, e := range hist.Events {
		found = found || (e.Kind == history.KindFrozen && len(e.Apps) == 1 && e.Apps[0] == "fake.exe")
	}
	if !found {
		t.Fatalf("no frozen event with its app: %s", body)
	}

	// PUT /v1/settings never changes protection.
	s := disk
	s.Protection.Groups = nil
	if st, body := run.call("PUT", "/v1/settings", s); st != 200 {
		t.Fatalf("put settings = %d %s", st, body)
	}
	if disk, _ = settings.Load(filepath.Join(r.dirs.Data, SettingsFile)); len(disk.Protection.Groups) != 1 {
		t.Fatal("PUT /v1/settings changed the protection groups")
	}

	if st, body := run.call("POST", "/v1/protection/undo", nil); st != 200 {
		t.Fatalf("undo = %d %s", st, body)
	}
	if disk, _ = settings.Load(filepath.Join(r.dirs.Data, SettingsFile)); len(disk.Protection.Groups) != 0 || disk.Protection.Enabled {
		t.Fatalf("after undo: %+v", disk.Protection)
	}
	if st, body := run.call("POST", "/v1/protection/undo", nil); st != 409 {
		t.Fatalf("second undo = %d %s", st, body)
	}
	if st, body := run.call("GET", "/v1/apps", nil); st != 200 || !strings.Contains(string(body), `"id":"claude"`) {
		t.Fatalf("apps = %d %s", st, body)
	}
	if st, body := run.call("POST", "/v1/protection/pause", map[string]int{"minutes": 15}); st != 200 || !strings.Contains(string(body), "pausedUntil") {
		t.Fatalf("pause = %d %s", st, body)
	}
}

// TestProtectionSeesDevTools: the manager's DevToolsOn follows the
// dev-tools routing state, which decides an env app's probe path in our
// tunnel mode (final re-review C1).
func TestProtectionSeesDevTools(t *testing.T) {
	r := newRig(t)
	var devOn func() bool
	r.opts.hooks.protect = func(d *protect.Deps) {
		devOn = d.DevToolsOn
		d.Table = &stubTable{}
		d.Probe = stubProbes{}
		d.Gateway = func() (string, error) { return "", netwatch.ErrNoGateway }
		d.Bypass = func([]int) map[int]bool { return nil }
	}
	run := r.start()
	if devOn == nil {
		t.Fatal("DevToolsOn is not wired")
	}
	if devOn() {
		t.Fatal("dev tools on at start with the setting off")
	}
	if st, body := run.call("POST", "/v1/devtools", map[string]bool{"on": true}); st != 200 {
		t.Fatalf("devtools on: %d %s", st, body)
	}
	if !devOn() {
		t.Fatal("DevToolsOn false after dev tools were turned on")
	}
	if st, body := run.call("POST", "/v1/devtools", map[string]bool{"on": false}); st != 200 {
		t.Fatalf("devtools off: %d %s", st, body)
	}
	if devOn() {
		t.Fatal("DevToolsOn true after dev tools were turned off")
	}
}

// exitProbes answers every IPv4 check with the exit the rig's engine check
// reports (203.0.113.9), so a tunnel-only group is ok while connected.
type exitProbes struct{ stubProbes }

func (exitProbes) IP(_ context.Context, _ protect.PathSpec, family int, gen uint64) probe.Result {
	if family == 6 {
		return probe.Result{Gen: gen, Status: probe.StatusNone}
	}
	a := netip.MustParseAddr("203.0.113.9")
	return probe.Result{Gen: gen, Status: probe.StatusOK, Answers: []rules.Answer{{Service: "a", Addr: a}, {Service: "b", Addr: a}}}
}

// TestTunnelDropFreezesWithTheEngineEvent: the event pump passes every
// engine event to protection, so a disconnect freezes a tunnel-only group
// at once (spec §7: no polling for tunnel loss), well before the 2 s scan
// of an all-ok manager. Three drops: by the scan alone each would land
// within the bound only by chance.
func TestTunnelDropFreezesWithTheEngineEvent(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	tbl := &stubTable{procs: []ptable.Proc{{ID: sysapi.ProcID{PID: 999999, Created: time.Unix(1_700_000_000, 0)}, PPID: 1,
		Image: `C:\Apps\Fake\fake.exe`}}}
	r.opts.hooks.protect = func(d *protect.Deps) {
		d.Table = tbl
		d.Probe = exitProbes{}
		d.Gateway = func() (string, error) { return "", netwatch.ErrNoGateway }
		d.Bypass = func([]int) map[int]bool { return nil }
	}
	run := r.start()
	p := settings.Protection{Enabled: true, Mode: settings.ModeTunnel, CloseAfterSec: 600,
		Groups: []settings.Group{{ID: "fake", Name: "Fake", Apps: []settings.AppRef{{Path: `C:\Apps\Fake\fake.exe`}},
			Rule: settings.Rule{TunnelOnly: true}}}}
	if st, body := run.call("PUT", "/v1/protection", p); st != 200 {
		t.Fatalf("put = %d %s", st, body)
	}
	state := func() string {
		var v protect.View
		_, body := run.call("GET", "/v1/protection", nil)
		if json.Unmarshal(body, &v) != nil || len(v.Groups) != 1 {
			t.Fatalf("view %s", body)
		}
		return string(v.Groups[0].State)
	}
	waitState := func(want string, within time.Duration) time.Duration {
		start := time.Now()
		for {
			if s := state(); s == want {
				return time.Since(start)
			} else if time.Since(start) > within {
				t.Fatalf("group %s after %v, want %s", s, within, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	const bound = 500 * time.Millisecond
	for i := range 3 {
		run.connect(id)
		waitState("ok", 15*time.Second)
		time.Sleep(2500 * time.Millisecond) // all ok: the manager scans every 2 s now
		if st, body := run.call("POST", "/v1/disconnect", nil); st != 200 {
			t.Fatalf("disconnect = %d %s", st, body)
		}
		if took := waitState("suspect", 5*time.Second); took > bound {
			t.Fatalf("drop %d: frozen %v after the disconnect, want within %v (the engine event)", i+1, took, bound)
		} else {
			t.Logf("drop %d: frozen %v after the disconnect", i+1, took)
		}
	}
}
