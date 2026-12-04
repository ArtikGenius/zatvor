//go:build systemtest && windows

package protect

import (
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/freeze"
	"github.com/ArtikGenius/zatvor/internal/proc/testguard"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

// TestDefaultHoldSeesTheExitOfOwnChild: the real handle on a testguard child
// verifies the creation time, reports the exit and its time, and refuses a
// process with another creation time.
func TestDefaultHoldSeesTheExitOfOwnChild(t *testing.T) {
	systest.Require(t)
	id := testguard.Spawn(t, "child")
	if _, err := DefaultHold(sysapi.ProcID{PID: id.PID, Created: id.Created.Add(time.Second)}); err == nil {
		t.Fatal("a wrong creation time was held")
	}
	h, err := DefaultHold(id)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, ex := h.Exited(); ex {
		t.Fatal("a running child reads as exited")
	}
	if err := testguard.Check(id); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Second)
	if err := freeze.Terminate(id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if at, ex := h.Exited(); ex {
			if !at.After(id.Created) || at.Before(before) || at.After(time.Now().Add(time.Second)) {
				t.Fatalf("exit time %v (created %v, now %v)", at, id.Created, time.Now())
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the exit was not seen")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
