// Command zatvord is the Zatvor daemon.
//
// Without --supervised it is the supervisor: it starts itself again with
// --supervised and restarts that child after crashes (backoff 1..16 s);
// when the child crashes 5 times within 2 minutes it reverts the change
// journal so the user's system proxy comes back (spec §8). The child runs
// the daemon until its stdin closes, which is how the supervisor stops it
// (and why a killed supervisor takes its child down cleanly).
//
// Dev builds are safe by default; live mode needs --live (or ZATVOR_SAFE=0)
// together with ZATVOR_ALLOW_LIVE=1, and Windows. Release builds set the
// default at link time: live (MSI, macOS CLI), safe-only (portable zip)
// (ADR 0004). The MSI build is also linked as a live build
// (safemode.LiveBuild, D8): it passes the live gate without
// ZATVOR_ALLOW_LIVE, which only CI and dev builds use. The child gets the
// mode the parent resolved as --safe/--live.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/daemon"
	"github.com/ArtikGenius/zatvor/internal/instance"
	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/rotlog"
	"github.com/ArtikGenius/zatvor/internal/safemode"
	"github.com/ArtikGenius/zatvor/internal/supervisor"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// version is set at link time for releases:
// -ldflags "-X main.version=<v>".
var version = "0.0.0-dev"

func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zatvord", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.Bool("safe", false, "safe mode: change nothing on the system (the default)")
	fs.Bool("live", false, "live mode: change the system; dev builds also need ZATVOR_ALLOW_LIVE=1; Windows only")
	printMode := fs.Bool("print-mode", false, "print the resolved mode and its source, then exit")
	revertOnly := fs.Bool("revert-only", false, "revert the change journal and the dev-tool state of this mode once, then exit (used by the uninstaller); refuses while a daemon runs")
	supervised := fs.Bool("supervised", false, "run the daemon itself (the supervisor's child) until stdin closes")
	dataDir := fs.String("data-dir", "", "the data directory (default: the per-user directory of this OS)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "zatvord: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	// The ADR 0004 gate, the same for --print-mode and the run.
	mode, src := safemode.Resolve(args, env)
	switch {
	case *showVersion:
		fmt.Fprintln(stdout, version)
		return 0
	case *printMode:
		fmt.Fprintf(stdout, "%s (%s)\n", mode, src)
		if src.Fatal() {
			return 2
		}
		return 0
	}
	if src.Fatal() {
		fmt.Fprintf(stderr, "zatvord: %s\n", src.Message())
		return 2
	}
	if src == safemode.SourceLiveRefused {
		fmt.Fprintln(stderr, "zatvord: live mode refused (ZATVOR_ALLOW_LIVE=1 is not set); running in safe mode")
	}
	if mode == safemode.Live && runtime.GOOS != "windows" {
		fmt.Fprintln(stderr, "zatvord: live mode exists on Windows only")
		return 2
	}

	base := *dataDir
	if base != "" {
		if err := appdir.ValidateDataDir(base, appdir.Home(env)); err != nil {
			fmt.Fprintf(stderr, "zatvord: --data-dir: %v\n", err)
			return 2
		}
	} else {
		var err error
		if base, err = appdir.Default(env); err != nil {
			fmt.Fprintf(stderr, "zatvord: %v\n", err)
			return 1
		}
	}
	dirs, err := appdir.Resolve(base)
	if err != nil {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return 1
	}
	logw := teeLog{rotlog.New(filepath.Join(dirs.Logs, daemon.LogFile), rotlog.Max), stderr}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return 1
	}
	exeDir := filepath.Dir(exe)
	xray := "xray"
	if runtime.GOOS == "windows" {
		xray += ".exe"
	}
	opts := daemon.Options{
		Dirs:       dirs,
		Mode:       mode,
		LiveBuild:  safemode.LiveBuild(),
		XrayPath:   filepath.Join(exeDir, xray),
		BundledGeo: filepath.Join(exeDir, "geo"),
		Version:    version,
		Env:        env,
		Log:        logw,
	}

	if *revertOnly {
		return runRevertOnly(opts, stdout, stderr)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *supervised {
		return runChild(ctx, opts, stdin, stderr)
	}
	return runSupervisor(ctx, opts, exe, stdout, stderr)
}

// modeArg is the flag that gives the child the mode this process resolved.
func modeArg(m safemode.Mode) string {
	if m == safemode.Live {
		return "--live"
	}
	return "--safe"
}

func childArgs(dirs appdir.Dirs, mode string) []string {
	return []string{"--supervised", "--data-dir", dirs.Data, mode}
}

// openSupervisorJournal opens the journal of opts.Mode (R16) and its
// reverters while holding the instance lock name, so journal.Open (which
// drops a torn last line) never runs while another daemon owns that
// journal. already is true, with nothing opened, when another instance
// holds the lock. The lock is released before returning: the child takes
// it.
func openSupervisorJournal(opts daemon.Options, name string) (*daemon.RevertSet, bool, error) {
	release, already, err := instance.Acquire(name)
	if err != nil {
		return nil, false, err
	}
	if already {
		return nil, true, nil
	}
	defer release()
	rv, err := daemon.Reverters(opts)
	if err != nil {
		return nil, false, err
	}
	return rv, false, nil
}

// exitDaemonRunning is the exit code of --revert-only when a daemon holds
// the instance lock (the uninstaller waits and tries again); 1 is a revert
// that failed.
const exitDaemonRunning = 3

// exitLiveRefused: the mode is live and the live gate refused it, so
// nothing was opened or reverted.
const exitLiveRefused = 4

