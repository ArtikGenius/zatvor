package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ArtikGenius/zatvor/internal/appdir"
	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Exit codes of run.
const (
	// exitUnavailable (69, EX_UNAVAILABLE): the command was not started
	// because it cannot be protected (D8): no daemon, not allowed, or the
	// registration failed.
	exitUnavailable = 69
	// exitClosedInFreeze (75): the daemon closed the command in freeze
	// (the exit address was not allowed and protection closed it).
	exitClosedInFreeze = 75
	// exitInterrupted (130): Ctrl+C before the command started.
	exitInterrupted = 130
	// exitNoCommand (127): the command could not be started.
	exitNoCommand = 127
)

// processCreated reads a process's creation time (a seam for tests; the
// daemon's process table only exists on Windows today).
var processCreated = ptable.Created

// childControl suspends, resumes and ends the command this CLI started, on
// its verified handle. A seam so tests wrap it with a guard.
var childControl sysapi.ProcessControl = freeze.Control{}

// runStatusWait is how long run waits for the daemon's answer about its
// child; the answer only reads memory, so this is generous.
const runStatusWait = 5 * time.Second

// statusRetry is how long run keeps asking when the daemon does not answer.
var statusRetry = 30 * time.Second

// cmdRun is "zatvor run [--group NAME] [--wait SECONDS] -- COMMAND [ARGS...]":
// the command runs as an ad-hoc protected group of the daemon.
//
// Order (T11-1, no unprotected window): ask whether it may run, start the
// command suspended (Windows: CREATE_SUSPENDED), register its PID and
// creation time with the daemon, and only then resume it. If registering
// fails the suspended child is terminated through its own handle and run
// exits 69. On other systems the command starts normally and is registered
// at once; the window between the two is small and stays until stage 4.
//
// Ctrl+C: on Windows the child shares the console and gets the interrupt
// itself, so run only has to survive it and wait (it swallows the event);
// elsewhere the signal is forwarded to the child.
func cmdRun(args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	var argv []string
	for i, a := range args {
		if a == "--" {
			args, argv = args[:i], args[i+1:]
			break
		}
	}
	var group *string
	var wait *int
	dirs, rest, err := commonFlagsArgs("run", args, env, stderr, func(fs *flag.FlagSet) {
		group = fs.String("group", "", "run with the rule of this protection group (id or name); without it: only through the Zatvor tunnel")
		wait = fs.Int("wait", 0, "wait up to this many seconds for the command to become allowed")
	})
	if err != nil {
		return failCode(err, stderr, exitUnknown)
	}
	if len(rest) > 0 || len(argv) == 0 || *wait < 0 {
		fmt.Fprintln(stderr, "usage: zatvor run [--group NAME] [--wait SECONDS] -- COMMAND [ARGS...]")
		return exitUnknown
	}
	unavailable := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "zatvor run: "+format+"\n", a...)
		return exitUnavailable
	}
	c, err := connect(dirs, shortTimeout)
	if err != nil {
		return unavailable("%v; the command was not started", err)
	}
	// Interrupts are caught from here on: before the command is resumed one
	// ends the run (and the suspended child), after that it reaches the child.
	ic := watchInterrupts()
	defer ic.stop()
	deadline := time.Now().Add(time.Duration(*wait) * time.Second)
	for {
		var dec protect.RunDecision
		if err := c.callJSON("POST", "/v1/run/check", map[string]string{"group": *group}, &dec); err != nil {
			return unavailable("%v; the command was not started", err)
		}
		if dec.Allowed {
			break
		}
		// A bad address or an unknown group does not get better by waiting;
		// an unverified one, a tunnel still coming up or a pause may.
		if final := dec.Reason == "exit_not_allowed" || dec.Reason == "no_group"; final || !time.Now().Before(deadline) {
			hint := ""
			if dec.Pending && *wait == 0 {
				hint = " (try --wait 10)"
			}
			return unavailable("%s; the command was not started%s", runReason(dec), hint)
		}
		select {
		case <-ic.hit:
			return exitInterrupted
		case <-time.After(500 * time.Millisecond):
		}
	}

	self, err := processCreated(os.Getpid())
	if err != nil {
		if errors.Is(err, ptable.ErrUnsupported) {
			return unavailable("zatvor run is not supported on this OS yet")
		}
		return unavailable("cannot read this process's creation time: %v", err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if f, ok := stdin.(*os.File); ok {
		cmd.Stdin = f
	}
	cmd.SysProcAttr = childAttr()
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "zatvor run: cannot start %q: %v\n", argv[0], err)
		return exitNoCommand
	}
	ic.cmd.Store(cmd)
	// The child's handle stays open in cmd.Process until Wait, so its PID
	// cannot be reused and its creation time is the child's own.
	created, err := processCreated(cmd.Process.Pid)
	id := sysapi.ProcID{PID: cmd.Process.Pid, Created: created}
	var reg struct {
		ID    string `json:"id"`
		Group string `json:"group"`
	}
	if err == nil {
		err = c.callJSON("POST", "/v1/run", map[string]any{
			"group": *group, "command": argv[0], "pid": id.PID, "created": created,
			"cli": map[string]any{"pid": os.Getpid(), "created": self},
		}, &reg)
	}
	if err != nil {
		killChild(cmd, id)
		_ = cmd.Wait()
		return unavailable("the command could not be put under protection: %v; it was stopped", err)
	}
	select {
	case <-ic.hit: // interrupted before the command ever ran
		killChild(cmd, id)
		_ = cmd.Wait()
		fmt.Fprintln(stderr, "zatvor run: interrupted before the command started; it was stopped")
		return exitInterrupted
	default:
	}
	if err := resumeChild(cmd, id); err != nil {
		killChild(cmd, id)
		_ = cmd.Wait()
		return unavailable("cannot let the command start: %v; it was stopped", err)
	}
	werr := cmd.Wait()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(werr, &ee):
		if code = ee.ExitCode(); code < 0 {
			code = 1 // ended by a signal
		}
	case werr != nil:
		code = 1
	}

	// A Ctrl+C that came before this point was the command's (it may have
	// handled it and gone on): it must not end the wait below.
	select {
	case <-ic.hit:
	default:
	}

	// The command may have left processes behind (a launcher, a program that
	// starts itself again): the daemon holds them in the group, so wait for
	// them too (T11-6). Ctrl+C now ends the wait. A failed read (the daemon
	// restarting) is tried again for statusRetry; the run is restored by the
	// daemon, so giving up early would leave the processes to chance (T11-10).
	st, err := runStatusOf(dirs, reg.ID)
	told := false
	failingSince := time.Time{}
	for !(err == nil && st.Done) {
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
				break // the daemon does not know the run (any more)
			}
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			if time.Since(failingSince) > statusRetry {
				break
			}
		} else {
			failingSince = time.Time{}
			if !told {
				fmt.Fprintln(stderr, "zatvor run: ждём дочерние процессы…")
				told = true
			}
		}
		interrupted := false
		select {
		case <-ic.hit:
			interrupted = true
		case <-time.After(500 * time.Millisecond):
		}
		if interrupted {
			err = errWaitEnded
			break
		}
		st, err = runStatusOf(dirs, reg.ID)
	}
	// Did the daemon close any of them in freeze? It sets the flag before it
	// ends a process, so the status read after the exit is enough.
	if err != nil && !errors.Is(err, errWaitEnded) {
		var ae *apiError
		if !(errors.As(err, &ae) && ae.Status == http.StatusNotFound) {
			fmt.Fprintf(stderr, "zatvor run: could not ask the daemon whether it closed the command: %v\n", err)
		}
	}
	if err == nil || errors.Is(err, errWaitEnded) {
		if err != nil {
			st, err = runStatusOf(dirs, reg.ID)
		}
		if err == nil && st.Closed {
			fmt.Fprintln(stderr, "zatvor run: the daemon closed the command: its traffic did not leave through an allowed address")
			return exitClosedInFreeze
		}
	}
	return code
}

