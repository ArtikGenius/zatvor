package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/daemon"
	"github.com/ArtikGenius/zatvor/internal/instance"
	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/safemode"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// TestMain gives this package's daemons (real zatvord processes and the
// in-process ones) their own lock name: on Windows the instance lock is a
// per-user mutex, and test packages run in parallel, so two of them
// starting a daemon would otherwise collide (CI-3). Children inherit it.
func TestMain(m *testing.M) {
	os.Setenv(instance.TestInstanceEnv, fmt.Sprintf("zatvord-tests-%d", os.Getpid()))
	os.Exit(m.Run())
}

func TestZatvordPrintsSafeMode(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go tool not found: %v", err)
	}
	cmd := exec.Command(goBin, "run", ".", "--print-mode")
	cmd.Env = cleanEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "safe (build default)" {
		t.Fatalf("output = %q, want %q", got, "safe (build default)")
	}
}

// TestLiveRefusedWithoutAllowLive: the ADR 0004 gate. --live without
// ZATVOR_ALLOW_LIVE=1 resolves to safe, for --print-mode and for the run.
func TestLiveRefusedWithoutAllowLive(t *testing.T) {
	env := func(string) string { return "" }
	var out, errOut bytes.Buffer
	if code := run([]string{"--live", "--print-mode"}, env, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if got := strings.TrimSpace(out.String()); got != "safe (live refused: ZATVOR_ALLOW_LIVE=1 not set)" {
		t.Fatalf("output = %q", got)
	}
	if mode, _ := safemode.Resolve([]string{"--live"}, env); modeArg(mode) != "--safe" {
		t.Fatalf("the child of a refused --live gets %s, want --safe", modeArg(mode))
	}
}

func TestRejectsBadDataDir(t *testing.T) {
	foreign := t.TempDir()
	doc := filepath.Join(foreign, "thesis.docx")
	if err := os.WriteFile(doc, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(foreign)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"relative/dir", foreign} {
		var out, errOut bytes.Buffer
		code := run([]string{"--data-dir", dir}, func(string) string { return "" }, nil, &out, &errOut)
		if code != 2 || !strings.Contains(errOut.String(), "data directory") {
			t.Errorf("--data-dir %s: exit %d, stderr %q; want 2 and a data-directory message", dir, code, errOut.String())
		}
	}
	if _, err := os.Stat(filepath.Join(foreign, "journal")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a refused data dir got our subdirectories")
	}
	if after, _ := os.Stat(foreign); after.Mode() != before.Mode() {
		t.Fatalf("a refused data dir changed mode %v -> %v", before.Mode(), after.Mode())
	}
}

func TestChildArgs(t *testing.T) {
	got := strings.Join(childArgs(appdir.Dirs{Data: "/x/zatvor"}, "--safe"), " ")
	if got != "--supervised --data-dir /x/zatvor --safe" {
		t.Fatalf("child args = %q", got)
	}
}

// build compiles zatvord into a temp dir.
func build(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go tool not found: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "zatvord")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command(goBin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// fakeUserEnv points every user directory at a temp dir, without the mode
// switches.
func fakeUserEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	env := cleanEnv()
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_DATA_HOME", "XDG_CONFIG_HOME"} {
		env = append(env, k+"="+filepath.Join(home, strings.ToLower(k)))
	}
	return env
}

func waitFile(t *testing.T, path string, present bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := os.Stat(path)
		if (err == nil) == present {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s present=%v", path, present)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSupervisedChildStopsOnStdinClose(t *testing.T) {
	bin := build(t)
	data := filepath.Join(t.TempDir(), "zatvor")
	cmd := exec.Command(bin, "--supervised", "--data-dir", data)
	cmd.Env = fakeUserEnv(t)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	disc := filepath.Join(data, "run", api.DiscoveryFile)
	waitFile(t, disc, true)
	stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("child exit: %v\n%s", err, errOut.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the child did not stop when its stdin closed")
	}
	if _, err := os.Stat(disc); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("api.json left behind after a clean exit")
	}
	if _, err := os.Stat(filepath.Join(data, "logs", "safe-mode.jsonl")); err != nil {
		t.Fatalf("safe mode keeps its recorder log: %v", err)
	}
}

