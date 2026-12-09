package politeclose

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// These ids are refused before any OS call, so the test is safe anywhere.
func TestRefusesBeforeOSCall(t *testing.T) {
	ids := []sysapi.ProcID{
		{},
		{PID: -1, Created: time.Now()},
		{PID: os.Getpid(), Created: time.Now()},
		{PID: os.Getpid() + 1},
	}
	start := time.Now()
	closed, remaining := Close(ids, time.Hour)
	if len(closed) != 0 || len(remaining) != len(ids) {
		t.Fatalf("closed %v remaining %v, want every id remaining", closed, remaining)
	}
	if time.Since(start) > time.Second {
		t.Fatal("waited for ids it refused")
	}
}

func TestNothingClosedOffWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("implemented on windows; covered by the systemtest")
	}
	id := sysapi.ProcID{PID: os.Getpid() + 1, Created: time.Now()}
	closed, remaining := Close([]sysapi.ProcID{id}, time.Hour)
	if len(closed) != 0 || len(remaining) != 1 || remaining[0] != id {
		t.Fatalf("closed %v remaining %v", closed, remaining)
	}
}
