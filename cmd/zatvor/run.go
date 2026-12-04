package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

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
	// exitNoCommand (127): the command could not be started.
	exitNoCommand = 127
)

// processCreated reads a process's creation time (a seam for tests; the
// daemon's process table only exists on Windows today).
var processCreated = ptable.Created

// runStatusWait is how long run waits for the daemon's answer about its
// child; the answer only reads memory, so this is generous.
const runStatusWait = 5 * time.Second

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
	deadline := time.Now().Add(time.Duration(*wait) * time.Second)
	for {
		var dec protect.RunDecision
		if err := c.callJSON("POST", "/v1/run/check", map[string]string{"group": *group}, &dec); err != nil {
			return unavailable("%v; the command was not started", err)
		}
		if dec.Allowed {
			break
		}
		if !time.Now().Before(deadline) {
			return unavailable("%s; the command was not started", runReason(dec))
		}
		time.Sleep(500 * time.Millisecond)
	}

	self, err := processCreated(os.Getpid())
	if err != nil {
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
	if err := resumeChild(cmd, id); err != nil {
		killChild(cmd, id)
		_ = cmd.Wait()
		return unavailable("cannot let the command start: %v; it was stopped", err)
	}
	stop := handleInterrupts(cmd)
	werr := cmd.Wait()
	stop()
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

	// Did the daemon close it in freeze? It sets the flag before it ends
	// the process, so one read after the exit is enough.
	sc, err := connect(dirs, runStatusWait)
	if err == nil {
		var st protect.RunStatus
		if err = sc.getJSON("GET", "/v1/run/"+reg.ID, &st); err == nil && st.Closed {
			fmt.Fprintln(stderr, "zatvor run: the daemon closed the command: its traffic did not leave through an allowed address")
			return exitClosedInFreeze
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "zatvor run: could not ask the daemon whether it closed the command: %v\n", err)
	}
	return code
}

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
