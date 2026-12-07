//go:build windows

package match

import (
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Final review I5 on a real process table: cmd /c starts its child at
// once, often in the same tick of the coarse creation clock; the child is
// in cmd's tree either way. The test only reads the table; the processes
// are its own and end by themselves (ping -n 4 takes about 3 s).
func TestImmediateChildLinkedOnWindows(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/d", "/c", "ping -n 4 127.0.0.1 >nul")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	tbl := ptable.New()
	deadline := time.Now().Add(3 * time.Second)
	for {
		procs, err := tbl.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(procs, func(p ptable.Proc) bool { return p.ID.PID == cmd.Process.Pid })
		if i < 0 {
			t.Fatal("cmd is not in the table")
		}
		root := procs[i]
		j := slices.IndexFunc(procs, func(p ptable.Proc) bool { return p.PPID == root.ID.PID && p.ID.PID != root.ID.PID })
		if j >= 0 {
			child := procs[j]
			t.Logf("cmd created %s, child created %s (same tick: %v)", root.ID.Created.Format(time.RFC3339Nano),
				child.ID.Created.Format(time.RFC3339Nano), root.ID.Created.Equal(child.ID.Created))
			tree := Descendants(procs, []sysapi.ProcID{root.ID}, Own{})
			if !slices.ContainsFunc(tree, func(p ptable.Proc) bool { return p.ID == child.ID }) {
				t.Fatalf("the immediate child %d is not in cmd's tree", child.ID.PID)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("cmd started no child")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
