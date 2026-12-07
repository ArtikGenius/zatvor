package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/netwatch"
)

// logLines is a goroutine-safe logf.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(f, a...))
}

func (l *logLines) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, x := range l.lines {
		if strings.Contains(x, s) {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// Final review I6: a netwatch Start that does not return is no longer
// silent: after 5 s the log says so and the state is "pending" (the
// protection view and the diag bundle show it); when it returns, events
// flow and the state is "running".
func TestNetwatchStartPendingIsShown(t *testing.T) {
	clk := &manualClock{now: time.Unix(2_000_000, 0)}
	var log logLines
	d := &daemon{opts: Options{Clock: clk}, logf: log.logf}
	d.netwatch.Store(netwatchStarting)
	release := make(chan struct{})
	evs := make(chan netwatch.Event, 1)
	start := func(ctx context.Context) (<-chan netwatch.Event, error) {
		<-release
		return evs, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan netwatch.Event, 1)
	go d.pumpNetwatch(ctx, out, start)
	waitFor(t, "the pending timer", func() bool { clk.mu.Lock(); defer clk.mu.Unlock(); return len(clk.waiters) > 0 })
	if d.netwatchState() != netwatchStarting {
		t.Fatalf("state %q before 5 s", d.netwatchState())
	}
	clk.Advance(netwatchPendingAfter)
	waitFor(t, "pending", func() bool { return d.netwatchState() == netwatchPending })
	if !log.has("netwatch: start pending") {
		t.Fatalf("log %v, want the pending line", log.lines)
	}
	close(release)
	waitFor(t, "running", func() bool { return d.netwatchState() == netwatchRunning })
	evs <- netwatch.Event{Kind: netwatch.KindWake}
	if ev := <-out; ev.Kind != netwatch.KindWake {
		t.Fatalf("event %+v", ev)
	}
}

func TestNetwatchStartFailureIsUnavailable(t *testing.T) {
	clk := &manualClock{now: time.Unix(2_000_000, 0)}
	var log logLines
	d := &daemon{opts: Options{Clock: clk}, logf: log.logf}
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan netwatch.Event, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.pumpNetwatch(ctx, out, func(context.Context) (<-chan netwatch.Event, error) { return nil, errors.New("no") })
	}()
	waitFor(t, "unavailable", func() bool { return d.netwatchState() == netwatchUnavailable })
	cancel()
	<-done
	if _, ok := <-out; ok {
		t.Fatal("out not closed")
	}
}
