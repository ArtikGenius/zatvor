// Command zatvor-helper is Zatvor's privileged Windows service
// (ZatvorHelper, LocalSystem). It serves the pipe API of
// internal/helper/proto on \\.\pipe\zatvor-helper to zatvord.exe and
// zatvor.exe from its own directory only, and owns the WFP per-app blocks.
//
//	zatvor-helper            run as the service (svc.Run); on stop the
//	                         blocks stay: they are state, not process
//	zatvor-helper --cleanup  remove every WFP object of our provider,
//	                         state.json and the volatile boot key
//	                         (the uninstaller runs it)
//	zatvor-helper --console  run in the foreground, for system tests only:
//	                         refused unless ZATVOR_HELPER_CONSOLE_TEST=1 and
//	                         the process is elevated; --pipe, --trust-dir and
//	                         --state-dir are allowed only here
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

// version is set at link time for releases: -ldflags "-X main.version=<v>".
var version = "0.0.0-dev"

// serviceName is the Windows service name the MSI installs.
const serviceName = "ZatvorHelper"

// consoleEnv must be "1" for --console.
const consoleEnv = "ZATVOR_HELPER_CONSOLE_TEST"

func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }

type options struct {
	cleanup, console         bool
	pipe, trustDir, stateDir string
}

func parseArgs(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("zatvor-helper", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&o.cleanup, "cleanup", false, "remove every WFP object of Zatvor's provider and state.json, then exit")
	fs.BoolVar(&o.console, "console", false, "run in the foreground (system tests only; needs "+consoleEnv+"=1 and elevation)")
	fs.StringVar(&o.pipe, "pipe", "", `console only: pipe name instead of \\.\pipe\zatvor-helper`)
	fs.StringVar(&o.trustDir, "trust-dir", "", "console only: directory of the trusted zatvord.exe/zatvor.exe instead of the helper's own")
	fs.StringVar(&o.stateDir, "state-dir", "", `console only: state directory instead of %ProgramData%\Zatvor\helper`)
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	switch {
	case fs.NArg() > 0:
		return options{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case o.cleanup && o.console:
		return options{}, errors.New("--cleanup and --console exclude each other")
	case !o.console && (o.pipe != "" || o.trustDir != "" || o.stateDir != ""):
		return options{}, errors.New("--pipe, --trust-dir and --state-dir are allowed only with --console")
	}
	if o.pipe != "" {
		const prefix = `\\.\pipe\`
		name := strings.TrimPrefix(o.pipe, prefix)
		if !strings.HasPrefix(o.pipe, prefix) || name == "" || strings.ContainsAny(name, `\/`) {
			return options{}, fmt.Errorf(`--pipe must be \\.\pipe\<name>`)
		}
	}
	for _, d := range []string{o.trustDir, o.stateDir} {
		if d != "" && !isWinAbs(d) {
			return options{}, fmt.Errorf("%q is not an absolute path", d)
		}
	}
	return o, nil
}

// isWinAbs is filepath.IsAbs for Windows, on any OS (for tests).
func isWinAbs(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') || filepath.IsAbs(p)
}

// consoleAllowed gates --console: system tests on an elevated runner only.
func consoleAllowed(env func(string) string, elevated bool) error {
	if env(consoleEnv) != "1" {
		return fmt.Errorf("--console is for system tests only: set %s=1", consoleEnv)
	}
	if !elevated {
		return errors.New("--console needs an elevated process")
	}
	return nil
}

func run(args []string, env func(string) string, stdout, stderr io.Writer) int {
	o, err := parseArgs(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "zatvor-helper: %v\n", err)
		}
		return 2
	}
	switch {
	case o.cleanup:
		return runCleanup(stdout, stderr)
	case o.console:
		if err := consoleAllowed(env, elevated()); err != nil {
			fmt.Fprintf(stderr, "zatvor-helper: %v\n", err)
			return 2
		}
		return runConsole(o, stdout, stderr)
	default:
		return runService(stderr)
	}
}

// netBackend is the network side of the helper: WFP blocks and TCP
// connection reset. Task 4 (internal/helper/wfp, internal/helper/connreset)
// provides the real one.
type netBackend interface {
	// Apply makes our provider's filters exactly rs, in one transaction.
	Apply(rs []rules.Rule) error
	// Reset resets the TCP connections of pids.
	Reset(pids []int) error
	// Cleanup deletes every filter of our provider, then the sublayer and
	// the provider.
	Cleanup() error
}

// errNotImplemented is what the helper answers until Task 4 lands.
var errNotImplemented = errors.New("WFP backend not implemented yet (stage 3a Task 4)")

// notImplementedBackend refuses everything, so status shows wfp "error"
// and zatvord falls back to freezing.
//
// TODO(stage 3a Task 4): replace with the WFP backend (newNetBackend).
type notImplementedBackend struct{}

func (notImplementedBackend) Apply([]rules.Rule) error { return errNotImplemented }
func (notImplementedBackend) Reset([]int) error        { return errNotImplemented }
func (notImplementedBackend) Cleanup() error           { return errNotImplemented }

// newNetBackend returns the backend the helper uses.
//
// TODO(stage 3a Task 4): return the WFP/connreset backend.
var newNetBackend = func() (netBackend, error) { return notImplementedBackend{}, nil }
