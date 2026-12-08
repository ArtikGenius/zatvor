//go:build windows

package ptable

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// TestSnapshotSelf only reads: the snapshot must contain this test process
// with its own image path and command line.
func TestSnapshotSelf(t *testing.T) {
	procs, err := New().Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := windows.UTF16PtrToString(windows.GetCommandLine())
	for _, p := range procs {
		if p.ID.PID != os.Getpid() {
			continue
		}
		if p.ID.Created.IsZero() {
			t.Error("own creation time missing")
		}
		if !strings.EqualFold(filepath.Clean(p.Image), filepath.Clean(exe)) {
			t.Errorf("image %q, want %q", p.Image, exe)
		}
		if p.Cmdline != want {
			t.Errorf("cmdline %q, want %q", p.Cmdline, want)
		}
		if p.PPID != os.Getppid() {
			t.Errorf("ppid %d, want %d", p.PPID, os.Getppid())
		}
		return
	}
	t.Fatal("test process not in snapshot")
}

// Final review (Task 4 minor): a detail whose image or command line could
// not be read while the handle opened is not cached, so the next snapshot
// reads it again instead of keeping the process unmatchable for its life.
func TestFailedReadNotCached(t *testing.T) {
	origImage, origCmd := readImage, readCmdline
	t.Cleanup(func() { readImage, readCmdline = origImage, origCmd })
	self := uint32(os.Getpid())
	failImage, failCmd := true, true
	readImage = func(h windows.Handle) (string, bool) {
		if pid, _ := windows.GetProcessId(h); pid == self && failImage {
			failImage = false
			return "", false
		}
		return origImage(h)
	}
	readCmdline = func(h windows.Handle) (string, bool) {
		if pid, _ := windows.GetProcessId(h); pid == self && failCmd {
			failCmd = false
			return "", false
		}
		return origCmd(h)
	}
	tbl := New()
	own := func() Proc {
		procs, err := tbl.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			if p.ID.PID == os.Getpid() {
				return p
			}
		}
		t.Fatal("test process not in snapshot")
		return Proc{}
	}
	if p := own(); p.Image != "" || p.Cmdline != "" {
		t.Fatalf("first snapshot read %q %q, want the failed reads", p.Image, p.Cmdline)
	}
	p := own()
	exe, _ := os.Executable()
	if !strings.EqualFold(filepath.Clean(p.Image), filepath.Clean(exe)) || p.Cmdline == "" {
		t.Fatalf("second snapshot: image %q cmdline %q; the failed read was cached", p.Image, p.Cmdline)
	}
}
