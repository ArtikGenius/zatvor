package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/devtools"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/happ"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/link"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/subhdr"
	"github.com/ArtikGenius/zatvor/internal/subsvc"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Secret-looking test values. None is real; each must never leave the daemon.
const (
	subURL     = "https://sub.example.org/api/v1/client/subscribe?token=fake-sub-tok-0001"
	subPath    = "/api/v1/client/subscribe"
	subTok     = "fake-sub-tok-0001"
	nodeID     = "00000000-0000-0000-0000-00000000abcd"
	nodePass   = "fake-node-pass-0002"
	nodeServer = "node.example.net"
)

// fakeBackend is an in-memory api.Backend.
type fakeBackend struct {
	mu         sync.Mutex
	state      engine.State
	subs       []profile.Subscription
	profiles   []profile.Profile
	set        settings.Settings
	err        error // returned by every mutating call when set
	connected  string
	added      [2]string
	imported   string
	importOpt  subsvc.ImportOptions
	updated    string
	removed    string
	edited     string
	edit       subsvc.EditRequest
	devtools   *bool
	force      *bool
	shows      int
	quits      int
	latencyIDs []string
	panicMsg   string // Status panics with it when set
	listeners  map[chan api.Event]struct{}
	checkRes   engine.CheckResult
	checks     int
	diagBody   []byte // what Diag writes, also before it fails with err
	hist       []history.Event
	prot       protect.View
	helper     sysapi.HelperStatus
	protSet    *settings.Protection
	paused     time.Duration
	protCalls  []string
	protErr    error
}

func newFake() *fakeBackend {
	return &fakeBackend{
		state:     engine.State{Phase: engine.Disconnected},
		set:       settings.Defaults(),
		listeners: map[chan api.Event]struct{}{},
	}
}

func (f *fakeBackend) Status() engine.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panicMsg != "" {
		panic(f.panicMsg)
	}
	return f.state
}

func (f *fakeBackend) Subscribe(ctx context.Context) <-chan api.Event {
	ch := make(chan api.Event, 16)
	f.mu.Lock()
	f.listeners[ch] = struct{}{}
	f.mu.Unlock()
	go func() {
		<-ctx.Done()
		f.mu.Lock()
		delete(f.listeners, ch)
		close(ch)
		f.mu.Unlock()
	}()
	return ch
}

func (f *fakeBackend) emit(ev api.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for ch := range f.listeners {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (f *fakeBackend) listenerCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.listeners) }

func (f *fakeBackend) Profiles() []profile.Profile {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.profiles
}

func (f *fakeBackend) Connect(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = id
	if f.err != nil {
		return f.err
	}
	f.state = engine.State{Phase: engine.Connected, Profile: id}
	return nil
}

func (f *fakeBackend) Disconnect(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.state = engine.State{Phase: engine.Disconnected}
	return nil
}

func (f *fakeBackend) ResolveConflict(_ context.Context, force bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.force = &force
	return f.err
}

func (f *fakeBackend) Subscriptions() []profile.Subscription {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subs
}

func (f *fakeBackend) AddSubscription(_ context.Context, rawURL, ua string) (profile.Subscription, profile.Diff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.added = [2]string{rawURL, ua}
	if f.err != nil {
		return profile.Subscription{}, profile.Diff{}, f.err
	}
	s := profile.Subscription{ID: "s1", URL: rawURL, UA: ua, SendDevice: true}
	return s, profile.Diff{Added: []string{"p1"}}, nil
}

func (f *fakeBackend) ImportText(_ context.Context, text string, o subsvc.ImportOptions) (subsvc.ImportResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imported, f.importOpt = text, o
	if f.err != nil {
		return subsvc.ImportResult{}, f.err
	}
	return subsvc.ImportResult{Kind: "profiles", Subscription: profile.Subscription{ID: "manual", Manual: true},
		Diff: profile.Diff{Added: []string{"p1"}}}, nil
}

func (f *fakeBackend) UpdateSubscription(_ context.Context, id string) (profile.Diff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = id
	if f.err != nil {
		return profile.Diff{}, f.err
	}
	return profile.Diff{Changed: []string{"p1"}}, nil
}

func (f *fakeBackend) EditSubscription(id string, e subsvc.EditRequest) (profile.Subscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edited, f.edit = id, e
	if f.err != nil {
		return profile.Subscription{}, f.err
	}
	return profile.Subscription{ID: id, URL: "sub.example.com", HappHint: true}, nil
}

func (f *fakeBackend) RemoveSubscription(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = id
	return f.err
}

func (f *fakeBackend) Settings() settings.Settings { f.mu.Lock(); defer f.mu.Unlock(); return f.set }

func (f *fakeBackend) PutSettings(s settings.Settings) (settings.Settings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return settings.Settings{}, f.err
	}
	f.set = s
	return s, nil
}

func (f *fakeBackend) SetDevTools(on bool) ([]devtools.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devtools = &on
	if f.err != nil {
		return nil, f.err
	}
	st := devtools.Off
	if on {
		st = devtools.On
	}
	return []devtools.Target{{Name: "claude", Path: "/x/settings.json", State: st}}, nil
}

func (f *fakeBackend) DevTools() (bool, []devtools.Target) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.devtoolsOn(), []devtools.Target{{Name: "claude", Path: "/x/settings.json", State: devtools.Off}}
}

func (f *fakeBackend) devtoolsOn() bool { return f.devtools != nil && *f.devtools }

func (f *fakeBackend) Info() api.Info {
	return api.Info{Version: "0.1.0", OS: "windows", XrayVersion: "26.11.9", UAPresets: api.UAPresets{
		Zatvor: "Zatvor/0.1.0 (windows)", HappCompatible: "Zatvor/0.1.0 (windows; happ-compatible)", Happ: "Happ/4.7.2/Windows/zatvor"}}
}

func (f *fakeBackend) Show() { f.mu.Lock(); f.shows++; f.mu.Unlock() }

func (f *fakeBackend) Latency(_ context.Context, ids []string) ([]api.LatencyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latencyIDs = ids
	if f.err != nil {
		return nil, f.err
	}
	ms := 42
	return []api.LatencyResult{{ID: "p1", MS: &ms}, {ID: "p2", Code: api.CodeLatencyFailed}}, nil
}

func (f *fakeBackend) Quit() { f.mu.Lock(); f.quits++; f.mu.Unlock() }

func (f *fakeBackend) Check(context.Context) (engine.CheckResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if f.err != nil {
		return engine.CheckResult{}, f.err
	}
	return f.checkRes, nil
}

