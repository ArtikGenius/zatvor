package main

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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

// setup returns a data directory whose safe journal holds one entry and
// the path of a real (dev, safe) zatvord, wired in as the revert command.
func setup(t *testing.T) (base, safeJournal string) {
	t.Helper()
	base = filepath.Join(t.TempDir(), "zatvor")
	dirs, err := appdir.Resolve(base)
	if err != nil {
		t.Fatal(err)
	}
	safeJournal = filepath.Join(dirs.Journal, "safe")
	j, err := journal.Open(safeJournal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Begin(journal.Entry{Kind: "sysproxy", Target: "ras:x", Prev: []byte(`{}`), Applied: []byte(`{"enabled":true}`)}); err != nil {
		t.Fatal(err)
	}
	return base, safeJournal
}

func useZatvord(t *testing.T, f func() (string, error)) {
	t.Helper()
	old, oldUI := zatvordPath, uiWait
	zatvordPath, uiWait = f, 150*time.Millisecond
	t.Cleanup(func() { zatvordPath, uiWait = old, oldUI })
}

func TestUninstallCleanupNoDaemon(t *testing.T) {
	base, safe := setup(t)
	exe := buildZatvord(t)
	useZatvord(t, func() (string, error) { return exe, nil })
	code, out, errOut := zatvor(t, "", "uninstall-cleanup", "--data-dir", base)
	if code != 0 {
		t.Fatalf("uninstall-cleanup = %d %q %q", code, out, errOut)
	}
	if n := pendingEntries(t, safe); n != 0 {
		t.Fatalf("%d journal entries still pending: no revert ran", n)
	}
	if _, err := os.Stat(filepath.Join(base, "run", uninstallMarker)); err == nil {
		t.Fatal("the UI marker was left behind")
	}
}

// The daemon quits, and only after it is gone does the revert-only run (the
// revert is also for a daemon of another mode, or one whose own revert
// failed). A UI, played here by a goroutine, acknowledges the marker.
func TestUninstallCleanupQuitsRunningDaemonThenReverts(t *testing.T) {
	base, safe := setup(t)
	var quit atomic.Int32
	var markerAtQuit atomic.Bool
	var f *fakeAPI
	f = newFakeAPIAt(t, base, map[string]http.HandlerFunc{
		"POST /v1/quit": func(w http.ResponseWriter, _ *http.Request) {
			quit.Add(1)
			_, err := os.Stat(filepath.Join(base, "run", uninstallMarker))
			markerAtQuit.Store(err == nil)
			writeJSON(w, 202, `{"ok":true}`)
			go func() {
				time.Sleep(150 * time.Millisecond)
				os.Remove(filepath.Join(f.dataDir, "run", "api.json"))
				time.Sleep(100 * time.Millisecond)
				os.Remove(filepath.Join(base, "run", uninstallMarker)) // the UI exits
			}()
		},
	})
	exe := buildZatvord(t)
	var goneAtRevert atomic.Bool
	useZatvord(t, func() (string, error) {
		_, err := os.Stat(filepath.Join(base, "run", "api.json"))
		goneAtRevert.Store(err != nil)
		return exe, nil
	})
	uiWait = 5 * time.Second
	code, _, errOut := zatvor(t, f.token, "uninstall-cleanup", "--data-dir", base)
	if code != 0 || quit.Load() != 1 {
		t.Fatalf("uninstall-cleanup = %d %q, quit calls %d", code, errOut, quit.Load())
	}
	if !markerAtQuit.Load() {
		t.Error("the UI marker was not there when the daemon was asked to quit")
	}
	if !goneAtRevert.Load() {
		t.Error("revert-only started before the daemon was gone")
	}
	if n := pendingEntries(t, safe); n != 0 {
		t.Fatalf("%d entries still pending: the quit path did not run revert-only", n)
	}
}

func TestUninstallCleanupDaemonDoesNotStop(t *testing.T) {
	base, _ := setup(t)
	f := newFakeAPIAt(t, base, map[string]http.HandlerFunc{"POST /v1/quit": serve(202, `{"ok":true}`)})
	old := quitWait
	quitWait = 300 * time.Millisecond
	t.Cleanup(func() { quitWait = old })
	var ran atomic.Bool
	exe := buildZatvord(t)
	useZatvord(t, func() (string, error) { ran.Store(true); return exe, nil })
	var out, errb bytes.Buffer
	code := run([]string{"uninstall-cleanup", "--data-dir", base}, func(string) string { return "" }, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "did not stop") {
		t.Fatalf("exit %d, stderr %q; want 1 and \"did not stop\"", code, errb.String())
	}
	if !ran.Load() {
		t.Error("revert-only was skipped after the wait timed out")
	}
	if strings.Contains(errb.String(), f.token) {
		t.Fatal("printed the token")
	}
	if _, err := os.Stat(filepath.Join(base, "run", uninstallMarker)); err == nil {
		t.Fatal("a failed cleanup left the UI marker (the UI would exit for nothing)")
	}
}

func TestUninstallCleanupRevertFailureFails(t *testing.T) {
	base, _ := setup(t)
	useZatvord(t, func() (string, error) { return filepath.Join(t.TempDir(), "no-such-zatvord"), nil })
	code, _, errOut := zatvor(t, "", "uninstall-cleanup", "--data-dir", base)
	if code != 1 || !strings.Contains(errOut, "zatvord --revert-only") {
		t.Fatalf("exit %d, stderr %q; want 1 and how to recover", code, errOut)
	}
}

func TestUninstallCleanupLog(t *testing.T) {
	base, _ := setup(t)
	useZatvord(t, func() (string, error) { return filepath.Join(t.TempDir(), "no-such-zatvord"), nil })
	logFile := filepath.Join(t.TempDir(), "cleanup.log")
	code, _, _ := zatvor(t, "", "uninstall-cleanup", "--data-dir", base, "--log", logFile)
	b, err := os.ReadFile(logFile)
	if code != 1 || err != nil || !strings.Contains(string(b), "zatvord --revert-only") {
		t.Fatalf("exit %d, log %q (%v); want 1 and the message in the log", code, b, err)
	}
	// A log that cannot be created is said once, and the cleanup goes on.
	code, _, errOut := zatvor(t, "", "uninstall-cleanup", "--data-dir", base, "--log", t.TempDir())
	if code != 1 || strings.Count(errOut, "cannot write the log") != 1 {
		t.Fatalf("exit %d, stderr %q; want one \"cannot write the log\" line", code, errOut)
	}
}
