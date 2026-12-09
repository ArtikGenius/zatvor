package daemon

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/diag"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/gen"
	"github.com/ArtikGenius/zatvor/internal/geo/assets"
	"github.com/ArtikGenius/zatvor/internal/geo/merge"
	"github.com/ArtikGenius/zatvor/internal/instance"
	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/ArtikGenius/zatvor/internal/link"
	"github.com/ArtikGenius/zatvor/internal/ojson"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/rotlog"
	"github.com/ArtikGenius/zatvor/internal/safemode"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/sysproxy"
	"github.com/ArtikGenius/zatvor/internal/xraybin"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

const testLink = "vless://REPLACE_ME_uuid@reality.example.com:443?encryption=none&flow=xtls-rprx-vision&security=reality&sni=www.example.org&fp=chrome&pbk=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&sid=ab12&spx=%2F&type=tcp#r"

// ---- fakes: Xray runner, geo, system proxy ----

type fakeRunner struct {
	mu    sync.Mutex
	ev    chan xrayrun.Event
	stops int
	cfg   []byte // the config of the last Start
}

func (r *fakeRunner) Start(ctx context.Context, cfg []byte, ready xrayrun.ReadyCheck) error {
	r.mu.Lock()
	r.cfg = append([]byte(nil), cfg...)
	r.mu.Unlock()
	r.ev <- xrayrun.Event{Kind: xrayrun.Started}
	return nil
}

func (r *fakeRunner) lastConfig() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

func (r *fakeRunner) Stop(time.Duration) error {
	r.mu.Lock()
	r.stops++
	r.mu.Unlock()
	return nil
}

func (r *fakeRunner) Events() <-chan xrayrun.Event { return r.ev }

type fakeGeo struct{}

func (fakeGeo) Prepare([]byte, *assets.ProfileGeo) (string, []merge.MissingTagError, error) {
	return "geo-set", nil, nil
}
func (fakeGeo) NeedsBootstrap([]byte, assets.ProfileGeo) bool { return false }
func (fakeGeo) Fetch(context.Context, assets.ProfileGeo, subfetch.Dialer) error {
	return nil
}

// fakeProxy is a SystemProxy over memory. check runs at every set.
type fakeProxy struct {
	mu    sync.Mutex
	lan   sysapi.ProxyState
	sets  []sysapi.ProxyState
	check func(sysapi.ProxyState)
}

func (p *fakeProxy) Get() (sysapi.ProxyState, error) { return p.GetConn("") }
func (p *fakeProxy) Set(s sysapi.ProxyState) error   { return p.SetConn("", s) }
func (p *fakeProxy) Connections() ([]string, error) {
	return nil, fmt.Errorf("fake: %w", sysapi.ErrRASUnavailable)
}

func (p *fakeProxy) GetConn(name string) (sysapi.ProxyState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if name != "" {
		return sysapi.ProxyState{}, errors.New("fake: no such connection")
	}
	return p.lan, nil
}