func TestKilledSupervisorStopsChild(t *testing.T) {
	// The supervisor starts itself with --supervised; when the supervisor
	// is killed the child's stdin closes and it exits cleanly.
	bin := build(t)
	data := filepath.Join(t.TempDir(), "zatvor")
	cmd := exec.Command(bin, "--data-dir", data)
	cmd.Env = fakeUserEnv(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	disc := filepath.Join(data, "run", api.DiscoveryFile)
	waitFile(t, disc, true)
	d, err := api.ReadDiscovery(appdir.Dirs{Run: filepath.Join(data, "run")})
	if err != nil {
		t.Fatal(err)
	}
	if d.PID == cmd.Process.Pid {
		t.Fatal("the API runs in the supervisor, want it in the --supervised child")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waitFile(t, disc, false)
}

// TestSupervisorStopsOnQuit: POST /v1/quit makes the --supervised child exit
// 0 after its normal shutdown; the supervisor does not restart a clean exit,
// so the whole zatvord process exits 0 and leaves no discovery file.
func TestSupervisorStopsOnQuit(t *testing.T) {
	bin := build(t)
	data := filepath.Join(t.TempDir(), "zatvor")
	cmd := exec.Command(bin, "--data-dir", data)
	cmd.Env = fakeUserEnv(t)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	dirs := appdir.Dirs{Run: filepath.Join(data, "run")}
	disc := filepath.Join(dirs.Run, api.DiscoveryFile)
	waitFile(t, disc, true)
	d, err := api.ReadDiscovery(dirs)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := api.ReadToken(dirs)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/quit", d.Port), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("quit = %d, want 202", resp.StatusCode)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("zatvord exit: %v\n%s", err, errOut.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("zatvord did not exit after quit")
	}
	if _, err := os.Stat(disc); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("api.json left behind after quit")
	}
	if strings.Contains(errOut.String(), "crashed") {
		t.Fatalf("the supervisor saw a crash:\n%s", errOut.String())
	}
}

// cleanEnv drops the mode switches so the build default shows.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ZATVOR_SAFE=") || strings.HasPrefix(kv, "ZATVOR_ALLOW_LIVE=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// testLock is a lock of this test only: on Windows the mutex name is per
// user, not per data dir.
func testLock(t *testing.T, dirs appdir.Dirs) string {
	if runtime.GOOS == "windows" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			t.Fatal(err)
		}
		return "ZatvorCmdTest-" + hex.EncodeToString(b[:])
	}
	return instance.Name(dirs)
}

