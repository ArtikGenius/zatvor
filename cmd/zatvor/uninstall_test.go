package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/journal"
)

// buildZatvord builds the daemon of this tree (a dev build: safe by
// default, so a revert only reaches the recorder).
func buildZatvord(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go tool not found: %v", err)
	}
	exe := filepath.Join(t.TempDir(), "zatvord")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if out, err := exec.Command(goBin, "build", "-o", exe, "../zatvord").CombinedOutput(); err != nil {
		t.Fatalf("go build zatvord: %v\n%s", err, out)
	}
	return exe
}

func pendingEntries(t *testing.T, dir string) int {
	t.Helper()
	j, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := j.Pending()
	if err != nil {
		t.Fatal(err)
	}
	return len(p)
}

func TestUninstallCleanupNoDaemon(t *testing.T) {
	base := filepath.Join(t.TempDir(), "zatvor")
	dirs, err := appdir.Resolve(base)
	if err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(dirs.Journal, "safe")
	j, err := journal.Open(safe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Begin(journal.Entry{Kind: "sysproxy", Target: "ras:x", Prev: []byte(`{}`), Applied: []byte(`{"enabled":true}`)}); err != nil {
		t.Fatal(err)
	}
	if n := pendingEntries(t, safe); n != 1 {
		t.Fatalf("setup: %d pending", n)
	}
	exe := buildZatvord(t)
	old := zatvordPath
	zatvordPath = func() (string, error) { return exe, nil }
	t.Cleanup(func() { zatvordPath = old })

	code, out, errOut := zatvor(t, "", "uninstall-cleanup", "--data-dir", base)
	if code != 0 {
		t.Fatalf("uninstall-cleanup = %d %q %q", code, out, errOut)
	}
	if n := pendingEntries(t, safe); n != 0 {
		t.Fatalf("%d journal entries still pending: no revert ran", n)
	}
}

func TestUninstallCleanupQuitsRunningDaemon(t *testing.T) {
	var f *fakeAPI
	quit := 0
	f = newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/quit": func(w http.ResponseWriter, _ *http.Request) {
			quit++
			writeJSON(w, 202, `{"ok":true}`)
			go func() {
				time.Sleep(150 * time.Millisecond)
				os.Remove(filepath.Join(f.dataDir, "run", "api.json"))
			}()
		},
	})
	old := zatvordPath
	zatvordPath = func() (string, error) { t.Error("revert-only ran while the daemon was up"); return "", io.EOF }
	t.Cleanup(func() { zatvordPath = old })
	start := time.Now()
	code, _, errOut := zatvor(t, f.token, "uninstall-cleanup", "--data-dir", f.dataDir)
	if code != 0 || quit != 1 {
		t.Fatalf("uninstall-cleanup = %d %q, quit calls %d", code, errOut, quit)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("returned before api.json went away")
	}
}

func TestUninstallCleanupDaemonDoesNotStop(t *testing.T) {
	f := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/quit": serve(202, `{"ok":true}`)})
	old := quitWait
	quitWait = 300 * time.Millisecond
	t.Cleanup(func() { quitWait = old })
	var out, errb bytes.Buffer
	code := run([]string{"uninstall-cleanup", "--data-dir", f.dataDir}, func(string) string { return "" }, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "did not stop") {
		t.Fatalf("exit %d, stderr %q; want 1 and \"did not stop\"", code, errb.String())
	}
	if strings.Contains(errb.String(), f.token) {
		t.Fatal("printed the token")
	}
}

func TestUninstallCleanupLog(t *testing.T) {
	f := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/quit": serve(202, `{"ok":true}`)})
	old := quitWait
	quitWait = 200 * time.Millisecond
	t.Cleanup(func() { quitWait = old })
	logFile := filepath.Join(t.TempDir(), "cleanup.log")
	code, _, _ := zatvor(t, f.token, "uninstall-cleanup", "--data-dir", f.dataDir, "--log", logFile)
	b, err := os.ReadFile(logFile)
	if code != 1 || err != nil || !strings.Contains(string(b), "did not stop") {
		t.Fatalf("exit %d, log %q (%v); want 1 and the message in the log", code, b, err)
	}
}