func (f *fakeBackend) Diag(_ context.Context, w io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := w.Write(f.diagBody); err != nil {
		return err
	}
	return f.err
}

func (f *fakeBackend) History(since time.Time) []history.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []history.Event
	for _, e := range f.hist {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out
}

func (f *fakeBackend) Stats() history.Stats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return history.ComputeStats(f.hist, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
}

func (f *fakeBackend) setErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }

func (f *fakeBackend) Helper() sysapi.HelperStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.helper
}

func (f *fakeBackend) Protection() protect.View { f.mu.Lock(); defer f.mu.Unlock(); return f.prot }

func (f *fakeBackend) PutProtection(p settings.Protection) (protect.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.protSet = &p
	f.prot.Enabled, f.prot.Mode = p.Enabled, p.Mode
	return f.prot, nil
}

func (f *fakeBackend) protOp(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.protCalls = append(f.protCalls, name)
	return f.protErr
}

func (f *fakeBackend) PauseProtection(d time.Duration) error {
	f.mu.Lock()
	f.paused = d
	f.mu.Unlock()
	return f.protOp("pause")
}
func (f *fakeBackend) ResumeProtection() error            { return f.protOp("resume") }
func (f *fakeBackend) UndoProtection() error              { return f.protOp("undo") }
func (f *fakeBackend) CloseProtection(group string) error { return f.protOp("close:" + group) }
func (f *fakeBackend) KeepProtection(group string) error  { return f.protOp("keep:" + group) }
func (f *fakeBackend) Apps() []protect.AppInfo {
	return []protect.AppInfo{{ID: "claude", Name: "Claude", Installed: true}}
}
func (f *fakeBackend) RunCheck(group string) protect.RunDecision {
	_ = f.protOp("runcheck:" + group)
	if group == "nope" {
		return protect.RunDecision{Reason: "no_group", Message: "no such protection group"}
	}
	return protect.RunDecision{Allowed: true}
}
func (f *fakeBackend) StartRun(spec protect.RunSpec) (protect.RunHandle, error) {
	if err := f.protOp("run:" + spec.Group); err != nil {
		return protect.RunHandle{}, err
	}
	return protect.RunHandle{ID: "abc", Group: "run:abc"}, nil
}
func (f *fakeBackend) RunStatus(id string) (protect.RunStatus, error) {
	if id != "abc" {
		return protect.RunStatus{}, protect.ErrNoGroup
	}
	return protect.RunStatus{ID: id, Done: true, Closed: true}, nil
}
func (f *fakeBackend) Networks() protect.Networks {
	return protect.Networks{GatewayMAC: "aa:bb:cc:dd:ee:ff", Trusted: true}
}

// env is one running server.
type env struct {
	t     *testing.T
	srv   *api.Server
	dirs  appdir.Dirs
	addr  string
	token string
	fake  *fakeBackend
}

func startServer(t *testing.T, f *fakeBackend) *env {
	t.Helper()
	dirs, err := appdir.Resolve(filepath.Join(t.TempDir(), "Zatvor"))
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(f, dirs)
	addr, err := srv.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	tok, err := os.ReadFile(filepath.Join(dirs.Run, api.TokenFile))
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, srv: srv, dirs: dirs, addr: addr, token: string(tok), fake: f}
}

var client = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}

// req sends a request with the right token and Host unless mod changes them.
func (e *env) req(method, path, body string, mod func(*http.Request)) (int, string) {
	e.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, err := http.NewRequest(method, "http://"+e.addr+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+e.token)
	if mod != nil {
		mod(r)
	}
	resp, err := client.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		e.t.Errorf("%s %s: Content-Type %q, want JSON", method, path, ct)
	}
	return resp.StatusCode, string(b)
}

func wantForbidden(t *testing.T, what string, code int, body string) {
	t.Helper()
	if code != http.StatusForbidden {
		t.Errorf("%s: status %d, want 403 (body %s)", what, code, body)
		return
	}
	if strings.TrimSpace(body) != `{"code":"forbidden","message":"forbidden"}` {
		t.Errorf("%s: body %s, want the bare forbidden error", what, body)
	}
}

func TestRejectsMissingToken(t *testing.T) {
	e := startServer(t, newFake())
	code, body := e.req("GET", "/v1/status", "", func(r *http.Request) { r.Header.Del("Authorization") })
	wantForbidden(t, "no token", code, body)
	code, body = e.req("GET", "/v1/status", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.Repeat("0", 64)) })
	wantForbidden(t, "wrong token", code, body)
	code, body = e.req("GET", "/v1/status", "", func(r *http.Request) { r.Header.Set("Authorization", e.token) })
	wantForbidden(t, "token without Bearer", code, body)
	code, body = e.req("GET", "/v1/status", "", func(r *http.Request) { r.Header.Add("Authorization", "Bearer x") })
	wantForbidden(t, "two Authorization headers", code, body)
	code, body = e.req("POST", "/v1/disconnect", "", func(r *http.Request) { r.Header.Del("Authorization") })
	wantForbidden(t, "mutating call without token", code, body)
	if code, body := e.req("GET", "/v1/status", "", nil); code != 200 {
		t.Errorf("with token: status %d (%s)", code, body)
	}
}

func TestRejectsWrongHost(t *testing.T) {
	e := startServer(t, newFake())
	_, port, _ := net.SplitHostPort(e.addr)
	for _, host := range []string{
		"localhost:" + port,
		"evil.example:" + port,
		"127.0.0.1",
		"127.0.0.1:1",
		"[::1]:" + port,
		"127.0.0.1:" + port + ".evil.example",
	} {
		code, body := e.req("GET", "/v1/status", "", func(r *http.Request) { r.Host = host })
		wantForbidden(t, "Host "+host, code, body)
	}
	// No Host at all (HTTP/1.0) and an empty one; net/http cannot send these.
	for _, raw := range []string{
		"GET /v1/status HTTP/1.0\r\nAuthorization: Bearer " + e.token + "\r\n\r\n",
		"GET /v1/status HTTP/1.1\r\nHost: \r\nAuthorization: Bearer " + e.token + "\r\nConnection: close\r\n\r\n",
	} {
		c, err := net.Dial("tcp", e.addr)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(c, raw)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		c.Close()
		wantForbidden(t, fmt.Sprintf("raw %q", strings.SplitN(raw, "\r\n", 2)[0]), resp.StatusCode, string(b))
	}
}