func begin(t *testing.T, dir, target string) {
	t.Helper()
	j, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Begin(journal.Entry{Kind: "sysproxy", Target: target, Prev: []byte(`{}`), Applied: []byte(`{"enabled":true}`)}); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisorJournalIsTheModes(t *testing.T) {
	// R16: the supervisor reverts the journal of its child's mode only.
	dirs, err := appdir.Resolve(filepath.Join(t.TempDir(), "zatvor"))
	if err != nil {
		t.Fatal(err)
	}
	begin(t, filepath.Join(dirs.Journal, "safe"), "ras:safe-entry")
	begin(t, filepath.Join(dirs.Journal, "live"), "ras:live-entry")
	opts := daemon.Options{Dirs: dirs, Mode: safemode.Safe, Env: func(string) string { return "" }}
	rv, already, err := openSupervisorJournal(opts, testLock(t, dirs))
	if err != nil || already {
		t.Fatalf("open: already=%v err=%v", already, err)
	}
	rs := rv.Reverters
	p, err := rv.Journal.Pending()
	if err != nil || len(p) != 1 || p[0].Target != "ras:safe-entry" {
		t.Fatalf("pending = %+v, %v; want only the safe journal's entry", p, err)
	}
	if rs["sysproxy"] == nil || rs["devtools"] == nil {
		t.Fatalf("reverters = %v, want sysproxy and devtools", rs)
	}
}

func TestSupervisorJournalNotOpenedWhileLocked(t *testing.T) {
	// The journal of a running daemon is never opened: Open would drop its
	// torn last line while that daemon may still be appending.
	dirs, err := appdir.Resolve(filepath.Join(t.TempDir(), "zatvor"))
	if err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(dirs.Journal, "safe")
	begin(t, safe, "lan")
	f, err := os.OpenFile(filepath.Join(safe, "journal.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"id":"torn`)
	f.Close()
	before, _ := os.ReadFile(filepath.Join(safe, "journal.jsonl"))

	name := testLock(t, dirs)
	release, held, err := instance.Acquire(name)
	if err != nil || held {
		t.Fatalf("acquire: held=%v err=%v", held, err)
	}
	defer release()
	opts := daemon.Options{Dirs: dirs, Mode: safemode.Safe, Env: func(string) string { return "" }}
	_, already, err := openSupervisorJournal(opts, name)
	if err != nil || !already {
		t.Fatalf("already=%v err=%v, want already", already, err)
	}
	if after, _ := os.ReadFile(filepath.Join(safe, "journal.jsonl")); !bytes.Equal(after, before) {
		t.Fatal("the journal of a running daemon was opened")
	}
}

// TestRevertOnlyRevertsJournal: --revert-only is the supervisor's revert
// (same journal, reverters and cleanup), run once without a daemon. It
// uses the safe mode's recorder, so nothing on this host changes.
func TestRevertOnlyRevertsJournal(t *testing.T) {
	base := filepath.Join(t.TempDir(), "zatvor")
	dirs, err := appdir.Resolve(base)
	if err != nil {
		t.Fatal(err)
	}
	begin(t, filepath.Join(dirs.Journal, "safe"), "ras:safe-entry")
	begin(t, filepath.Join(dirs.Journal, "live"), "ras:live-entry")
	state := filepath.Join(dirs.Run, daemon.StateFileName)
	if err := os.WriteFile(state, []byte("routes to a dead port"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "HOME" || k == "USERPROFILE" {
			return t.TempDir()
		}
		return ""
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"--revert-only", "--safe", "--data-dir", base}, env, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if p := pending(t, filepath.Join(dirs.Journal, "safe")); len(p) != 0 {
		t.Fatalf("safe journal still has %d pending entries", len(p))
	}
	if p := pending(t, filepath.Join(dirs.Journal, "live")); len(p) != 1 {
		t.Fatalf("live journal has %d pending entries, want its 1 (R16: only the mode's journal)", len(p))
	}
	if b, _ := os.ReadFile(state); len(b) != 0 {
		t.Fatalf("dev-tool state file not emptied: %q", b)
	}
	if !strings.Contains(out.String(), "reverted") {
		t.Fatalf("stdout = %q, want a summary", out.String())
	}
}

// TestRevertOnlyLeavesRunningDaemonAlone: while a daemon holds the instance
// lock its journal is not opened or reverted.
func TestRevertOnlyLeavesRunningDaemonAlone(t *testing.T) {
	base := filepath.Join(t.TempDir(), "zatvor")
	dirs, err := appdir.Resolve(base)
	if err != nil {
		t.Fatal(err)
	}
	begin(t, filepath.Join(dirs.Journal, "safe"), "ras:safe-entry")
	release, held, err := instance.Acquire(instance.Name(dirs))
	if err != nil || held {
		t.Fatalf("acquire: held=%v err=%v", held, err)
	}
	defer release()
	var out, errOut bytes.Buffer
	code := run([]string{"--revert-only", "--safe", "--data-dir", base}, func(string) string { return "" }, nil, &out, &errOut)
	if code != 3 || !strings.Contains(errOut.String(), "running") {
		t.Fatalf("exit %d, stderr %q; want 3 and a running-daemon message", code, errOut.String())
	}
	if p := pending(t, filepath.Join(dirs.Journal, "safe")); len(p) != 1 {
		t.Fatalf("a running daemon's journal was reverted (%d pending)", len(p))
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

// A live revert that the live gate refuses opens nothing and says so with
// its own exit code (the uninstaller then falls back to the safe revert).
func TestRevertOnlyLiveRefusedExitCode(t *testing.T) {
	dirs, err := appdir.Resolve(filepath.Join(t.TempDir(), "zatvor"))
	if err != nil {
		t.Fatal(err)
	}
	opts := daemon.Options{Dirs: dirs, Mode: safemode.Live, Env: func(string) string { return "" }}
	var out, errOut bytes.Buffer
	if code := runRevertOnly(opts, &out, &errOut); code != exitLiveRefused {
		t.Fatalf("exit %d (%s), want %d", code, errOut.String(), exitLiveRefused)
	}
}

// procCalls records process control calls; it touches no process.
type procCalls struct {
	calls  []string
	reused map[int]bool
}

func (p *procCalls) do(op string, id sysapi.ProcID) error {
	p.calls = append(p.calls, fmt.Sprintf("%s %d", op, id.PID))
	if p.reused[id.PID] {
		return fmt.Errorf("creation time differs: %w", sysapi.ErrGone)
	}
	return nil
}
func (p *procCalls) Suspend(id sysapi.ProcID) error   { return p.do("suspend", id) }
func (p *procCalls) Resume(id sysapi.ProcID) error    { return p.do("resume", id) }
func (p *procCalls) Terminate(id sysapi.ProcID) error { return p.do("terminate", id) }

// writeFreezes leaves a freeze journal as a crashed daemon would.
func writeFreezes(t *testing.T, path string, pids ...int) {
	t.Helper()
	f, err := freezer.New(&procCalls{}, path)
	if err != nil {
		t.Fatal(err)
	}
	var procs []ptable.Proc
	for _, pid := range pids {
		procs = append(procs, ptable.Proc{ID: sysapi.ProcID{PID: pid, Created: time.Unix(1_800_000_000, int64(pid))}})
	}
	if frozen, _ := f.Freeze("g", procs); len(frozen) != len(pids) {
		t.Fatalf("setup Freeze = %v", frozen)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// I1: the uninstaller's revert closes what a dead daemon left frozen (live
// mode), whatever KeepFrozen says, drops gone/reused entries, never
// resumes, clears the journal and removes the give-up marker. Safe-mode
// entries are records only and are just removed.
func TestRevertOnlySettlesFreezes(t *testing.T) {
	dirs, err := appdir.Resolve(filepath.Join(t.TempDir(), "zatvor"))
	if err != nil {
		t.Fatal(err)
	}
	live, safe := daemon.FreezeJournal(dirs, safemode.Live), daemon.FreezeJournal(dirs, safemode.Safe)
	liveMarker, safeMarker := daemon.GiveUpMarker(dirs, safemode.Live), daemon.GiveUpMarker(dirs, safemode.Safe)
	writeFreezes(t, live, 100, 101)
	writeFreezes(t, safe, 300)
	for _, m := range []string{liveMarker, safeMarker} {
		if err := os.WriteFile(m, []byte(`{"at":"2026-12-03T12:00:00Z","groups":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st := settings.Defaults()
	st.Protection.KeepFrozen = true // irrelevant when Zatvor is removed
	if err := settings.Save(filepath.Join(dirs.Data, daemon.SettingsFile), st); err != nil {
		t.Fatal(err)
	}

	pc := &procCalls{reused: map[int]bool{101: true}}
	closed, err := settleFreezesForRemoval(dirs, safemode.Live, pc)
	if err != nil || closed != 1 {
		t.Fatalf("settle = %d, %v; want 1 closed (101 reused, dropped)", closed, err)
	}
	if got := strings.Join(pc.calls, ", "); got != "terminate 100, terminate 101" {
		t.Fatalf("calls = %s; want terminate only, the safe records never acted on", got)
	}
	for _, p := range []string{live, safe, liveMarker, safeMarker} {
		if exists(p) {
			t.Fatalf("%s still exists", filepath.Base(p))
		}
	}
}

// In safe mode the revert only removes the safe records: the live journal
// and marker (a live install may still own them) stay untouched.
func TestRevertOnlySafeRemovesRecordsOnly(t *testing.T) {
	base := filepath.Join(t.TempDir(), "zatvor")
	dirs, err := appdir.Resolve(base)
	if err != nil {
		t.Fatal(err)
	}
	live, safe := daemon.FreezeJournal(dirs, safemode.Live), daemon.FreezeJournal(dirs, safemode.Safe)
	writeFreezes(t, live, 100)
	writeFreezes(t, safe, 300)
	safeMarker := daemon.GiveUpMarker(dirs, safemode.Safe)
	if err := os.WriteFile(safeMarker, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "HOME" || k == "USERPROFILE" {
			return t.TempDir()
		}
		return ""
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"--revert-only", "--safe", "--data-dir", base}, env, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if exists(safe) || exists(safeMarker) {
		t.Fatal("safe records not removed")
	}
	if es, err := freezer.Load(live); err != nil || len(es) != 1 {
		t.Fatalf("live journal = %+v, %v; want untouched", es, err)
	}
}

// CI-3: on Windows the package's daemons never use the product's mutex name.
func TestDaemonsUseTheTestLockName(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the instance lock is a per-user mutex on Windows only")
	}
	if n := instance.Name(appdir.Layout(t.TempDir())); n == "Zatvor" || !strings.HasPrefix(n, "ZatvorTest-zatvord-tests-") {
		t.Fatalf("lock name %q: the tests would collide with other packages on Local\\Zatvor-<SID>", n)
	}
}
