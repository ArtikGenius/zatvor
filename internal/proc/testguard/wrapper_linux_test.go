package testguard

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCheckAcceptsOnlyTheWrappersChild: the helper a wrapper started passes
// Check; the wrapper itself, the test process and a stranger do not.
func TestCheckAcceptsOnlyTheWrappersChild(t *testing.T) {
	child := ChildBinary(t)
	w := StartWrapper(t, "sh", "-c", child+"; true")
	w.WaitChild(t)
	var kid ProcID
	deadline := time.Now().Add(5 * time.Second)
	for kid.PID == 0 && time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(w.ID.PID), "task", strconv.Itoa(w.ID.PID), "children"))
		if f := strings.Fields(string(b)); len(f) > 0 {
			pid, _ := strconv.Atoi(f[0])
			if info, err := procInfo(pid); err == nil {
				kid = ProcID{PID: pid, Created: info.created}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if kid.PID == 0 {
		t.Fatal("no child of the wrapper")
	}
	if err := Check(kid); err != nil {
		t.Fatalf("Check(wrapper's child) = %v", err)
	}
	if err := Check(ProcID{PID: kid.PID, Created: kid.Created.Add(time.Second)}); err == nil {
		t.Fatal("Check accepted a wrong creation time")
	}
	if err := Check(w.ID); err == nil {
		t.Fatal("Check accepted the wrapper itself")
	}
	if err := Check(ProcID{PID: os.Getppid(), Created: time.Now()}); err == nil {
		t.Fatal("Check accepted a stranger")
	}
}
