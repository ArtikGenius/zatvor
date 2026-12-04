package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestHelperChild is the command "zatvor run" starts in the tests below: the
// test binary itself, selected by an environment variable. It is a process
// the test spawns, and the only kind these tests ever act on.
func TestHelperChild(t *testing.T) {
	mode := os.Getenv("ZATVOR_TEST_HELPER")
	if mode == "" {
		t.Skip("helper process only")
	}
	if m := os.Getenv("ZATVOR_TEST_MARKER"); m != "" {
		_ = os.WriteFile(m, []byte("started"), 0o600)
	}
	switch {
	case strings.HasPrefix(mode, "exit"):
		n, _ := strconv.Atoi(strings.TrimPrefix(mode, "exit"))
		os.Exit(n)
	case mode == "sleep":
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

// helperArgs is the argument list after "--": this test binary running only
// TestHelperChild.
func helperArgs() []string {
	return []string{"--", os.Args[0], "-test.run=^TestHelperChild$"}
}

func withCreated(t *testing.T) {
	t.Helper()
	old := processCreated
	// Where the OS can say (Windows), the real creation time is used: the
	// CLI then resumes its child through the verified-handle check.
	processCreated = func(pid int) (time.Time, error) {
		if c, err := old(pid); err == nil {
			return c, nil
		}
		return time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), nil
	}
	t.Cleanup(func() { processCreated = old })
}

type runAPI struct {
	*fakeAPI
	mu       sync.Mutex
	checks   []string
	register map[string]any
}

// newRunAPI serves the run routes: check answers dec, POST /v1/run answers
// regStatus/regBody, GET /v1/run/x answers closed.
func newRunAPI(t *testing.T, dec string, regStatus int, regBody string, closed bool) *runAPI {
	r := &runAPI{}
	r.fakeAPI = newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/run/check": func(w http.ResponseWriter, req *http.Request) {
			b, _ := io.ReadAll(req.Body)
			r.mu.Lock()
			r.checks = append(r.checks, string(b))
			r.mu.Unlock()
			writeJSON(w, 200, dec)
		},
		"POST /v1/run": func(w http.ResponseWriter, req *http.Request) {
			var m map[string]any
			_ = json.NewDecoder(req.Body).Decode(&m)
			r.mu.Lock()
			r.register = m
			r.mu.Unlock()
			writeJSON(w, regStatus, regBody)
		},
		"GET /v1/run/x": serve(200, `{"id":"x","done":true,"closed":`+strconv.FormatBool(closed)+`}`),
	})
	return r
}

const okReg = `{"id":"x","group":"run:x"}`

func runCLI(t *testing.T, dataDir string, extra ...string) (int, string, string) {
	t.Helper()
	args := append([]string{"run", "--data-dir", dataDir}, extra...)
	return zatvor(t, "", append(args, helperArgs()...)...)
}

func TestRunNotAllowed69(t *testing.T) {
	withCreated(t)
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("ZATVOR_TEST_HELPER", "exit0")
	t.Setenv("ZATVOR_TEST_MARKER", marker)
	f := newRunAPI(t, `{"allowed":false,"reason":"tunnel_only_needs_tunnel","message":"the tunnel is not connected"}`, 200, okReg, false)
	code, _, errOut := runCLI(t, f.dataDir)
	if code != 69 || !strings.Contains(errOut, "the tunnel is not connected") {
		t.Fatalf("run = %d %q, want 69 with the reason", code, errOut)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command was started although it is not allowed")
	}
	if f.register != nil {
		t.Fatal("registered")
	}
}

func TestRunNoDaemon69(t *testing.T) {
	withCreated(t)
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("ZATVOR_TEST_HELPER", "exit0")
	t.Setenv("ZATVOR_TEST_MARKER", marker)
	code, _, errOut := runCLI(t, newDataDir(t))
	if code != 69 || !strings.Contains(errOut, "not running") {
		t.Fatalf("run = %d %q, want 69", code, errOut)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command was started without a daemon")
	}
}

func TestRunPassesExitCode(t *testing.T) {
	withCreated(t)
	t.Setenv("ZATVOR_TEST_HELPER", "exit7")
	f := newRunAPI(t, `{"allowed":true}`, 200, okReg, false)
	code, _, errOut := runCLI(t, f.dataDir, "--group", "claude")
	if code != 7 {
		t.Fatalf("run = %d %q, want the child's 7", code, errOut)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.checks) != 1 || !strings.Contains(f.checks[0], `"claude"`) {
		t.Fatalf("checks %q", f.checks)
	}
	r := f.register
	cli, _ := r["cli"].(map[string]any)
	if r["group"] != "claude" || r["pid"].(float64) <= 0 || r["created"] == "" || int(cli["pid"].(float64)) != os.Getpid() {
		t.Fatalf("registration %v", r)
	}
	if int(r["pid"].(float64)) == os.Getpid() {
		t.Fatal("registered itself")
	}
}

func TestRunClosedInFreeze75(t *testing.T) {
	withCreated(t)
	t.Setenv("ZATVOR_TEST_HELPER", "exit1")
	f := newRunAPI(t, `{"allowed":true}`, 200, okReg, true)
	code, _, errOut := runCLI(t, f.dataDir)
	if code != 75 || !strings.Contains(errOut, "closed") {
		t.Fatalf("run = %d %q, want 75", code, errOut)
	}
}

func TestRunRegistrationFailureStopsChild69(t *testing.T) {
	withCreated(t)
	t.Setenv("ZATVOR_TEST_HELPER", "sleep")
	f := newRunAPI(t, `{"allowed":true}`, 422, `{"code":"run_not_allowed","message":"no"}`, false)
	start := time.Now()
	code, _, errOut := runCLI(t, f.dataDir)
	if code != 69 || !strings.Contains(errOut, "stopped") {
		t.Fatalf("run = %d %q, want 69", code, errOut)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatal("the child was not stopped")
	}
}

func TestRunUsage(t *testing.T) {
	dir := newDataDir(t)
	for _, args := range [][]string{
		{"run", "--data-dir", dir},
		{"run", "--data-dir", dir, "--"},
		{"run", "--data-dir", dir, "echo"},
	} {
		if code, _, _ := zatvor(t, "", args...); code != 2 {
			t.Errorf("zatvor %q = %d, want 2", args, code)
		}
	}
}

func TestRunWaitsUntilAllowed(t *testing.T) {
	withCreated(t)
	t.Setenv("ZATVOR_TEST_HELPER", "exit0")
	var n int
	var mu sync.Mutex
	f := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/run/check": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			n++
			ok := n >= 2
			mu.Unlock()
			writeJSON(w, 200, `{"allowed":`+strconv.FormatBool(ok)+`,"message":"not yet"}`)
		},
		"POST /v1/run":  serve(200, okReg),
		"GET /v1/run/x": serve(200, `{"id":"x","done":true,"closed":false}`),
	})
	if code, _, errOut := runCLI(t, f.dataDir, "--wait", "5"); code != 0 {
		t.Fatalf("run = %d %q", code, errOut)
	}
	// Without --wait the first "not allowed" ends it.
	mu.Lock()
	n = -100
	mu.Unlock()
	if code, _, _ := runCLI(t, f.dataDir); code != 69 {
		t.Fatalf("no wait: %d, want 69", code)
	}
}
