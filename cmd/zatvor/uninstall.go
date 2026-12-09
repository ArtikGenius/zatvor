package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/proc/politeclose"
)

// quitWait is how long uninstall-cleanup waits for a stopping daemon to
// remove its discovery file: longer than a polite close on quit may wait
// (politeclose.Grace, D6), plus a margin for the rest of the shutdown. A
// variable for tests.
var quitWait = politeclose.Grace + 10*time.Second

func zatvordName() string {
	if runtime.GOOS == "windows" {
		return "zatvord.exe"
	}
	return "zatvord"
}

// zatvordPath is the daemon next to this executable. A variable for tests.
var zatvordPath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), zatvordName()), nil
}

// uninstallMarker is the file in the run directory that tells a running
// zatvor-ui to exit once its daemon is gone, and that the UI removes as its
// acknowledgement. The UI is closed through the product this way, never by
// looking for its process. Rust: ui/src-tauri/src/daemon.rs.
const uninstallMarker = "uninstalling"

// uiWait is how long uninstall-cleanup waits for a UI to acknowledge the
// marker; with no UI running it is the whole cost. A variable for tests.
var uiWait = 12 * time.Second

// revertWait is how long a daemon that is still exiting may hold the
// instance lock before --revert-only gives up. A variable for tests.
var revertWait = 15 * time.Second

// exitDaemonRunning is zatvord --revert-only's "a daemon holds the lock".
const exitDaemonRunning = 3

// cmdUninstallCleanup is run by the MSI before it removes the files (and
// before the installer checks for files in use), as the installing user:
//
//  1. a UI marker is written, so a running zatvor-ui exits when the daemon
//     is gone;
//  2. a running daemon is asked to quit (it disconnects, restores the system
//     proxy and removes api.json on its way out) and waited for, quitWait
//     (40 s) at most;
//  3. always, "zatvord --revert-only" next to this executable reverts what
//     is still in the journal (a no-op when nothing is); it is retried while
//     the daemon is still leaving, and it refuses while one runs;
//  4. a UI that was running is waited for (it removes the marker).
//
// The helper service is not this command's business: the MSI stops it
// (ServiceControl) and runs "zatvor-helper.exe --cleanup" after this
// action, so the daemon's blocks are lifted by the removal of the service.
//
// Exit 0: nothing running and nothing left to restore. Exit 1: the daemon
// did not stop or the revert failed. The installer then fails the uninstall
// and Zatvor stays installed, so the user can run "zatvord --revert-only"
// from the install directory and uninstall again. Other users' journals are
// not reached (stage 3).
func cmdUninstallCleanup(args []string, env func(string) string, stdout, stderr io.Writer) int {
	var logPath *string
	dirs, err := commonFlags("uninstall-cleanup", args, env, stderr, func(fs *flag.FlagSet) {
		logPath = fs.String("log", "", "also write the output to this file (the installer has no console)")
	})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	if *logPath != "" {
		if f, err := os.Create(*logPath); err == nil {
			defer f.Close()
			stdout, stderr = io.MultiWriter(f, lenient{stdout}), io.MultiWriter(f, lenient{stderr})
		} else {
			fmt.Fprintf(stderr, "zatvor: cannot write the log %s: %v\n", *logPath, err)
		}
	}
	marker := filepath.Join(dirs.Run, uninstallMarker)
	haveRun := false
	if st, err := os.Stat(dirs.Run); err == nil && st.IsDir() {
		haveRun = os.WriteFile(marker, nil, 0o600) == nil
	}
	failed := false
	if c, err := connect(dirs, shortTimeout); err == nil {
		if _, _, err := c.do("POST", "/v1/quit"); err != nil && !errors.Is(err, errNotRunning) {
			fmt.Fprintf(stderr, "zatvor: asking the daemon to quit: %v\n", err)
			failed = true
		} else if err == nil && !waitGone(filepath.Join(dirs.Run, api.DiscoveryFile), quitWait) {
			fmt.Fprintf(stderr, "zatvor: the daemon did not stop within %s\n", quitWait)
			failed = true
		} else if err == nil {
			fmt.Fprintln(stdout, "the daemon stopped")
		}
	} else if !errors.Is(err, errNotRunning) {
		fmt.Fprintf(stderr, "zatvor: %v\n", err)
		failed = true
	}
	if code := revertOnly(dirs, stdout, stderr); code != exitOK {
		fmt.Fprintf(stderr, "zatvor: the system proxy and dev-tool settings could not be restored; run \"zatvord.exe --revert-only --live\" from the install directory as the same user (a portable or dev build: \"zatvord.exe --revert-only --safe\"), then uninstall again\n")
		failed = true
	}
	if failed {
		if haveRun {
			os.Remove(marker) // the UI stays; this uninstall is not going on
		}
		return exitError
	}
	if haveRun && !waitGone(marker, uiWait) {
		os.Remove(marker) // no UI was running
	}
	return exitOK
}

// waitGone waits until path does not exist, at most d.
func waitGone(path string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lenient hides write errors: the installer gives its custom actions no
// usable console, and a failing writer must neither stop the log copy nor
// block the child that writes into the pipe behind it.
type lenient struct{ w io.Writer }

func (l lenient) Write(p []byte) (int, error) { _, _ = l.w.Write(p); return len(p), nil }

// exitLiveRefused is zatvord --revert-only's "the live gate refused live".
const exitLiveRefused = 4

// revertOnly runs the daemon's own one-shot revert and returns its exit
// code (exitOK when it reverted or had nothing to revert). It asks for live
// with --live, which beats ZATVOR_SAFE in the user's environment, so the
// live journal is reverted whatever that variable says. While a daemon that
// was asked to quit still holds the instance lock it tries again. The MSI
// build is a live build (safemode.LiveBuild, D8) and passes the live gate
// by itself. If the gate refuses live anyway (a dev build run without
// ZATVOR_ALLOW_LIVE, see ADR 0006), live never ran, so no live journal can
// be pending: the revert runs again with --safe, for the safe journal, and
// its result counts. The flag is needed: in a build whose default is live,
// no flag means live, which the gate would refuse again.
func revertOnly(dirs appdir.Dirs, stdout, stderr io.Writer) int {
	code := revertOnlyRun(dirs, stdout, stderr, true)
	if code == exitLiveRefused {
		fmt.Fprintln(stdout, "live mode is not allowed in this build: reverting the safe journal only")
		code = revertOnlyRun(dirs, stdout, stderr, false)
	}
	return code
}

func revertOnlyRun(dirs appdir.Dirs, stdout, stderr io.Writer, live bool) int {
	exe, err := zatvordPath()
	if err != nil {
		fmt.Fprintf(stderr, "zatvor: %v\n", err)
		return exitError
	}
	args := []string{"--revert-only"}
	if live {
		args = append(args, "--live")
	} else {
		args = append(args, "--safe")
	}
	args = append(args, "--data-dir", dirs.Data)
	deadline := time.Now().Add(revertWait)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		err := cmd.Run()
		cancel()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return exitOK
		case errors.As(err, &ee) && ee.ExitCode() == exitDaemonRunning && time.Now().Before(deadline):
			time.Sleep(250 * time.Millisecond)
		case errors.As(err, &ee):
			return ee.ExitCode()
		default:
			fmt.Fprintf(stderr, "zatvor: zatvord --revert-only: %v\n", err)
			return exitError
		}
	}
}