func TestRejectsForeignOrigin(t *testing.T) {
	e := startServer(t, newFake())
	for _, o := range []string{"http://evil.example", "http://" + e.addr, "file://", "chrome-extension://abc"} {
		code, body := e.req("GET", "/v1/status", "", func(r *http.Request) { r.Header.Set("Origin", o) })
		wantForbidden(t, "Origin "+o, code, body)
	}
	code, body := e.req("GET", "/v1/status", "", func(r *http.Request) {
		r.Header.Add("Origin", "null")
		r.Header.Add("Origin", "http://evil.example")
	})
	wantForbidden(t, "two Origin headers", code, body)
	code, body = e.req("OPTIONS", "/v1/connect", "", func(r *http.Request) {
		r.Header.Del("Authorization")
		r.Header.Set("Origin", "http://evil.example")
		r.Header.Set("Access-Control-Request-Method", "POST")
	})
	wantForbidden(t, "CORS preflight", code, body)
	for _, o := range []string{"", "null"} {
		code, body := e.req("GET", "/v1/status", "", func(r *http.Request) {
			if o != "" {
				r.Header.Set("Origin", o)
			}
		})
		if code != 200 {
			t.Errorf("Origin %q: status %d (%s)", o, code, body)
		}
	}
}

// hexDigits are the characters a token may contain.
const hexDigits = "0123456789" + "abcdef"

func TestTokenFileUserOnly(t *testing.T) {
	e := startServer(t, newFake())
	if len(e.token) != 64 || strings.Trim(e.token, hexDigits) != "" {
		t.Errorf("token is %d chars, want 64 lowercase hex", len(e.token))
	}
	got, err := api.ReadToken(e.dirs)
	if err != nil || got != e.token {
		t.Errorf("ReadToken = %q, %v", got, err)
	}
	for _, name := range []string{api.TokenFile, api.DiscoveryFile} {
		assertUserOnly(t, filepath.Join(e.dirs.Run, name))
	}
	other := startServer(t, newFake())
	if other.token == e.token {
		t.Error("two servers got the same token")
	}
}

func TestDiscoveryRemovedOnStop(t *testing.T) {
	e := startServer(t, newFake())
	raw, err := os.ReadFile(filepath.Join(e.dirs.Run, api.DiscoveryFile))
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(e.addr)
	if len(d) != 3 || d["version"] != 1.0 || fmt.Sprint(d["port"]) != port || d["pid"] != float64(os.Getpid()) {
		t.Errorf("api.json = %s, want version 1, port %s, pid %d", raw, port, os.Getpid())
	}
	disc, err := api.ReadDiscovery(e.dirs)
	if err != nil || fmt.Sprint(disc.Port) != port {
		t.Errorf("ReadDiscovery = %+v, %v", disc, err)
	}
	e.srv.Stop()
	for _, name := range []string{api.TokenFile, api.DiscoveryFile} {
		if _, err := os.Stat(filepath.Join(e.dirs.Run, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still there after Stop (%v)", name, err)
		}
	}
	if _, err := client.Get("http://" + e.addr + "/v1/status"); err == nil {
		t.Error("server still answers after Stop")
	}
	e.srv.Stop() // idempotent
}

func TestStopKeepsForeignDiscovery(t *testing.T) {
	e := startServer(t, newFake())
	// Another instance took over the files (it would have the lock; this
	// simulates a stale Stop racing a fresh start).
	foreign := `{"version":1,"port":1,"pid":1}`
	if err := os.WriteFile(filepath.Join(e.dirs.Run, api.DiscoveryFile), []byte(foreign), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dirs.Run, api.TokenFile), []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	e.srv.Stop()
	for _, name := range []string{api.TokenFile, api.DiscoveryFile} {
		if _, err := os.Stat(filepath.Join(e.dirs.Run, name)); err != nil {
			t.Errorf("Stop removed the other instance's %s: %v", name, err)
		}
	}
}

// freePort returns a loopback port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestPersistedPortUsedWhenFree(t *testing.T) {
	port := freePort(t)
	f := newFake()
	f.set.LocalAPIPort = port
	e := startServer(t, f)
	if e.addr != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Errorf("addr %s, want the persisted port %d", e.addr, port)
	}
}

// wantFreshPort checks that e listens on 127.0.0.1 at a port other than not.
func wantFreshPort(t *testing.T, e *env, not int) {
	t.Helper()
	host, p, _ := net.SplitHostPort(e.addr)
	if host != "127.0.0.1" || p == fmt.Sprint(not) || p == "0" {
		t.Errorf("addr %s, want 127.0.0.1 with a fresh port (not %d)", e.addr, not)
	}
	if code, body := e.req("GET", "/v1/status", "", nil); code != 200 {
		t.Errorf("status %d (%s)", code, body)
	}
}

func TestPersistedPortTakenFallsBack(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	f := newFake()
	f.set.LocalAPIPort = port
	wantFreshPort(t, startServer(t, f), port)
}

func TestPersistedPortNeverAnXrayPort(t *testing.T) {
	for _, slot := range []string{"Mixed", "Probe", "DevTools", "API"} {
		port := freePort(t) // free, so only the collision rule can refuse it
		f := newFake()
		f.set.LocalAPIPort = port
		switch slot {
		case "Mixed":
			f.set.Ports.Mixed = port
		case "Probe":
			f.set.Ports.Probe = port
		case "DevTools":
			f.set.Ports.DevTools = port
		case "API":
			f.set.Ports.API = port
		}
		t.Run(slot, func(t *testing.T) { wantFreshPort(t, startServer(t, f), port) })
	}
	// Xray's api inbound port alone is never taken as ours.
	port := freePort(t)
	f := newFake()
	f.set.Ports.API = port
	wantFreshPort(t, startServer(t, f), port)
}

// sseReader reads named events from an event stream.
type sseReader struct{ sc *bufio.Scanner }

