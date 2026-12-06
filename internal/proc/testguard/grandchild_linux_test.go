package testguard

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// childrenOf reads the direct children of pid (Linux).
func childrenOf(pid int) []int {
	b, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "task", strconv.Itoa(pid), "children"))
	var out []int
	for _, f := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(f); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// TestCheckAcceptsTheGrandchild: the grandchild a spawned child starts with
// -spawn passes Check once it wrote its handshake; a wrong creation time,
// a missing grandchild handshake and a grandchild whose parent is gone do
// not.
func TestCheckAcceptsTheGrandchild(t *testing.T) {
	bin := ChildBinary(t)
	gcounter := filepath.Join(t.TempDir(), "g")
	id := SpawnBinary(t, bin, "-spawn", "-grandchild-counter", gcounter)
	readCounter(t, gcounter, 5*time.Second) // the grandchild runs (and wrote its handshake first)
	var kid ProcID
	if c := childrenOf(id.PID); len(c) == 1 {
		info, err := procInfo(c[0])
		if err != nil {
			t.Fatal(err)
		}
		kid = ProcID{PID: c[0], Created: info.created}
	} else {
		t.Fatalf("children of the child: %v, want one", c)
	}
	if err := Check(kid); err != nil {
		t.Fatalf("Check(grandchild) = %v", err)
	}
	if err := Check(id); err != nil {
		t.Fatalf("Check(child) = %v", err)
	}
	if err := Check(ProcID{PID: kid.PID, Created: kid.Created.Add(time.Second)}); err == nil {
		t.Fatal("Check accepted a wrong creation time")
	}
	hs := filepath.Join(registered(t, id).dir, GrandchildDir, "handshake")
	b, err := os.ReadFile(hs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hs); err != nil {
		t.Fatal(err)
	}
	if err := Check(kid); err == nil || !strings.Contains(err.Error(), "handshake") {
		t.Fatalf("Check(grandchild without handshake) = %v, want handshake refusal", err)
	}
	if err := os.WriteFile(hs, b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Accepted once with its parent verified, it stays accepted by its PID
	// and creation time without the parent (simulated: the parent's
	// registry entry is taken away); a wrong creation time still is not.
	mu.Lock()
	parent := registry[id.PID]
	delete(registry, id.PID)
	mu.Unlock()
	if err := Check(kid); err != nil {
		t.Errorf("Check(known grandchild, parent unregistered) = %v", err)
	}
	if err := Check(ProcID{PID: kid.PID, Created: kid.Created.Add(time.Second)}); err == nil {
		t.Error("Check accepted a known grandchild's PID with a wrong creation time")
	}
	mu.Lock()
	registry[id.PID] = parent
	mu.Unlock()
	stop(t, id) // the grandchild's stdin closes: it exits too
	deadline := time.Now().Add(5 * time.Second)
	for Check(kid) == nil {
		if time.Now().After(deadline) {
			t.Fatal("Check accepts a grandchild that exited")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSpawnBinarySharesTheImage: children spawned from one ChildBinary have
// the same image, and each passes Check on its own.
func TestSpawnBinarySharesTheImage(t *testing.T) {
	bin := ChildBinary(t)
	a, b := SpawnBinary(t, bin), SpawnBinary(t, bin)
	for _, id := range []ProcID{a, b} {
		if err := Check(id); err != nil {
			t.Fatalf("Check(%d) = %v", id.PID, err)
		}
		exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(id.PID), "exe"))
		if err != nil || exe != bin {
			t.Fatalf("pid %d runs %q (%v), want %q", id.PID, exe, err, bin)
		}
	}
}