// runRevertOnly is the supervisor's revert (the journal of opts.Mode, its
// reverters, then the dev-tool cleanup) run once, for the uninstaller when
// no daemon runs. It takes the instance lock like the supervisor and
// refuses, changing nothing, while another daemon holds it.
func runRevertOnly(opts daemon.Options, stdout, stderr io.Writer) int {
	name := instance.Name(opts.Dirs)
	rv, already, err := openSupervisorJournal(opts, name)
	if errors.Is(err, daemon.ErrLiveRefused) {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return exitLiveRefused
	}
	if err != nil {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return 1
	}
	if already {
		fmt.Fprintln(stderr, "zatvord: a daemon is running; not reverting its journal")
		return exitDaemonRunning
	}
	release, held, err := instance.Acquire(name)
	if err != nil || held {
		fmt.Fprintln(stderr, "zatvord: a daemon is running; not reverting its journal")
		return exitDaemonRunning
	}
	defer release()
	// Zatvor is being removed: no later start will adopt frozen apps, so
	// they are closed now (one a polite close asked is resumed instead),
	// before the change journal is reverted.
	closed, ferr := settleFreezesForRemoval(opts.Dirs, opts.Mode, rv.Procs)
	if ferr != nil {
		fmt.Fprintf(stderr, "zatvord: frozen apps: %v\n", ferr)
	}
	var restored, skipped, failed int
	for _, r := range rv.Journal.RevertAll(rv.Reverters) {
		switch r.Outcome {
		case journal.Restored:
			restored++
		case journal.SkippedChangedByOther:
			skipped++
		default:
			failed++
		}
	}
	if err := rv.Cleanup(); err != nil {
		fmt.Fprintln(stderr, "zatvord: the dev-tool cleanup after the revert failed")
		failed++
	}
	fmt.Fprintf(stdout, "reverted: %d restored, %d left (changed by other), %d failed; frozen apps closed: %d\n", restored, skipped, failed, closed)
	if failed > 0 {
		return 1
	}
	return 0
}

// settleFreezesForRemoval settles the freeze journals for the uninstaller,
// under the instance lock the caller holds. Live (freezer.CloseAll): every
// verified entry of the live journal is terminated while frozen (never
// resumed first), whatever KeepFrozen says, except an entry marked pending
// (a polite close asked it to close, D6): that one is never terminated but
// resumed, since nothing would resume it once the journal is gone; gone or
// reused entries are dropped; the journal and the live give-up marker are
// removed. In either mode the safe journal and
// marker, records only, are just removed. In safe mode the live files are
// left alone: a live install may still own them. A close that fails is
// reported but does not fail the revert: the journal is cleared anyway,
// since nothing would ever adopt it. A live journal that cannot be read is
// reported and left in place: there is nothing verified to act on.
func settleFreezesForRemoval(dirs appdir.Dirs, mode safemode.Mode, pc sysapi.ProcessControl) (closed int, err error) {
	var errs []error
	remove := []string{daemon.FreezeJournal(dirs, safemode.Safe), daemon.GiveUpMarker(dirs, safemode.Safe)}
	if mode == safemode.Live {
		n, err := freezer.CloseAll(pc, daemon.FreezeJournal(dirs, safemode.Live))
		closed = n
		if err != nil {
			errs = append(errs, err)
		}
		remove = append(remove, daemon.GiveUpMarker(dirs, safemode.Live))
	}
	for _, p := range remove {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return closed, errors.Join(errs...)
}

// runChild runs the daemon until a signal or until stdin closes.
func runChild(ctx context.Context, opts daemon.Options, stdin io.Reader, stderr io.Writer) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if stdin != nil {
		go func() {
			_, _ = io.Copy(io.Discard, stdin)
			cancel()
		}()
	}
	// The supervisor is one of our own processes (K1).
	opts.SupervisorPID = os.Getppid()
	if err := daemon.Run(ctx, opts); err != nil {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return 1
	}
	return 0
}

// runSupervisor starts the daemon as its own --supervised child. A second
// launch while a daemon runs only forwards to it.
func runSupervisor(ctx context.Context, opts daemon.Options, exe string, stdout, stderr io.Writer) int {
	name := instance.Name(opts.Dirs)
	rv, already, err := openSupervisorJournal(opts, name)
	if err != nil {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return 1
	}
	if already {
		if err := daemon.Forward(ctx, opts.Dirs); err != nil {
			fmt.Fprintf(stderr, "zatvord: %v\n", err)
			return 1
		}
		return 0
	}
	args := childArgs(opts.Dirs, modeArg(opts.Mode))
	child := func() *exec.Cmd {
		cmd := exec.Command(exe, args...)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return cmd
	}
	// Dated like the daemon's own lines (internal/daemon), in the same log.
	logf := log.New(opts.Log, "zatvord: ", log.LstdFlags|log.Lmsgprefix).Printf
	lock := func() (func(), bool) {
		rel, held, err := instance.Acquire(name)
		if err != nil || held {
			return func() {}, false
		}
		return rel, true
	}
	// A give-up (*supervisor.GaveUpError) has already settled the frozen
	// apps (terminated while frozen, or kept frozen with the marker; one a
	// polite close asked, marked pending, is never terminated), reverted
	// the journal and emptied the dev-tool state file. It does not talk to
	// the helper: the network cuts it holds stay in place (D4).
	freezes := supervisor.Freezes{Journal: rv.FreezeJournal, Marker: rv.GiveUpMarker,
		Control: rv.Procs, KeepFrozen: rv.KeepFrozen}
	if err := supervisor.Run(ctx, child, rv.Journal, rv.Reverters, nil, supervisor.WithRevertLock(lock),
		supervisor.WithLogf(logf), supervisor.WithAfterRevert(rv.Cleanup), supervisor.WithFreezes(freezes)); err != nil {
		fmt.Fprintf(stderr, "zatvord: %v\n", err)
		return 1
	}
	return 0
}
