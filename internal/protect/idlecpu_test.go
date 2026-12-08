package protect

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

// TestIdleCPU: protection on, every group ok, 50 matched processes, the
// real clock for 10 s. The process CPU time over the window (all
// goroutines, the manager's being the only ones at work) stays under
// 0.5 % of the wall time (spec §12 budget). Skipped with -short.
func TestIdleCPU(t *testing.T) {
	if testing.Short() {
		t.Skip("10 s of wall time")
	}
	var groups []settings.Group
	for i := range 5 {
		groups = append(groups, pathGroup(fmt.Sprintf("g%d", i), fmt.Sprintf(`C:\Apps\App%d\app.exe`, i)))
	}
	h := newHarness(t, protOnly(groups...), func(h *harness, d *Deps) { d.Clock = xrayrun.RealClock{} })
	for i := range 50 {
		h.tbl.add(proc(1000+i, fmt.Sprintf(`C:\Apps\App%d\app.exe`, i%5)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		all := true
		for _, g := range h.m.View().Groups {
			all = all && g.State == "ok"
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("groups not ok: %+v", h.m.View().Groups)
		}
		time.Sleep(50 * time.Millisecond)
	}
	const window = 10 * time.Second
	c0, w0 := cpuTime(t), time.Now()
	time.Sleep(window)
	used, wall := cpuTime(t)-c0, time.Since(w0)
	share := float64(used) / float64(wall) * 100
	t.Logf("CPU %v over %v (%.3f %%), %d snapshots", used, wall.Round(time.Millisecond), share, h.tbl.count())
	if share >= 0.5 {
		t.Fatalf("idle CPU %.3f %% of wall time, budget 0.5 %%", share)
	}
}
