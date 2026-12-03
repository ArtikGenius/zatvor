package main

import (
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
)

// quitWait is how long uninstall-cleanup waits for a stopping daemon to
// remove its discovery file. A variable for tests.
var quitWait = 30 * time.Second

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

// cmdUninstallCleanup is run by the MSI before it removes the files, as
// the installing user. A running daemon is asked to quit (it disconnects,
// restores the system proxy and removes api.json on its way out); with no
// daemon, "zatvord --revert-only" reverts what a crashed one left in the
// journal. Other users' journals are not reached (stage 3).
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
			stdout, stderr = io.MultiWriter(stdout, f), io.MultiWriter(stderr, f)
		}
	}
	c, err := connect(dirs, shortTimeout)
	switch {
	case errors.Is(err, errNotRunning):
		return revertOnly(dirs, stdout, stderr)
	case err != nil:
		return failCode(err, stderr, exitError)
	}
	if _, _, err := c.do("POST", "/v1/quit"); errors.Is(err, errNotRunning) {
		return revertOnly(dirs, stdout, stderr)
	} else if err != nil {
		return failCode(err, stderr, exitError)
	}
	deadline := time.Now().Add(quitWait)
	for {
		if _, err := os.Stat(filepath.Join(dirs.Run, api.DiscoveryFile)); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(stdout, "the daemon stopped")
			return exitOK
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "zatvor: the daemon did not stop within %s\n", quitWait)
			return exitError
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// revertOnly runs the daemon's own one-shot revert.
func revertOnly(dirs appdir.Dirs, stdout, stderr io.Writer) int {
	exe, err := zatvordPath()
	if err != nil {
		fmt.Fprintf(stderr, "zatvor: %v\n", err)
		return exitError
	}
	cmd := exec.Command(exe, "--revert-only", "--data-dir", dirs.Data)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(stderr, "zatvor: zatvord --revert-only: %v\n", err)
		return exitError
	}
	return exitOK
}