// errWaitEnded: the user interrupted the wait for the child processes.
var errWaitEnded = errors.New("wait ended")

// runStatusOf asks the daemon about a run.
func runStatusOf(dirs appdir.Dirs, id string) (protect.RunStatus, error) {
	var st protect.RunStatus
	c, err := connect(dirs, runStatusWait)
	if err != nil {
		return st, err
	}
	err = c.getJSON("GET", "/v1/run/"+id, &st)
	return st, err
}

// interrupts catches Ctrl+C (and termination) for the whole run, from before
// the command starts. hit says one arrived; after Start the signal also goes
// to the child where the OS does not do that itself (forwardSignal).
type interrupts struct {
	sig  chan os.Signal
	hit  chan struct{}
	cmd  atomic.Pointer[exec.Cmd]
	done chan struct{}
}

func watchInterrupts() *interrupts {
	ic := &interrupts{sig: make(chan os.Signal, 4), hit: make(chan struct{}, 1), done: make(chan struct{})}
	signal.Notify(ic.sig, interruptSignals...)
	go func() {
		for {
			select {
			case s := <-ic.sig:
				select {
				case ic.hit <- struct{}{}:
				default:
				}
				if c := ic.cmd.Load(); c != nil {
					forwardSignal(c, s)
				}
			case <-ic.done:
				return
			}
		}
	}()
	return ic
}

func (ic *interrupts) stop() { signal.Stop(ic.sig); close(ic.done) }

// runReason is the one-line reason a command is not allowed.
func runReason(d protect.RunDecision) string {
	switch {
	case d.Message != "":
		return d.Message
	case d.Reason != "":
		return strings.ReplaceAll(d.Reason, "_", " ")
	}
	return "it cannot be protected right now"
}