func (p *fakeProxy) SetConn(name string, s sysapi.ProxyState) error {
	if p.check != nil {
		p.check(s)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if name != "" {
		return errors.New("fake: no such connection")
	}
	p.lan = s
	p.sets = append(p.sets, s)
	return nil
}

func (p *fakeProxy) LAN() sysapi.ProxyState { p.mu.Lock(); defer p.mu.Unlock(); return p.lan }

// ---- the rig: temp roots, a fake home, the daemon in a goroutine ----

type rig struct {
	t      *testing.T
	base   string
	dirs   appdir.Dirs
	home   string
	opts   Options
	runner *fakeRunner
	shows  chan struct{}
	addr   chan string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	base := t.TempDir()
	dirs, err := appdir.Resolve(filepath.Join(base, "data"))
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	for _, f := range []struct{ path, body string }{
		{".bashrc", "# the user's bashrc\nalias ll='ls -l'\n"},
		{filepath.Join(".claude", "settings.json"), "{\n  \"model\": \"x\"\n}\n"},
		{filepath.Join("Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1"), "# the user's profile\r\n"},
		{filepath.Join("AppData", "Code", "User", "settings.json"), "{\n    // keep me\n    \"editor.tabSize\": 2\n}\n"},
	} {
		p := filepath.Join(home, f.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &rig{t: t, base: base, dirs: dirs, home: home,
		runner: &fakeRunner{ev: make(chan xrayrun.Event, 64)},
		shows:  make(chan struct{}, 8), addr: make(chan string, 1)}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	r.opts = Options{
		Dirs:    dirs,
		Mode:    safemode.Safe,
		Version: "0.0.0-test",
		Env:     func(string) string { return "" },
		Log:     io.Discard,
		hooks: &hooks{
			lockName: testLockName(dirs, hex.EncodeToString(rnd[:])),
			roots: &devRoots{Home: home, Documents: filepath.Join(home, "Documents"),
				AppData: filepath.Join(home, "AppData")},
			machineID: "test-machine",
			engine: func(d *engine.Deps) {
				d.Assets = fakeGeo{}
				d.NewRunner = func(string) engine.Runner { return r.runner }
				d.XrayTest = func(context.Context, []byte, string) error { return nil }
				d.Ready = func(gen.Input) xrayrun.ReadyCheck { return func(context.Context) error { return nil } }
				d.Checker = func(context.Context, subfetch.Dialer) engine.CheckResult {
					return engine.CheckResult{Status: engine.OK, IPv4: "203.0.113.9"}
				}
				d.Volume = func(context.Context, subfetch.Dialer) error { return nil }
			},
			started: func(addr string) { r.addr <- addr },
			onShow:  func() { r.shows <- struct{}{} },
		},
	}
	return r
}

// testLockName is a lock of this test only: on Windows the mutex name is
// per user, not per data dir.
func testLockName(dirs appdir.Dirs, rnd string) string {
	if runtime.GOOS == "windows" {
		return "ZatvorTest-" + rnd
	}
	return instance.Name(dirs)
}

// seed stores one subscription with one link profile and returns its ID.
func (r *rig) seed() string {
	r.t.Helper()
	n, err := link.Parse(testLink)
	if err != nil {
		r.t.Fatal(err)
	}
	st, err := openStore(r.opts, func(string, ...any) {})
	if err != nil {
		r.t.Fatal(err)
	}
	sub := profile.Subscription{ID: "sub-1", URL: "https://sub.example.com/s/abc", SendDevice: true,
		Profiles: []profile.Profile{{ID: "prof-1", Name: "Test", SubscriptionID: "sub-1", Node: &n,
			RoutingSource: profile.Source{Kind: profile.SourcePreset, Preset: profile.PresetAllExceptRU}}}}
	if err := st.Save([]profile.Subscription{sub}); err != nil {
		r.t.Fatal(err)
	}
	return "prof-1"
}

func (r *rig) saveSettings(edit func(*settings.Settings)) {
	r.t.Helper()
	s := settings.Defaults()
	edit(&s)
	if err := settings.Save(filepath.Join(r.dirs.Data, SettingsFile), s); err != nil {
		r.t.Fatal(err)
	}
}

type running struct {
	r      *rig
	cancel context.CancelFunc
	done   chan error
	addr   string
}

func (r *rig) start() *running {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, r.opts) }()
	select {
	case addr := <-r.addr:
		run := &running{r: r, cancel: cancel, done: done, addr: addr}
		r.t.Cleanup(func() { cancel(); <-done })
		return run
	case err := <-done:
		cancel()
		r.t.Fatalf("Run returned before the API started: %v", err)
	case <-time.After(20 * time.Second):
		cancel()
		r.t.Fatal("the daemon did not start")
	}
	return nil
}

func (run *running) stop() error {
	run.r.t.Helper()
	run.cancel()
	select {
	case err := <-run.done:
		run.done <- err // for the cleanup
		return err
	case <-time.After(30 * time.Second):
		run.r.t.Fatal("the daemon did not stop")
		return nil
	}
}

// call sends one API request with the daemon's token.
func (run *running) call(method, path string, body any) (int, []byte) {
	t := run.r.t
	t.Helper()
	tok, err := api.ReadToken(run.r.dirs)
	if err != nil {
		t.Fatal(err)
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+run.addr+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	c := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 20 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (run *running) connect(id string) {
	run.r.t.Helper()
	if st, body := run.call("POST", "/v1/connect", map[string]string{"profile": id}); st != 200 {
		run.r.t.Fatalf("connect: %d %s", st, body)
	}
}

func pending(t *testing.T, dir string) []journal.Entry {
	t.Helper()
	j, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := j.Pending()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// snapshot hashes every file under root except those under skip.
func snapshot(t *testing.T, root, skip string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == skip {
			return filepath.SkipDir
		}
		if d.IsDir() {
			out[p] = "dir"
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fi, _ := d.Info()
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:]) + " " + fi.ModTime().String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func recorded(t *testing.T, dirs appdir.Dirs) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(dirs.Logs, SafeModeLog))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("safe-mode log line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

// ---- tests ----

func TestStartRevertsPendingJournal(t *testing.T) {
	r := newRig(t)
	prev := sysapi.ProxyState{Enabled: true, Server: "198.51.100.7:3128", Bypass: []string{"<local>"}}
	ours := sysproxy.Ours(31001)
	fp := &fakeProxy{lan: ours}
	fp.check = func(sysapi.ProxyState) {
		if _, err := os.Stat(filepath.Join(r.dirs.Run, api.DiscoveryFile)); err == nil {
			t.Error("the system proxy was restored after the API started")
		}
	}
	r.opts.hooks.sysProxy = fp
	j, err := journal.Open(filepath.Join(r.dirs.Journal, "safe"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Begin(journal.Entry{Kind: sysproxy.Kind, Target: "lan", Prev: mustJSON(t, prev), Applied: mustJSON(t, ours)}); err != nil {
		t.Fatal(err)
	}

	run := r.start()
	if got := fp.LAN(); got.Server != prev.Server || !got.Enabled || len(got.Bypass) != 1 {
		t.Fatalf("LAN after start = %+v, want the journaled previous value %+v", got, prev)
	}
	if p := pending(t, filepath.Join(r.dirs.Journal, "safe")); len(p) != 0 {
		t.Fatalf("pending after start = %d entries, want 0", len(p))
	}
	if err := run.stop(); err != nil {
		t.Fatalf("Run = %v", err)
	}
}

func TestSafeStartLeavesLiveJournal(t *testing.T) {
	// R16: safe mode never opens or reverts the live journal.
	r := newRig(t)
	live := filepath.Join(r.dirs.Journal, "live")
	j, err := journal.Open(live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Begin(journal.Entry{Kind: sysproxy.Kind, Target: "lan",
		Prev: mustJSON(t, sysapi.ProxyState{}), Applied: mustJSON(t, sysproxy.Ours(31001))}); err != nil {
		t.Fatal(err)
	}
	run := r.start()
	if err := run.stop(); err != nil {
		t.Fatal(err)
	}
	if p := pending(t, live); len(p) != 1 {
		t.Fatalf("live journal pending = %d, want 1 (untouched)", len(p))
	}
}

func TestSafeModeTouchesNothingOutsideDirs(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	r.saveSettings(func(s *settings.Settings) { s.DevTools = true })
	before := snapshot(t, r.base, r.dirs.Data)

	run := r.start()
	run.connect(id)
	if st, body := run.call("POST", "/v1/devtools", map[string]bool{"on": true}); st != 200 {
		t.Fatalf("devtools on: %d %s", st, body)
	}
	waitState(t, r.dirs, func(s string) bool { return strings.HasPrefix(s, "http://127.0.0.1:") })
	if err := run.stop(); err != nil {
		t.Fatalf("Run = %v", err)
	}

	if after := snapshot(t, r.base, r.dirs.Data); fmt.Sprint(after) != fmt.Sprint(before) {
		for p, v := range after {
			if before[p] != v {
				t.Errorf("changed outside Dirs: %s", p)
			}
		}
		for p := range before {
			if _, ok := after[p]; !ok {
				t.Errorf("removed outside Dirs: %s", p)
			}
		}
	}

	var proxySet, fileWrite bool
	for _, m := range recorded(t, r.dirs) {
		op, _ := m["op"].(string)
		args, _ := m["args"].(map[string]any)
		switch op {
		case "proxy.set", "proxy.set_conn":
			st := args
			if s, ok := args["state"].(map[string]any); ok {
				st = s
			}
			if srv, _ := st["server"].(string); strings.HasPrefix(srv, "127.0.0.1:") && st["enabled"] == true {
				proxySet = true
			}
		case "file.write":
			if p, _ := args["path"].(string); strings.HasPrefix(p, r.home) {
				fileWrite = true
			}
		}
	}
	if !proxySet {
		t.Error("safe-mode.jsonl has no system proxy Set of our inbound")
	}
	if !fileWrite {
		t.Error("safe-mode.jsonl has no recorded dev-tool file write")
	}
}

// waitState waits until the devtools state file satisfies ok, and returns it.
func waitState(t *testing.T, dirs appdir.Dirs, ok func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(filepath.Join(dirs.Run, StateFileName))
		if ok(string(b)) {
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("state file = %q", b)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestExitRevertsAll(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	user := sysapi.ProxyState{AutoDetect: true}
	fp := &fakeProxy{lan: user}
	r.opts.hooks.sysProxy = fp
	run := r.start()
	run.connect(id)
	if st, body := run.call("POST", "/v1/devtools", map[string]bool{"on": true}); st != 200 {
		t.Fatalf("devtools on: %d %s", st, body)
	}
	if got := fp.LAN(); !got.Enabled {
		t.Fatalf("LAN while connected = %+v, want ours", got)
	}
	waitState(t, r.dirs, func(s string) bool { return s != "" })
	if p := pending(t, filepath.Join(r.dirs.Journal, "safe")); len(p) == 0 {
		t.Fatal("nothing journaled while connected")
	}
	if err := run.stop(); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if got := fp.LAN(); got.Enabled || !got.AutoDetect {
		t.Fatalf("LAN after exit = %+v, want the user's %+v", got, user)
	}
	if p := pending(t, filepath.Join(r.dirs.Journal, "safe")); len(p) != 0 {
		t.Fatalf("pending after exit = %+v, want none", p)
	}
	if b, _ := os.ReadFile(filepath.Join(r.dirs.Run, StateFileName)); len(b) != 0 {
		t.Fatalf("state file after exit = %q, want empty", b)
	}
	if _, err := os.Stat(filepath.Join(r.dirs.Run, api.DiscoveryFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("api.json after exit: %v", err)
	}
	r.runner.mu.Lock()
	stops := r.runner.stops
	r.runner.mu.Unlock()
	if stops == 0 {
		t.Fatal("Xray was not stopped on exit")
	}
}

func TestSecondStartForwards(t *testing.T) {
	r := newRig(t)
	r.start()
	second := r.opts
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := Run(ctx, second); err != nil {
		t.Fatalf("second Run = %v, want nil after forwarding", err)
	}
	select {
	case <-r.shows:
	case <-time.After(5 * time.Second):
		t.Fatal("the running daemon got no show request")
	}
}

func TestLiveRefusedWithoutAllowLive(t *testing.T) {
	r := newRig(t)
	r.opts.Mode = safemode.Live
	r.opts.Env = func(string) string { return "" } // no ZATVOR_ALLOW_LIVE
	err := Run(context.Background(), r.opts)
	if !errors.Is(err, ErrLiveRefused) {
		t.Fatalf("Run in live mode without ZATVOR_ALLOW_LIVE = %v, want ErrLiveRefused", err)
	}
	if _, err := os.Stat(filepath.Join(r.dirs.Journal, "live")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a refused live start opened the live journal")
	}
	if _, err := os.Stat(filepath.Join(r.dirs.Run, api.DiscoveryFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a refused live start started the API")
	}
}

func TestConnectUnknownProfileNotFound(t *testing.T) {
	r := newRig(t)
	r.seed()
	run := r.start()
	st, body := run.call("POST", "/v1/connect", map[string]string{"profile": "nope"})
	if st != http.StatusNotFound || !strings.Contains(string(body), `"not_found"`) {
		t.Fatalf("connect unknown = %d %s, want 404 not_found", st, body)
	}
}

func TestPersistsLocalAPIPort(t *testing.T) {
	r := newRig(t)
	run := r.start()
	s, err := settings.Load(filepath.Join(r.dirs.Data, SettingsFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := run.addr; fmt.Sprintf("127.0.0.1:%d", s.LocalAPIPort) != want {
		t.Fatalf("LocalAPIPort = %d, want the port of %s", s.LocalAPIPort, want)
	}
	for _, p := range []int{s.Ports.Mixed, s.Ports.Probe, s.Ports.DevTools, s.Ports.API} {
		if p == s.LocalAPIPort || p == 0 {
			t.Fatalf("Xray ports %+v vs local API port %d", s.Ports, s.LocalAPIPort)
		}
	}
}

func TestPutSettingsValidates(t *testing.T) {
	r := newRig(t)
	run := r.start()
	cur := func() settings.Settings {
		s, err := settings.Load(filepath.Join(r.dirs.Data, SettingsFile))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := cur()
	for name, edit := range map[string]func(*settings.Settings){
		"version 0":       func(s *settings.Settings) { s.Version = 0 },
		"newer version":   func(s *settings.Settings) { s.Version = settings.CurrentVersion + 1 },
		"bad theme":       func(s *settings.Settings) { s.UI.Theme = "neon" },
		"bad lang":        func(s *settings.Settings) { s.UI.Lang = "de" },
		"duplicate ports": func(s *settings.Settings) { s.Ports.Probe = s.Ports.Mixed },
		"port too big":    func(s *settings.Settings) { s.Ports.Mixed = 70000 },
		"bad log level":   func(s *settings.Settings) { s.LogLevel = "loud" },
		"api on xray":     func(s *settings.Settings) { s.LocalAPIPort = s.Ports.Mixed },
	} {
		s := base
		edit(&s)
		if st, body := run.call("PUT", "/v1/settings", s); st != http.StatusBadRequest || !strings.Contains(string(body), "bad_request") {
			t.Errorf("%s: %d %s, want 400 bad_request", name, st, body)
		}
	}
	if got := cur(); fmt.Sprint(got) != fmt.Sprint(base) {
		t.Fatalf("a refused PUT changed the file: %+v", got)
	}

	// Zero ports keep the current ones.
	s := base
	s.Ports = gen.Ports{}
	s.UpdateOnStart = true
	st, body := run.call("PUT", "/v1/settings", s)
	if st != 200 {
		t.Fatalf("PUT: %d %s", st, body)
	}
	if got := cur(); got.Ports != base.Ports || !got.UpdateOnStart {
		t.Fatalf("saved %+v, want the current ports and UpdateOnStart", got)
	}

	// The UI choices survive a PUT and a reload; a v1 PUT is refused.
	s = cur()
	s.StartAtLogin, s.UI.Theme = false, "dark"
	if st, body := run.call("PUT", "/v1/settings", s); st != 200 {
		t.Fatalf("PUT: %d %s", st, body)
	}
	if got := cur(); got.Version != settings.CurrentVersion || got.StartAtLogin || got.UI.Theme != "dark" {
		t.Fatalf("reloaded %+v", got)
	}
	s.Version = 1
	if st, _ := run.call("PUT", "/v1/settings", s); st != http.StatusBadRequest {
		t.Fatalf("v1 PUT: %d, want 400", st)
	}
}

func TestFanoutNeverBlocks(t *testing.T) {
	f := newFanout()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slow := f.subscribe(ctx)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10*fanoutBuffer; i++ {
			f.publish(api.StateEvent(engine.State{Phase: engine.Connecting}))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publish blocked on a slow subscriber")
	}
	n := 0
	for range slow {
		n++
	}
	if n > fanoutBuffer {
		t.Fatalf("a full subscriber got %d events, want it closed after %d", n, fanoutBuffer)
	}
	// A cancelled subscriber's channel is closed.
	c2, cancel2 := context.WithCancel(context.Background())
	ch := f.subscribe(c2)
	cancel2()
	select {
	case _, ok := <-ch:
		if ok {
			for range ch {
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled subscription was not closed")
	}
}

// manualClock fires After only when Advance passes its deadline.
type manualClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []manualWaiter
}

type manualWaiter struct {
	at time.Time
	ch chan time.Time
}

func (c *manualClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *manualClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.waiters = append(c.waiters, manualWaiter{c.now.Add(d), ch})
	return ch
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	keep := c.waiters[:0]
	for _, w := range c.waiters {
		if !w.at.After(c.now) {
			w.ch <- c.now
		} else {
			keep = append(keep, w)
		}
	}
	c.waiters = keep
}

func TestRewritesDiscoveryWhenRemoved(t *testing.T) {
	// K34: a cleaner that deletes the run files must not hide the daemon.
	r := newRig(t)
	clk := &manualClock{now: time.Unix(2_000_000, 0)}
	r.opts.Clock = clk
	run := r.start()
	disc := filepath.Join(r.dirs.Run, api.DiscoveryFile)
	if err := os.Remove(disc); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.dirs.Run, api.TokenFile)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		clk.Advance(discoveryCheck)
		if _, err := os.Stat(disc); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the discovery file was not written again")
		}
		time.Sleep(10 * time.Millisecond)
	}
	d, err := api.ReadDiscovery(r.dirs)
	if err != nil {
		t.Fatal(err)
	}
	run.addr = fmt.Sprintf("127.0.0.1:%d", d.Port)
	if st, body := run.call("GET", "/v1/status", nil); st != 200 {
		t.Fatalf("status after the rewrite: %d %s", st, body)
	}
	if err := run.stop(); err != nil {
		t.Fatal(err)
	}
}

// logBuffer collects the daemon log.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestSafeStartIgnoresLiveStore(t *testing.T) {
	// R43: the modes keep separate stores; a safe start never reads or
	// touches the live one (nor its key). The proof is the store-open hook
	// and the hashes and mtimes of the live files; making the live dir
	// unreadable (non-root only) is a second line of defence.
	r := newRig(t)
	id := r.seed()
	storeRoot := filepath.Join(r.dirs.Data, StoreDir)
	liveDir := filepath.Join(storeRoot, "live")
	if err := os.MkdirAll(liveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(liveDir, "profiles.zst"), filepath.Join(storeRoot, "live.key")} {
		if err := os.WriteFile(f, []byte("live data, not for safe mode"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, storeRoot, filepath.Join(storeRoot, "safe"))

	var mu sync.Mutex
	var opened []string
	r.opts.hooks.storeOpened = func(dir, key string) {
		mu.Lock()
		opened = append(opened, dir, key)
		mu.Unlock()
	}
	if runtime.GOOS != "windows" {
		// A read of the live store would fail and be logged.
		if err := os.Chmod(liveDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(liveDir, 0o700) })
	}
	lb := &logBuffer{}
	r.opts.Log = lb
	run := r.start()
	st, body := run.call("GET", "/v1/profiles", nil)
	if st != 200 || !strings.Contains(string(body), `"`+id+`"`) {
		t.Fatalf("profiles = %d %s, want the safe store's profile", st, body)
	}
	if err := run.stop(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(liveDir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	mu.Lock()
	got := append([]string(nil), opened...)
	mu.Unlock()
	want := []string{filepath.Join(storeRoot, "safe"), filepath.Join(storeRoot, "safe.key")}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("stores opened = %v, want only %v", got, want)
	}
	if strings.Contains(lb.String(), "store:") {
		t.Fatalf("the safe start touched a store it cannot read:\n%s", lb.String())
	}
	if after := snapshot(t, storeRoot, filepath.Join(storeRoot, "safe")); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("the live store changed:\n%v\n%v", before, after)
	}
	if _, err := os.Stat(filepath.Join(storeRoot, "safe", "profiles.zst")); err != nil {
		t.Fatalf("the safe store is not in store/safe: %v", err)
	}
}

func TestOpsRefusedWhileShuttingDown(t *testing.T) {
	// Once closing starts nothing reaches the services: these return the
	// shutting-down code before touching the engine, subsvc or settings.
	b := &backend{closing: true, ops: context.Background()}
	check := func(name string, err error) {
		t.Helper()
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != api.CodeShuttingDown {
			t.Errorf("%s = %v, want code %s", name, err, api.CodeShuttingDown)
		}
	}
	check("Disconnect", b.Disconnect(context.Background()))
	check("RemoveSubscription", b.RemoveSubscription("sub-1"))
	_, err := b.PutSettings(settings.Defaults())
	check("PutSettings", err)
	check("Connect", b.Connect(context.Background(), "prof-1"))
	check("ResolveConflict", b.ResolveConflict(context.Background(), true))
	_, _, err = b.AddSubscription(context.Background(), "https://sub.example.com/x", "")
	check("AddSubscription", err)
	_, err = b.UpdateSubscription(context.Background(), "sub-1")
	check("UpdateSubscription", err)
	_, err = b.SetDevTools(true)
	check("SetDevTools", err)
	_, err = b.Check(context.Background())
	check("Check", err)
	check("Diag", b.Diag(context.Background(), io.Discard))
}

func TestCheckThroughAPI(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	run := r.start()
	if st, body := run.call("POST", "/v1/check", nil); st != 409 || !bytes.Contains(body, []byte(`"code":"not_connected"`)) {
		t.Fatalf("check while disconnected: %d %s", st, body)
	}
	run.connect(id)
	st, body := run.call("POST", "/v1/check", nil)
	var res engine.CheckResult
	if err := json.Unmarshal(body, &res); st != 200 || err != nil || res.Status != engine.OK || res.IPv4 != "203.0.113.9" {
		t.Fatalf("check while connected: %d %s", st, body)
	}
}

// TestCheckServicesReachEngine: Options.CheckServices is the engine's list
// of IP-check services (R6); left empty, the engine keeps its default.
func TestCheckServicesReachEngine(t *testing.T) {
	for _, tc := range []struct {
		name string
		svcs []string
	}{
		{"set", []string{"http://127.0.0.1:1/ip", "http://127.0.0.1:2/ip"}},
		{"empty", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.opts.CheckServices = tc.svcs
			var got []string
			fakes := r.opts.hooks.engine
			r.opts.hooks.engine = func(d *engine.Deps) {
				got = append([]string(nil), d.CheckServices...)
				fakes(d)
			}
			r.start().stop()
			if strings.Join(got, " ") != strings.Join(tc.svcs, " ") {
				t.Fatalf("engine.Deps.CheckServices = %q, want %q", got, tc.svcs)
			}
		})
	}
}

func TestDiagThroughAPI(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	n, err := link.Parse(testLink)
	if err != nil {
		t.Fatal(err)
	}
	const subURL = "https://sub.example.com/s/abc" // as seed stores it
	logs := map[string]string{
		LogFile + ".1": "old line\n",
		LogFile:        "new line " + subURL + " " + n.Params["id"] + " " + n.Params["pbk"] + "\n",
	}
	for name, body := range logs {
		if err := os.WriteFile(filepath.Join(r.dirs.Logs, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := r.start()
	run.connect(id)
	tok, err := api.ReadToken(r.dirs)
	if err != nil {
		t.Fatal(err)
	}
	disc, err := os.ReadFile(filepath.Join(r.dirs.Run, api.DiscoveryFile))
	if err != nil {
		t.Fatal(err)
	}

	st, body := run.call("GET", "/v1/diag", nil)
	if st != 200 {
		t.Fatalf("diag: %d %s", st, body)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	var names []string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		names = append(names, f.Name)
		files[f.Name] = string(b)
	}
	if fmt.Sprint(names) != fmt.Sprint(diag.Files) {
		t.Fatalf("bundle holds %q, want %q", names, diag.Files)
	}
	for name, body := range files {
		for _, s := range []string{subURL, "/s/abc", n.Params["id"], n.Params["pbk"], n.Address, tok, string(disc), id} {
			if strings.Contains(body, s) {
				t.Errorf("%s holds %q", name, s)
			}
		}
	}
	for name, want := range map[string]string{
		"zatvord.log": "old line\nnew line ***", "versions.json": `"zatvord": "0.0.0-test"`,
		"state.json": `"phase": "connected"`, "subscriptions.json": `"host": "sub.example.com"`,
		"journal.jsonl": `"kind":"sysproxy"`, "settings.json": `"activeProfile": "***"`,
	} {
		if !strings.Contains(files[name], want) {
			t.Errorf("%s lacks %q:\n%s", name, want, files[name])
		}
	}
	if !strings.Contains(files["versions.json"], xraybin.PinnedVersion) {
		t.Errorf("versions.json lacks the Xray pin: %s", files["versions.json"])
	}
}

func TestStateFileWriteRetried(t *testing.T) {
	// A failed state-file write is retried on the clock, not left stale
	// until the next engine event.
	r := newRig(t)
	id := r.seed()
	clk := &manualClock{now: time.Unix(2_000_000, 0)}
	r.opts.Clock = clk
	var mu sync.Mutex
	fails := 3
	r.opts.hooks.writeState = func(path, v string) error {
		mu.Lock()
		defer mu.Unlock()
		if v != "" && fails > 0 {
			fails--
			return errors.New("injected: sharing violation")
		}
		return writeAtomic(path, []byte(v))
	}
	run := r.start()
	run.connect(id)
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(filepath.Join(r.dirs.Run, StateFileName))
		if strings.HasPrefix(string(b), "http://127.0.0.1:") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("state file = %q after the failed writes", b)
		}
		clk.Advance(stateRetry)
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	left := fails
	mu.Unlock()
	if left != 0 {
		t.Fatalf("%d injected failures left; the URL got written without the retries", left)
	}
	if err := run.stop(); err != nil {
		t.Fatal(err)
	}
}

// R56: the dev-tools inbound is always in the config, so turning dev tools
// on while connected routes them through Xray at once.
func TestDevToolsOnWhileConnectedServed(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	run := r.start()
	run.connect(id)
	if st, body := run.call("POST", "/v1/devtools", map[string]bool{"on": true}); st != 200 {
		t.Fatalf("devtools on: %d %s", st, body)
	}
	st, body := run.call("GET", "/v1/status", nil)
	if st != 200 {
		t.Fatalf("state: %d %s", st, body)
	}
	var state struct {
		Phase string    `json:"phase"`
		Ports gen.Ports `json:"ports"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatal(err)
	}
	if state.Phase != string(engine.Connected) || state.Ports.DevTools == 0 {
		t.Fatalf("state = %s", body)
	}
	var cfg struct {
		Inbounds []struct {
			Tag    string `json:"tag"`
			Listen string `json:"listen"`
			Port   int    `json:"port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(r.runner.lastConfig(), &cfg); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, in := range cfg.Inbounds {
		if in.Tag == gen.TagDevTools {
			found = in.Port == state.Ports.DevTools && in.Listen == "127.0.0.1"
		}
	}
	if !found {
		t.Fatalf("running config has no loopback %s inbound on port %d: %+v", gen.TagDevTools, state.Ports.DevTools, cfg.Inbounds)
	}
	want := fmt.Sprintf("http://127.0.0.1:%d", state.Ports.DevTools)
	waitState(t, r.dirs, func(s string) bool { return s == want })
}

// Item 6: the supervisor's revert set empties the dev-tool state file
// after its revert, so no shell or wrapper keeps the dead daemon's port.
func TestRevertSetCleanupEmptiesStateFile(t *testing.T) {
	r := newRig(t)
	state := filepath.Join(r.dirs.Run, StateFileName)
	if err := os.WriteFile(state, []byte("http://127.0.0.1:45678"), 0o600); err != nil {
		t.Fatal(err)
	}
	rv, err := Reverters(r.opts)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Journal == nil || rv.Reverters[sysproxy.Kind] == nil {
		t.Fatalf("revert set = %+v", rv)
	}
	if err := rv.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(state); err != nil || len(b) != 0 {
		t.Fatalf("state file after the cleanup = %q, %v; want empty", b, err)
	}
}

// In safe mode the supervisor's give-up settles frozen apps through the
// safe-mode Recorder and the safe freeze journal, never the live ones; the
// "keep frozen" setting is read from the settings file at give-up time.
func TestRevertSetFreezesSafeMode(t *testing.T) {
	r := newRig(t)
	rv, err := Reverters(r.opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rv.Procs.(*sysapi.Recorder); !ok {
		t.Fatalf("safe-mode process control = %T, want *sysapi.Recorder", rv.Procs)
	}
	if want := filepath.Join(r.dirs.Data, "safe-freezes.json"); rv.FreezeJournal != want {
		t.Fatalf("freeze journal = %s, want %s", rv.FreezeJournal, want)
	}
	if live := FreezeJournal(r.dirs, safemode.Live); live != filepath.Join(r.dirs.Data, "freezes.json") {
		t.Fatalf("live freeze journal = %s", live)
	}
	if live := GiveUpMarker(r.dirs, safemode.Live); live != filepath.Join(r.dirs.Data, "giveup.json") {
		t.Fatalf("live give-up marker = %s", live)
	}
	if want := filepath.Join(r.dirs.Data, "safe-giveup.json"); rv.GiveUpMarker != want {
		t.Fatalf("give-up marker = %s, want %s", rv.GiveUpMarker, want)
	}
	settingsPath := filepath.Join(r.dirs.Data, SettingsFile)
	st := settings.Defaults()
	st.Protection.KeepFrozen = true
	if err := settings.Save(settingsPath, st); err != nil {
		t.Fatal(err)
	}
	if !rv.KeepFrozen() {
		t.Fatal("KeepFrozen() = false with keepFrozen set")
	}
	st.Protection.KeepFrozen = false
	if err := settings.Save(settingsPath, st); err != nil {
		t.Fatal(err)
	}
	if rv.KeepFrozen() {
		t.Fatal("KeepFrozen() = true with keepFrozen unset")
	}
	if err := os.WriteFile(settingsPath, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !rv.KeepFrozen() {
		t.Fatal("KeepFrozen() = false for settings it cannot read; want keep (destroys nothing)")
	}
}

// blockingRunner holds Start until release is closed.
type blockingRunner struct {
	*fakeRunner
	entered, release chan struct{}
	once             sync.Once
}

func (b *blockingRunner) Start(ctx context.Context, cfg []byte, ready xrayrun.ReadyCheck) error {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return b.fakeRunner.Start(ctx, cfg, ready)
}

// Item 9 (R57): rewriting the vanished discovery files does not restart the
// API, so a Connect in flight finishes.
func TestDiscoveryRewriteKeepsInflightConnect(t *testing.T) {
	r := newRig(t)
	clk := &manualClock{now: time.Unix(2_000_000, 0)}
	r.opts.Clock = clk
	id := r.seed()
	br := &blockingRunner{fakeRunner: r.runner, entered: make(chan struct{}), release: make(chan struct{})}
	prev := r.opts.hooks.engine
	r.opts.hooks.engine = func(d *engine.Deps) {
		prev(d)
		d.NewRunner = func(string) engine.Runner { return br }
	}
	run := r.start()
	tok, err := api.ReadToken(r.dirs)
	if err != nil {
		t.Fatal(err)
	}
	res := make(chan string, 1)
	go func() {
		req, _ := http.NewRequest("POST", "http://"+run.addr+"/v1/connect", strings.NewReader(`{"profile":"`+id+`"}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		c := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 20 * time.Second}
		resp, err := c.Do(req)
		if err != nil {
			res <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		res <- fmt.Sprintf("%d %s", resp.StatusCode, bytes.TrimSpace(b))
	}()
	<-br.entered
	disc := filepath.Join(r.dirs.Run, api.DiscoveryFile)
	for _, name := range []string{api.DiscoveryFile, api.TokenFile} {
		if err := os.Remove(filepath.Join(r.dirs.Run, name)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		clk.Advance(discoveryCheck)
		if _, err := os.Stat(disc); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the discovery file was not written again")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if d, err := api.ReadDiscovery(r.dirs); err != nil || fmt.Sprintf("127.0.0.1:%d", d.Port) != run.addr {
		t.Fatalf("discovery = %+v, %v; want the same port as %s", d, err, run.addr)
	}
	close(br.release)
	select {
	case got := <-res:
		if !strings.HasPrefix(got, "200 ") {
			t.Fatalf("connect across the rewrite = %s, want 200", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("connect did not return")
	}
	if st, body := run.call("GET", "/v1/status", nil); st != 200 || !strings.Contains(string(body), `"phase":"connected"`) {
		t.Fatalf("status = %d %s", st, body)
	}
}

// Item 5: safe-mode.jsonl rotates like zatvord.log (R44), keeping one .1.
func TestSafeModeLogRotates(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	path := filepath.Join(r.dirs.Logs, SafeModeLog)
	old := bytes.Repeat([]byte("{}\n"), rotlog.Max/3+1) // just over the limit
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	run := r.start()
	run.connect(id)
	if err := run.stop(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path + ".1"); err != nil || !bytes.Equal(b, old) {
		t.Fatalf("safe-mode.jsonl.1 = %d bytes, %v; want the old %d", len(b), err, len(old))
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 || fi.Size() >= rotlog.Max {
		t.Fatalf("safe-mode.jsonl after the rotation: %v, %v", fi, err)
	}
	if len(recorded(t, r.dirs)) == 0 {
		t.Fatal("nothing recorded after the rotation")
	}
}

// R56b: the dev-tools inbound is always built, but the AI-domain rule for
// the other inbounds follows the dev-tools setting.
func TestDevToolsInboundWithoutAIRule(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("devtools=%v", on), func(t *testing.T) {
			r := newRig(t)
			id := r.seed()
			r.saveSettings(func(s *settings.Settings) { s.DevTools = on })
			run := r.start()
			run.connect(id)
			var cfg struct {
				Inbounds []struct {
					Tag string `json:"tag"`
				} `json:"inbounds"`
				Routing struct {
					Rules []struct {
						InboundTag  []string `json:"inboundTag"`
						Domain      []string `json:"domain"`
						OutboundTag string   `json:"outboundTag"`
					} `json:"rules"`
				} `json:"routing"`
			}
			if err := json.Unmarshal(r.runner.lastConfig(), &cfg); err != nil {
				t.Fatal(err)
			}
			inbound := false
			for _, in := range cfg.Inbounds {
				inbound = inbound || in.Tag == gen.TagDevTools
			}
			devRule, aiRule := false, false
			for _, ru := range cfg.Routing.Rules {
				if len(ru.InboundTag) == 1 && ru.InboundTag[0] == gen.TagDevTools && ru.OutboundTag == "proxy" {
					devRule = true
				}
				for _, d := range ru.Domain {
					aiRule = aiRule || d == gen.AIDomains[0]
				}
			}
			if !inbound || !devRule {
				t.Fatalf("inbound %v, its proxy rule %v; want both always", inbound, devRule)
			}
			if aiRule != on {
				t.Fatalf("AI-domain rule present = %v with dev tools %v", aiRule, on)
			}
		})
	}
}

// ---- quit, show, latency ----

func TestQuitRevertsAndExits(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	user := sysapi.ProxyState{AutoDetect: true}
	fp := &fakeProxy{lan: user}
	r.opts.hooks.sysProxy = fp
	run := r.start()
	run.connect(id)
	if got := fp.LAN(); !got.Enabled {
		t.Fatalf("LAN while connected = %+v, want ours", got)
	}
	if st, body := run.call("POST", "/v1/quit", nil); st != 202 {
		t.Fatalf("quit = %d %s, want 202", st, body)
	}
	select {
	case err := <-run.done:
		run.done <- err // for the cleanup
		if err != nil {
			t.Fatalf("Run = %v, want nil (exit 0)", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon did not exit after quit")
	}
	if got := fp.LAN(); got.Enabled || !got.AutoDetect {
		t.Fatalf("LAN after quit = %+v, want the user's %+v", got, user)
	}
	if p := pending(t, filepath.Join(r.dirs.Journal, "safe")); len(p) != 0 {
		t.Fatalf("pending after quit = %+v, want none", p)
	}
	for _, f := range []string{api.DiscoveryFile, api.TokenFile} {
		if _, err := os.Stat(filepath.Join(r.dirs.Run, f)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s after quit: %v", f, err)
		}
	}
}

func TestShowEvent(t *testing.T) {
	r := newRig(t)
	run := r.start()
	tok, err := api.ReadToken(r.dirs)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+run.addr+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	next := func() string {
		for sc.Scan() {
			// Protection views come whenever the manager's view changes.
			if l := sc.Text(); strings.HasPrefix(l, "event: ") && l != "event: protection" {
				return strings.TrimPrefix(l, "event: ")
			}
		}
		t.Fatalf("stream ended: %v", sc.Err())
		return ""
	}
	if got := next(); got != "state" {
		t.Fatalf("first event %q, want state", got)
	}
	if st, body := run.call("POST", "/v1/show", nil); st != 200 {
		t.Fatalf("show = %d %s", st, body)
	}
	if got := next(); got != "show" {
		t.Fatalf("event %q, want show", got)
	}
}

func TestLatencyUnknownID(t *testing.T) {
	r := newRig(t)
	r.seed()
	r.opts.hooks.latency = func(context.Context, string, string, []*ojson.Object, string, time.Duration) []xrayrun.LatencyResult {
		t.Error("nothing may be measured for an unknown ID")
		return nil
	}
	run := r.start()
	st, body := run.call("POST", "/v1/latency", map[string]any{"ids": []string{"prof-1", "nope"}})
	if st != 404 || !strings.Contains(string(body), `"not_found"`) {
		t.Fatalf("latency = %d %s, want 404 not_found", st, body)
	}
}

func TestLatencyBusy(t *testing.T) {
	r := newRig(t)
	r.seed()
	entered, release := make(chan struct{}), make(chan struct{})
	r.opts.hooks.latency = func(_ context.Context, _, _ string, outs []*ojson.Object, _ string, _ time.Duration) []xrayrun.LatencyResult {
		close(entered)
		<-release
		return make([]xrayrun.LatencyResult, len(outs))
	}
	run := r.start()
	first := make(chan int, 1)
	go func() {
		st, _ := run.call("POST", "/v1/latency", nil)
		first <- st
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first latency test never started")
	}
	st, body := run.call("POST", "/v1/latency", nil)
	if st != 409 || !strings.Contains(string(body), `"busy"`) {
		t.Fatalf("second latency = %d %s, want 409 busy", st, body)
	}
	close(release)
	if st := <-first; st != 200 {
		t.Fatalf("first latency = %d, want 200", st)
	}
}

func TestLatencyResults(t *testing.T) {
	r := newRig(t)
	id := r.seed()
	var calls int
	var gotOuts []*ojson.Object
	var mu sync.Mutex
	rtt, lerr := 120*time.Millisecond, error(nil)
	r.opts.hooks.latency = func(_ context.Context, xray, assetDir string, outs []*ojson.Object, url string, timeout time.Duration) []xrayrun.LatencyResult {
		mu.Lock()
		defer mu.Unlock()
		calls++
		gotOuts = outs
		res := make([]xrayrun.LatencyResult, len(outs))
		for i := range res {
			res[i].RTT, res[i].Err = rtt, lerr
		}
		return res
	}
	run := r.start()
	var out struct {
		Results []api.LatencyResult `json:"results"`
	}
	st, body := run.call("POST", "/v1/latency", map[string]any{"ids": []string{id}})
	if err := json.Unmarshal(body, &out); st != 200 || err != nil || len(out.Results) != 1 ||
		out.Results[0].ID != id || out.Results[0].MS == nil || *out.Results[0].MS != 120 || out.Results[0].Code != "" {
		t.Fatalf("latency = %d %s (%v)", st, body, err)
	}
	mu.Lock()
	if calls != 1 || len(gotOuts) != 1 {
		t.Fatalf("hook calls %d with %d outbounds, want one run with one outbound", calls, len(gotOuts))
	}
	if p, _ := gotOuts[0].Get("protocol"); p != "vless" {
		t.Fatalf("outbound protocol %v, want the profile's own vless outbound", p)
	}
	mu.Unlock()
	if bytes.Contains(body, []byte("reality.example.com")) {
		t.Fatalf("the answer names the server: %s", body)
	}

	mu.Lock()
	lerr = errors.New("probe failed")
	mu.Unlock()
	st, body = run.call("POST", "/v1/latency", nil)
	out.Results = nil
	if err := json.Unmarshal(body, &out); st != 200 || err != nil || len(out.Results) != 1 ||
		out.Results[0].MS != nil || out.Results[0].Code != api.CodeLatencyFailed {
		t.Fatalf("failed latency = %d %s (%v)", st, body, err)
	}
}

func TestLiveGateLiveBuild(t *testing.T) {
	noEnv := func(string) string { return "" }
	o := Options{Mode: safemode.Live, LiveBuild: true, Env: noEnv}
	if err := liveGateOn(o, true); err != nil {
		t.Fatalf("MSI build on Windows without the variable = %v, want nil", err)
	}
	if err := liveGateOn(o, false); !errors.Is(err, ErrLiveRefused) {
		t.Fatalf("MSI build off Windows = %v, want ErrLiveRefused", err)
	}
	if err := liveGate(o); (err == nil) != liveSupported {
		t.Fatalf("liveGate on this OS = %v with liveSupported=%v", err, liveSupported)
	}
}

func TestLiveGateEnvStillWorks(t *testing.T) {
	env := func(k string) string {
		if k == "ZATVOR_ALLOW_LIVE" {
			return "1"
		}
		return ""
	}
	o := Options{Mode: safemode.Live, Env: env}
	if err := liveGateOn(o, true); err != nil {
		t.Fatalf("ZATVOR_ALLOW_LIVE=1 on Windows = %v, want nil", err)
	}
	if err := liveGateOn(o, false); !errors.Is(err, ErrLiveRefused) {
		t.Fatalf("ZATVOR_ALLOW_LIVE=1 off Windows = %v, want ErrLiveRefused", err)
	}
}

func TestLiveGatePortableRefuses(t *testing.T) {
	o := Options{Mode: safemode.Live, Env: func(string) string { return "" }}
	if err := liveGateOn(o, true); !errors.Is(err, ErrLiveRefused) {
		t.Fatalf("no MSI build, no variable = %v, want ErrLiveRefused", err)
	}
	// safe mode never needs the gate
	o.Mode = safemode.Safe
	if err := liveGateOn(o, false); err != nil {
		t.Fatalf("safe mode = %v, want nil", err)
	}
}

// Safe mode has no helper: GET /v1/helper says absent/safe_mode, and the
// NetBlocker is the Recorder.
func TestHelperStatusInSafeMode(t *testing.T) {
	r := newRig(t)
	run := r.start()
	st, body := run.call("GET", "/v1/helper", nil)
	var h sysapi.HelperStatus
	if st != 200 || json.Unmarshal(body, &h) != nil || h.State != sysapi.StatusAbsent || h.Reason != sysapi.ReasonSafeMode {
		t.Fatalf("GET /v1/helper = %d %s", st, body)
	}
	if err := run.stop(); err != nil {
		t.Fatal(err)
	}
}

// A live helper client's status changes reach the event streams.
func TestHelperUpdatesReachFanout(t *testing.T) {
	b := &backend{fan: newFanout()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := b.fan.subscribe(ctx)
	ch := make(chan sysapi.HelperStatus, 1)
	go b.pumpHelper(ctx, ch)
	ch <- sysapi.HelperStatus{State: sysapi.StatusOK, Version: "1"}
	select {
	case ev := <-sub:
		if ev.Kind != api.EventHelper || ev.Helper.State != sysapi.StatusOK {
			t.Fatalf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no helper event")
	}
}
