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