func (s *sseReader) next(t *testing.T) (name, data string) {
	t.Helper()
	for s.sc.Scan() {
		line := s.sc.Text()
		switch {
		case line == "":
			if name != "" || data != "" {
				return name, data
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data += strings.TrimPrefix(line, "data: ")
		}
	}
	t.Fatalf("stream ended: %v", s.sc.Err())
	return "", ""
}

func TestSSEDeliversStateChange(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	r, _ := http.NewRequest("GET", "http://"+e.addr+"/v1/events", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sr := &sseReader{bufio.NewScanner(resp.Body)}
	name, data := sr.next(t)
	if name != "state" || !strings.Contains(data, `"phase":"disconnected"`) {
		t.Errorf("first event %s %s, want the current state", name, data)
	}
	if name, _ = sr.next(t); name != "protection" {
		t.Errorf("second event %s, want the current protection view", name)
	}

	f.emit(api.StateEvent(engine.State{Phase: engine.Connected, Profile: "p1"}))
	name, data = sr.next(t)
	var st engine.State
	if name != "state" || json.Unmarshal([]byte(data), &st) != nil || st.Phase != engine.Connected || st.Profile != "p1" {
		t.Errorf("got %s %s, want state connected p1", name, data)
	}

	f.emit(api.SubscriptionEvent(subsvc.Event{Kind: subsvc.Failed, ID: "s1", Code: subsvc.CodeDeviceLimit}))
	name, data = sr.next(t)
	if name != "subscription" || data != `{"id":"s1","result":"failed","code":"device_limit","diff":{"added":[],"removed":[],"changed":[],"warnings":[]}}` {
		t.Errorf("got %s %s", name, data)
	}
	f.emit(api.SubscriptionEvent(subsvc.Event{Kind: subsvc.Updated, ID: "s1", Diff: profile.Diff{Added: []string{"p2"}}}))
	name, data = sr.next(t)
	if name != "subscription" || data != `{"id":"s1","result":"updated","diff":{"added":["p2"],"removed":[],"changed":[],"warnings":[]}}` {
		t.Errorf("got %s %s", name, data)
	}

	f.emit(api.WarningEvent(engine.Error{Code: engine.WarnProxyDrift, Message: "system proxy changed"}))
	name, data = sr.next(t)
	if name != "warning" || data != `{"code":"proxy_drift","message":"system proxy changed"}` {
		t.Errorf("got %s %s", name, data)
	}

	// Stop ends the stream and the subscription.
	e.srv.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for f.listenerCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.listenerCount(); n != 0 {
		t.Errorf("%d subscriptions still open after Stop", n)
	}
}

func TestErrorBodiesCarryNoSecret(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	tests := []struct {
		name       string
		err        error
		method     string
		path, body string
		status     int
		want       string
	}{
		{"wrapped subsvc error", fmt.Errorf("fetch %s: %w", subURL, &subsvc.Error{Code: subsvc.CodeNetwork, Message: "the provider did not answer"}),
			"POST", "/v1/subscriptions", `{"url":"` + subURL + `"}`, 422, `{"code":"network","message":"the provider did not answer"}`},
		{"subsvc not found", &subsvc.Error{Code: subsvc.CodeNotFound, Message: "no such subscription"},
			"POST", "/v1/subscriptions/s9/update", "", 404, `{"code":"not_found","message":"no such subscription"}`},
		{"subsvc invalid url", &subsvc.Error{Code: subsvc.CodeInvalidURL, Message: "not an http(s) URL"},
			"POST", "/v1/subscriptions", `{"url":"x"}`, 400, `{"code":"invalid_url","message":"not an http(s) URL"}`},
		{"wrapped engine conflict", fmt.Errorf("connect via %s: %w", subURL, &engine.Error{Code: engine.CodeProxyConflict, Message: "a foreign proxy is set", Conflict: &engine.Conflict{PAC: true}}),
			"POST", "/v1/connect", `{"profile":"p1"}`, 409, `{"code":"proxy_conflict","message":"a foreign proxy is set"}`},
		{"engine no conflict", &engine.Error{Code: engine.CodeNoConflict, Message: "no conflict pending"},
			"POST", "/v1/proxy/resolve-conflict", `{"force":true}`, 409, `{"code":"no_conflict","message":"no conflict pending"}`},
		{"devtools error with a path", &devtools.Error{Code: devtools.CodeConflict, Target: "claude", Err: fmt.Errorf("/home/u/%s/settings.json: %w", subTok, devtools.ErrChanged)},
			"POST", "/v1/devtools", `{"on":true}`, 409, `{"code":"devtools_conflict","message":"devtools: claude: devtools_conflict"}`},
		{"joined devtools errors", errors.Join(&devtools.Error{Code: devtools.CodeIO, Target: "vscode", Err: errors.New(subURL)}),
			"POST", "/v1/devtools", `{"on":false}`, 422, `{"code":"devtools_io","message":"devtools: vscode: devtools_io"}`},
		{"settings refused", fmt.Errorf("save %s: %w", subTok, settings.ErrRefuseEmpty),
			"PUT", "/v1/settings", `{"version":1}`, 400, `{"code":"settings_empty","message":"refusing to overwrite the settings with empty ones"}`},
		{"api error", fmt.Errorf("%s: %w", subURL, &api.Error{Code: api.CodeNotFound, Message: "no such profile"}),
			"POST", "/v1/connect", `{"profile":"zz"}`, 404, `{"code":"not_found","message":"no such profile"}`},
		{"shutting down", &api.Error{Code: api.CodeShuttingDown, Message: "the daemon is shutting down"},
			"POST", "/v1/connect", `{"profile":"p1"}`, 503, `{"code":"shutting_down","message":"the daemon is shutting down"}`},
		{"unknown error", fmt.Errorf("dial %s: connection refused", subURL),
			"DELETE", "/v1/subscriptions/s1", "", 500, `{"code":"internal","message":"internal error"}`},
	}
	for _, tc := range tests {
		f.setErr(tc.err)
		code, body := e.req(tc.method, tc.path, tc.body, nil)
		if code != tc.status || strings.TrimSpace(body) != tc.want {
			t.Errorf("%s: %d %s, want %d %s", tc.name, code, body, tc.status, tc.want)
		}
		for _, s := range []string{subURL, subTok, subPath, "/home/u"} {
			if strings.Contains(body, s) {
				t.Errorf("%s: body leaks %q", tc.name, s)
			}
		}
	}
}

func TestSubscriptionsListRedacted(t *testing.T) {
	f := newFake()
	node := &link.Node{Scheme: "vless", Remark: "alpha", Address: nodeServer, Port: 443,
		Params: map[string]string{"id": nodeID, "password": nodePass, "security": "reality"},
		Raw:    "vless://" + nodeID + "@" + nodeServer + ":443?security=reality#alpha"}
	p := profile.Profile{ID: "p1", Name: "alpha", SubscriptionID: "s1", Node: node,
		RoutingSource: profile.Source{Kind: profile.SourcePreset, Preset: profile.PresetAllExceptRU}}
	f.subs = []profile.Subscription{{
		ID: "s1", URL: subURL, Title: "My provider", UA: "zatvor/1", SendDevice: true, ProviderRouting: &happ.Profile{},
		Profiles: []profile.Profile{p}, Info: subhdr.Info{SupportURL: "https://support.example.org/chat"},
	}, {
		ID: "s2", URL: "user:" + nodePass + "@sub2.example.org/" + subTok, Title: "Second",
	}}
	f.profiles = []profile.Profile{p}
	e := startServer(t, f)

	code, body := e.req("GET", "/v1/subscriptions", "", nil)
	if code != 200 {
		t.Fatalf("status %d (%s)", code, body)
	}
	var got struct {
		Subscriptions []api.SubscriptionInfo `json:"subscriptions"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Subscriptions) != 2 || got.Subscriptions[0].Host != "sub.example.org" || got.Subscriptions[0].Profiles != 1 ||
		got.Subscriptions[0].Title != "My provider" || !got.Subscriptions[0].SendDevice || got.Subscriptions[1].Host != "sub2.example.org" ||
		got.Subscriptions[0].SupportURL != "https://support.example.org/chat" || got.Subscriptions[1].SupportURL != "" ||
		!got.Subscriptions[0].HasProviderRouting || got.Subscriptions[0].HasHappRouting || got.Subscriptions[1].HasProviderRouting {
		t.Errorf("subscriptions = %+v", got.Subscriptions)
	}

	code, pbody := e.req("GET", "/v1/profiles", "", nil)
	if code != 200 {
		t.Fatalf("profiles: status %d (%s)", code, pbody)
	}
	if want := `{"profiles":[{"id":"p1","name":"alpha","subscription":"s1","kind":"link","protocol":"vless","routing":"preset","disabled":false}]}`; strings.TrimSpace(pbody) != want {
		t.Errorf("profiles = %s, want %s", pbody, want)
	}

	code, abody := e.req("POST", "/v1/subscriptions", `{"url":"`+subURL+`","ua":"ua/2"}`, nil)
	if code != 200 || !strings.Contains(abody, `"host":"sub.example.org"`) || !strings.Contains(abody, `"added":["p1"]`) {
		t.Errorf("add: %d %s", code, abody)
	}
	if f.added != [2]string{subURL, "ua/2"} {
		t.Errorf("backend got %q", f.added)
	}

	for _, b := range []string{body, pbody, abody} {
		for _, s := range []string{subTok, subPath, nodeID, nodePass, nodeServer, "token="} {
			if strings.Contains(b, s) {
				t.Errorf("response leaks %q: %s", s, b)
			}
		}
	}
}

func TestBodyLimit(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	big := `{"url":"https://x.example/","ua":"` + strings.Repeat("a", api.MaxBody) + `"}`
	code, body := e.req("POST", "/v1/subscriptions", big, nil)
	if code != http.StatusRequestEntityTooLarge || strings.TrimSpace(body) != `{"code":"body_too_large","message":"request body over 65536 bytes"}` {
		t.Errorf("with Content-Length: %d %s", code, body)
	}
	// Chunked, so the length is only known while reading.
	code, body = e.req("POST", "/v1/subscriptions", "", func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader(big))
		r.ContentLength = -1
	})
	if code != http.StatusRequestEntityTooLarge {
		t.Errorf("chunked: %d %s", code, body)
	}
	if f.added != [2]string{} {
		t.Errorf("backend was called with an oversized body")
	}
	// Just under the limit is fine.
	ok := `{"url":"https://x.example/","ua":"` + strings.Repeat("a", api.MaxBody-64) + `"}`
	if code, body := e.req("POST", "/v1/subscriptions", ok, nil); code != 200 {
		t.Errorf("under the limit: %d %.200s", code, body)
	}
}

func TestBadRequests(t *testing.T) {
	e := startServer(t, newFake())
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/v1/connect", `{"profile":`},
		{"POST", "/v1/connect", `{"profile":""}`},
		{"POST", "/v1/connect", `{"profile":"p1"} {"profile":"p2"}`},
		{"POST", "/v1/subscriptions", `{"ua":"x"}`},
		{"POST", "/v1/devtools", `{}`},
		{"POST", "/v1/proxy/resolve-conflict", `{}`},
		{"PUT", "/v1/settings", `[]`},
	} {
		code, body := e.req(tc.method, tc.path, tc.body, nil)
		if code != 400 || !strings.HasPrefix(body, `{"code":"bad_request","message":`) {
			t.Errorf("%s %s %s: %d %s", tc.method, tc.path, tc.body, code, body)
		}
	}
	for _, tc := range []struct{ method, path string }{{"GET", "/v1/nope"}, {"GET", "/"}, {"DELETE", "/v1/status"}} {
		code, body := e.req(tc.method, tc.path, "", nil)
		if code != 404 || strings.TrimSpace(body) != `{"code":"not_found","message":"no such endpoint"}` {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, code, body)
		}
	}
}

func TestRoutesReachBackend(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	check := func(method, path, body, want string) {
		t.Helper()
		code, got := e.req(method, path, body, nil)
		if code != 200 || strings.TrimSpace(got) != want {
			t.Errorf("%s %s: %d %s, want %s", method, path, code, got, want)
		}
	}
	check("POST", "/v1/connect", `{"profile":"p1"}`, `{"phase":"connected","profile":"p1","ports":{"Mixed":0,"Probe":0,"DevTools":0,"API":0},"check":{"status":"","at":"0001-01-01T00:00:00Z","gen":0},"netGen":0,"safe":false}`)
	check("GET", "/v1/status", "", `{"phase":"connected","profile":"p1","ports":{"Mixed":0,"Probe":0,"DevTools":0,"API":0},"check":{"status":"","at":"0001-01-01T00:00:00Z","gen":0},"netGen":0,"safe":false}`)
	check("POST", "/v1/disconnect", "", `{"phase":"disconnected","ports":{"Mixed":0,"Probe":0,"DevTools":0,"API":0},"check":{"status":"","at":"0001-01-01T00:00:00Z","gen":0},"netGen":0,"safe":false}`)
	check("POST", "/v1/proxy/resolve-conflict", `{"force":false}`, `{"phase":"disconnected","ports":{"Mixed":0,"Probe":0,"DevTools":0,"API":0},"check":{"status":"","at":"0001-01-01T00:00:00Z","gen":0},"netGen":0,"safe":false}`)
	check("POST", "/v1/subscriptions/s7/update", "", `{"diff":{"added":[],"removed":[],"changed":["p1"],"warnings":[]}}`)
	check("DELETE", "/v1/subscriptions/s8", "", `{"ok":true}`)
	check("GET", "/v1/devtools", "", `{"on":false,"targets":[{"name":"claude","path":"/x/settings.json","state":"off"}]}`)
	if f.devtools != nil {
		t.Errorf("GET /v1/devtools must not change dev tools, got %v", *f.devtools)
	}
	check("POST", "/v1/devtools", `{"on":true}`, `{"targets":[{"name":"claude","path":"/x/settings.json","state":"on"}]}`)
	check("PUT", "/v1/settings", `{"version":1,"ports":{"Mixed":1,"Probe":2,"DevTools":3,"API":4},"logLevel":"info"}`,
		`{"version":1,"ports":{"Mixed":1,"Probe":2,"DevTools":3,"API":4},"activeProfile":"","devTools":false,"logLevel":"info","updateOnStart":false,"localApiPort":0,"startAtLogin":false,"ui":{"lang":"","theme":"","hideIP":false},"protection":{"enabled":false,"mode":"","keepFrozen":false,"onQuit":"","onProblem":"","closeAfterSec":0,"groups":[],"trusted":[],"failover":{"enabled":false,"profiles":[]}}}`)
	check("POST", "/v1/show", "", `{"ok":true}`)
	if f.connected != "p1" || f.updated != "s7" || f.removed != "s8" || f.devtools == nil || !*f.devtools ||
		f.force == nil || *f.force || f.shows != 1 || f.set.LogLevel != "info" {
		t.Errorf("backend saw connect %q update %q remove %q devtools %v force %v shows %d settings %+v",
			f.connected, f.updated, f.removed, f.devtools, f.force, f.shows, f.set)
	}
}

func TestStartTwiceFails(t *testing.T) {
	e := startServer(t, newFake())
	if _, err := e.srv.Start(context.Background()); err == nil {
		t.Error("second Start succeeded")
	}
}

func TestUncleanPathIsJSON404(t *testing.T) {
	e := startServer(t, newFake())
	for _, p := range []string{"/v1//status", "/v1/./status", "/v1/x/../status", "/v1/status/", "//v1/status"} {
		code, body := e.req("GET", p, "", nil) // the client would follow a redirect
		if code != 404 || strings.TrimSpace(body) != `{"code":"not_found","message":"no such endpoint"}` {
			t.Errorf("%s: %d %s, want the JSON 404", p, code, body)
		}
	}
	// The checks still come first.
	code, body := e.req("GET", "/v1//status", "", func(r *http.Request) { r.Header.Del("Authorization") })
	wantForbidden(t, "unclean path without token", code, body)
}

func TestSSEStalledReaderIsDropped(t *testing.T) {
	restore := api.SetSSEWriteTimeout(200 * time.Millisecond)
	defer restore()
	f := newFake()
	e := startServer(t, f)
	c, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.(*net.TCPConn).SetReadBuffer(4 << 10)
	fmt.Fprintf(c, "GET /v1/events HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", e.addr, e.token)
	deadline := time.Now().Add(5 * time.Second)
	for f.listenerCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.listenerCount() == 0 {
		t.Fatal("the stream never subscribed")
	}
	// Never read: the socket buffers fill, a write blocks and must time out.
	big := engine.State{Phase: engine.Connected, Profile: strings.Repeat("p", 64<<10)}
	deadline = time.Now().Add(20 * time.Second)
	for f.listenerCount() != 0 && time.Now().Before(deadline) {
		f.emit(api.StateEvent(big))
		time.Sleep(time.Millisecond)
	}
	if f.listenerCount() != 0 {
		t.Fatal("a stalled stream is still subscribed")
	}
}

func TestSSEIdleStreamSurvivesKeepAlives(t *testing.T) {
	// Keep-alives and a late event come long after the write timeout: the
	// deadline must count from each write, not from the last wake-up.
	defer api.SetSSEWriteTimeout(200 * time.Millisecond)()
	defer api.SetSSEKeepAlive(500 * time.Millisecond)()
	f := newFake()
	e := startServer(t, f)
	r, _ := http.NewRequest("GET", "http://"+e.addr+"/v1/events", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	line := func() string {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("stream ended: %v", sc.Err())
		}
		return sc.Text()
	}
	if l := line(); l != "event: state" {
		t.Fatalf("first line %q", l)
	}
	keepAlives := 0
	for keepAlives < 2 {
		if line() == ": keep-alive" {
			keepAlives++
		}
	}
	time.Sleep(700 * time.Millisecond) // an event well after the last write
	f.emit(api.WarningEvent(engine.Error{Code: "late", Message: "late"}))
	for {
		l := line()
		if l == "event: warning" {
			break
		}
		if l != "" && l != ": keep-alive" {
			t.Fatalf("unexpected line %q", l)
		}
	}
	if l := line(); l != `data: {"code":"late","message":"late"}` {
		t.Errorf("late event data %q", l)
	}
}

// syncBuffer is a bytes.Buffer safe for the server's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestPanicValueNotLogged(t *testing.T) {
	var buf syncBuffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf) // where net/http logs when Server.ErrorLog is nil
	defer func() { log.SetOutput(prev); log.SetFlags(flags) }()
	f := newFake()
	f.panicMsg = "panic holding " + subURL
	e := startServer(t, f)
	r, _ := http.NewRequest("GET", "http://"+e.addr+"/v1/status", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	if resp, err := client.Do(r); err == nil {
		resp.Body.Close()
	}
	e.srv.Stop()
	if out := buf.String(); strings.Contains(out, subTok) || strings.Contains(out, "panic") {
		t.Errorf("server logged %q", out)
	}
}

func TestCheckRoute(t *testing.T) {
	f := newFake()
	f.checkRes = engine.CheckResult{Status: engine.OK, IPv4: "203.0.113.9", At: time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC), Gen: 3}
	e := startServer(t, f)
	code, body := e.req("POST", "/v1/check", "", nil)
	if want := `{"status":"ok","ipv4":"203.0.113.9","at":"2026-11-22T10:00:00Z","gen":3}`; code != 200 || strings.TrimSpace(body) != want {
		t.Errorf("check: %d %s, want 200 %s", code, body, want)
	}
	f.setErr(&engine.Error{Code: engine.CodeNotConnected, Message: "not connected"})
	code, body = e.req("POST", "/v1/check", "", nil)
	if want := `{"code":"not_connected","message":"not connected"}`; code != 409 || strings.TrimSpace(body) != want {
		t.Errorf("not connected: %d %s, want 409 %s", code, body, want)
	}
	if code, body := e.req("GET", "/v1/check", "", nil); code != 404 {
		t.Errorf("GET /v1/check: %d %s", code, body)
	}
	code, body = e.req("POST", "/v1/check", "", func(r *http.Request) { r.Header.Del("Authorization") })
	wantForbidden(t, "check without token", code, body)
	if f.checks != 2 {
		t.Errorf("backend saw %d checks, want 2", f.checks)
	}
}

// diagReq is GET /v1/diag; it returns the status, Content-Type and body.
func (e *env) diagReq(mod func(*http.Request)) (int, string, []byte) {
	e.t.Helper()
	r, err := http.NewRequest("GET", "http://"+e.addr+"/v1/diag", nil)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+e.token)
	if mod != nil {
		mod(r)
	}
	resp, err := client.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), b
}

func TestDiagRoute(t *testing.T) {
	f := newFake()
	f.diagBody = []byte("PK\x03\x04 pretend zip")
	e := startServer(t, f)
	code, ct, body := e.diagReq(nil)
	if code != 200 || ct != "application/zip" || string(body) != string(f.diagBody) {
		t.Errorf("diag: %d %q %q", code, ct, body)
	}
	// An error after the first bytes still gives a JSON error, never part
	// of a zip.
	f.setErr(fmt.Errorf("read %s: %w", subURL, errors.New("disk on fire")))
	code, ct, body = e.diagReq(nil)
	if want := `{"code":"internal","message":"internal error"}`; code != 500 || !strings.HasPrefix(ct, "application/json") || strings.TrimSpace(string(body)) != want {
		t.Errorf("failing diag: %d %q %s, want 500 %s", code, ct, body, want)
	}
	f.setErr(nil)
	for name, mod := range map[string]func(*http.Request){
		"no token":       func(r *http.Request) { r.Header.Del("Authorization") },
		"wrong Host":     func(r *http.Request) { r.Host = "localhost" },
		"foreign Origin": func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
	} {
		code, _, body := e.diagReq(mod)
		wantForbidden(t, "diag "+name, code, string(body))
	}
}

// R57: Republish writes the token and discovery files again for the
// running listener; nothing is restarted.
func TestRepublishRewritesFiles(t *testing.T) {
	e := startServer(t, newFake())
	before, err := api.ReadDiscovery(e.dirs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(e.dirs.Run); err != nil { // a cleaner took the whole directory
		t.Fatal(err)
	}
	if err := e.srv.Republish(); err != nil {
		t.Fatal(err)
	}
	after, err := api.ReadDiscovery(e.dirs)
	if err != nil || after != before {
		t.Fatalf("discovery = %+v, %v; want %+v", after, err, before)
	}
	tok, err := api.ReadToken(e.dirs)
	if err != nil || tok != e.token {
		t.Fatalf("token rewritten as a different one (%v)", err)
	}
	if st, body := e.req("GET", "/v1/status", "", nil); st != 200 {
		t.Fatalf("status after Republish: %d %s", st, body)
	}
	e.srv.Stop()
	if err := e.srv.Republish(); err == nil {
		t.Fatal("Republish after Stop succeeded")
	}
	for _, name := range []string{api.TokenFile, api.DiscoveryFile} {
		if _, err := os.Stat(filepath.Join(e.dirs.Run, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s there after Stop (%v)", name, err)
		}
	}
}

func TestEditUnknownField(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	for _, body := range []string{`{"url":"https://secret.example/x"}`, `{"ua":"X","extra":1}`, `{"routing":{"kind":"preset","preset":"all-proxy","x":1}}`, `[]`} {
		code, resp := e.req("PATCH", "/v1/subscriptions/s1", body, nil)
		if code != 400 || !strings.Contains(resp, `"code":"bad_request"`) {
			t.Errorf("%s: %d %s", body, code, resp)
		}
		if strings.Contains(resp, "secret.example") {
			t.Errorf("response echoes the URL: %s", resp)
		}
	}
	if f.edited != "" {
		t.Fatal("backend was called")
	}
	for _, body := range []string{`{"routing":{"kind":"nope"}}`, `{"routing":{"kind":"preset","preset":"x"}}`, `{"routing":{"kind":"happ","preset":"all-proxy"}}`} {
		if code, resp := e.req("PATCH", "/v1/subscriptions/s1", body, nil); code != 400 {
			t.Errorf("%s: %d %s", body, code, resp)
		}
	}
}

func TestEditSubscriptionRoute(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	code, body := e.req("PATCH", "/v1/subscriptions/s1", `{"ua":"X/1","sendDevice":false,"routing":{"kind":"preset","preset":"all-except-ru"}}`, nil)
	if code != 200 || !strings.Contains(body, `"happHint":true`) || !strings.Contains(body, `"subscription"`) {
		t.Fatalf("%d %s", code, body)
	}
	if f.edited != "s1" || *f.edit.UA != "X/1" || *f.edit.SendDevice || f.edit.Routing.Preset != profile.PresetAllExceptRU {
		t.Fatalf("%+v", f.edit)
	}
	f.setErr(&subsvc.Error{Code: "no_happ_routing", Message: "no Happ routing profile is imported for the subscription"})
	code, body = e.req("PATCH", "/v1/subscriptions/s1", `{"routing":{"kind":"happ"}}`, nil)
	if code != 422 || !strings.Contains(body, `"code":"no_happ_routing"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestImportRoute(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	code, body := e.req("POST", "/v1/import", `{"text":"vless://x","subscription":"s1","ua":"U/1"}`, nil)
	if strings.Contains(body, "vless://x") {
		t.Fatalf("response echoes the pasted text: %s", body)
	}
	if code != 200 || !strings.Contains(body, `"kind":"profiles"`) || !strings.Contains(body, `"manual":true`) || !strings.Contains(body, `"added":["p1"]`) {
		t.Fatalf("%d %s", code, body)
	}
	if f.imported != "vless://x" || f.importOpt.Subscription != "s1" || f.importOpt.UA != "U/1" {
		t.Fatalf("%q %+v", f.imported, f.importOpt)
	}
	code, body = e.req("POST", "/v1/import", `{"text":"  "}`, nil)
	if code != 400 || !strings.Contains(body, `"code":"bad_request"`) {
		t.Fatalf("%d %s", code, body)
	}
	for _, tc := range []struct {
		code   string
		status int
	}{{"routing_needs_subscription", 400}, {"manual_subscription", 409}, {"unrecognized", 422}, {"invalid_profile", 422}} {
		f.setErr(&subsvc.Error{Code: tc.code, Message: "m"})
		code, body = e.req("POST", "/v1/import", `{"text":"abc"}`, nil)
		if code != tc.status || !strings.Contains(body, `"code":"`+tc.code+`"`) {
			t.Fatalf("%s: %d %s", tc.code, code, body)
		}
	}
}

func TestManualCannotUpdateRoute(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	f.setErr(&subsvc.Error{Code: "manual_subscription", Message: "m"})
	code, body := e.req("POST", "/v1/subscriptions/manual/update", "", nil)
	if code != 409 || !strings.Contains(body, `"code":"manual_subscription"`) || f.updated != "manual" {
		t.Fatalf("%d %s", code, body)
	}
	f.setErr(nil)
	code, body = e.req("DELETE", "/v1/subscriptions/manual", "", nil)
	if code != 200 || f.removed != "manual" {
		t.Fatalf("%d %s", code, body)
	}
}

func TestGetSettingsNoSecrets(t *testing.T) {
	f := newFake()
	f.set.UI = settings.UIPrefs{Lang: "ru", Theme: "dark"}
	e := startServer(t, f)
	code, body := e.req("GET", "/v1/settings", "", nil)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	want, _ := json.Marshal(f.set)
	if strings.TrimSpace(body) != string(want) {
		t.Fatalf("body %s, want %s", body, want)
	}
	if strings.Contains(body, e.token) {
		t.Fatal("token in settings")
	}
}

func TestLatencyRoute(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	code, body := e.req("POST", "/v1/latency", `{"ids":["p1","p2"]}`, nil)
	if code != 200 || strings.TrimSpace(body) != `{"results":[{"id":"p1","ms":42},{"id":"p2","code":"latency_failed"}]}` {
		t.Fatalf("latency = %d %s", code, body)
	}
	if len(f.latencyIDs) != 2 {
		t.Fatalf("backend saw ids %v", f.latencyIDs)
	}
	// No body at all means every profile.
	if code, body = e.req("POST", "/v1/latency", "", nil); code != 200 || len(f.latencyIDs) != 0 {
		t.Fatalf("latency without body = %d %s, ids %v", code, body, f.latencyIDs)
	}
	f.setErr(&api.Error{Code: api.CodeBusy, Message: "a latency test is running"})
	if code, body = e.req("POST", "/v1/latency", `{}`, nil); code != 409 || !strings.Contains(body, `"busy"`) {
		t.Fatalf("busy = %d %s, want 409 busy", code, body)
	}
	f.setErr(&api.Error{Code: api.CodeNotFound, Message: "no such profile"})
	if code, _ = e.req("POST", "/v1/latency", `{"ids":["zz"]}`, nil); code != 404 {
		t.Fatalf("unknown id = %d, want 404", code)
	}
}

func TestQuitRouteAnswers202First(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	code, body := e.req("POST", "/v1/quit", "", nil)
	if code != 202 || strings.TrimSpace(body) != `{"ok":true}` {
		t.Fatalf("quit = %d %s, want 202", code, body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		n := f.quits
		f.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("backend saw %d quits, want 1", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestShowEventWire(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	r, _ := http.NewRequest("GET", "http://"+e.addr+"/v1/events", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sr := &sseReader{bufio.NewScanner(resp.Body)}
	sr.next(t) // the state
	sr.next(t) // the protection view
	f.emit(api.ShowEvent())
	if name, data := sr.next(t); name != "show" || data != "{}" {
		t.Fatalf("event %q data %q, want show with {}", name, data)
	}
}

func TestInfo(t *testing.T) {
	e := startServer(t, newFake())
	code, body := e.req("GET", "/v1/info", "", nil)
	want := `{"version":"0.1.0","os":"windows","xrayVersion":"26.11.9","uaPresets":{"zatvor":"Zatvor/0.1.0 (windows)","happCompatible":"Zatvor/0.1.0 (windows; happ-compatible)","happ":"Happ/4.7.2/Windows/zatvor"}}`
	if code != 200 || strings.TrimSpace(body) != want {
		t.Fatalf("info: %d %s", code, body)
	}
	for _, s := range []string{subTok, subPath, nodeID, nodePass, "token="} {
		if strings.Contains(body, s) {
			t.Errorf("info leaks %q", s)
		}
	}
	if code, _ := e.req("GET", "/v1/info", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer bad") }); code == 200 {
		t.Error("info answered without a valid token")
	}
}

func TestHistoryAndStatsRoutes(t *testing.T) {
	f := newFake()
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	f.hist = []history.Event{
		{At: base, Kind: history.KindTunnelDown},
		{At: base.Add(8 * time.Second), Kind: history.KindTunnelUp, Dur: 8 * time.Second},
		{At: base.Add(time.Hour), Kind: history.KindClosed, Apps: []string{"a.exe"}},
	}
	e := startServer(t, f)
	code, body := e.req("GET", "/v1/history", "", nil)
	if code != 200 || !strings.Contains(body, `"kind":"tunnel_up"`) || !strings.Contains(body, `"durMs":8000`) || strings.Count(body, `"kind"`) != 3 {
		t.Errorf("history: %d %s", code, body)
	}
	code, body = e.req("GET", "/v1/history?since="+base.Add(time.Minute).Format(time.RFC3339), "", nil)
	if code != 200 || strings.Count(body, `"kind"`) != 1 || !strings.Contains(body, `"apps":["a.exe"]`) {
		t.Errorf("history since: %d %s", code, body)
	}
	if code, body = e.req("GET", "/v1/history?since=yesterday", "", nil); code != 400 || !strings.Contains(body, `"bad_request"`) {
		t.Errorf("bad since: %d %s", code, body)
	}
	code, body = e.req("GET", "/v1/stats", "", nil)
	if code != 200 || !strings.Contains(body, `"drops":1`) || !strings.Contains(body, `"closed":1`) || !strings.Contains(body, `"avgPauseMs":8000`) {
		t.Errorf("stats: %d %s", code, body)
	}
	f2 := newFake()
	e2 := startServer(t, f2)
	if _, body = e2.req("GET", "/v1/history", "", nil); !strings.Contains(body, `"events":[]`) {
		t.Errorf("empty history: %s", body)
	}
}
