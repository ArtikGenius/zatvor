package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
)

func kinds(ev []history.Event) []string {
	var out []string
	for _, e := range ev {
		out = append(out, e.Kind)
	}
	return out
}

func TestTunnelTracker(t *testing.T) {
	t0 := time.Unix(3_000_000, 0)
	var tr tunnelTracker
	conn := func(p string) engine.State { return engine.State{Phase: engine.Connected, Profile: p, Country: "NL"} }
	deg := engine.State{Phase: engine.Degraded, Profile: "a", Err: &engine.Error{Code: engine.CodeXrayExited}}

	if ev := tr.observe(conn("a"), t0); len(ev) != 0 {
		t.Fatalf("first connect: %v", kinds(ev))
	}
	if ev := tr.observe(conn("a"), t0); len(ev) != 0 {
		t.Fatalf("same state again: %v", kinds(ev))
	}
	ev := tr.observe(deg, t0.Add(time.Minute))
	if len(ev) != 1 || ev[0].Kind != history.KindTunnelDown || ev[0].Reason != engine.CodeXrayExited {
		t.Fatalf("drop: %+v", ev)
	}
	if ev := tr.observe(deg, t0.Add(70*time.Second)); len(ev) != 0 {
		t.Fatalf("a second degraded state is no second drop: %v", kinds(ev))
	}
	ev = tr.observe(conn("a"), t0.Add(68*time.Second))
	if len(ev) != 1 || ev[0].Kind != history.KindTunnelUp || ev[0].Dur != 8*time.Second {
		t.Fatalf("recovery: %+v", ev)
	}

	// Failover: down on a, up on b.
	tr.observe(deg, t0.Add(10*time.Minute))
	tr.observe(engine.State{Phase: engine.Connecting, Profile: "b"}, t0.Add(10*time.Minute+30*time.Second))
	ev = tr.observe(conn("b"), t0.Add(10*time.Minute+35*time.Second))
	if got := kinds(ev); len(got) != 2 || got[0] != history.KindTunnelUp || got[1] != history.KindFailover || ev[0].Dur != 35*time.Second {
		t.Fatalf("failover: %+v", ev)
	}

	// The user switches profile.
	tr.observe(engine.State{Phase: engine.Connecting, Profile: "c"}, t0.Add(time.Hour))
	if got := kinds(tr.observe(conn("c"), t0.Add(time.Hour))); len(got) != 1 || got[0] != history.KindProfile {
		t.Fatalf("switch: %v", got)
	}

	// A drop that ends in Disconnected has no tunnel_up, and the next
	// connect is no switch.
	tr.observe(engine.State{Phase: engine.Degraded, Profile: "c"}, t0.Add(2*time.Hour))
	tr.observe(engine.State{Phase: engine.Disconnected}, t0.Add(2*time.Hour+time.Second))
	if ev := tr.observe(conn("d"), t0.Add(3*time.Hour)); len(ev) != 0 {
		t.Fatalf("after disconnect: %v", kinds(ev))
	}
}

// record writes the event, decides the notice and publishes it.
func TestRecordPublishesQuietBlink(t *testing.T) {
	clk := &manualClock{now: time.Unix(4_000_000, 0)}
	hl, err := history.Open(filepath.Join(t.TempDir(), history.File))
	if err != nil {
		t.Fatal(err)
	}
	defer hl.Close()
	b := &backend{clock: clk, hist: hl, fan: newFanout()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := b.fan.subscribe(ctx)

	var tr tunnelTracker
	for _, s := range []engine.State{{Phase: engine.Connected, Profile: "a"}, {Phase: engine.Degraded, Profile: "a"}} {
		for _, e := range tr.observe(s, clk.Now()) {
			b.record(e)
		}
	}
	clk.Advance(8 * time.Second)
	for _, e := range tr.observe(engine.State{Phase: engine.Connected, Profile: "a"}, clk.Now()) {
		b.record(e)
	}
	select {
	case ev := <-ch:
		if ev.Kind != api.EventNotify || ev.Notice.Kind != history.NoticeBlink || !ev.Notice.Quiet || ev.Notice.Text["ru"] != "VPN моргнул на 8 с" {
			t.Fatalf("notice: %+v", ev)
		}
	default:
		t.Fatal("no notice published")
	}
	select {
	case ev := <-ch:
		t.Fatalf("a second notice: %+v", ev)
	default:
	}
	if got := kinds(b.History(time.Time{})); len(got) != 2 || got[0] != history.KindTunnelDown || got[1] != history.KindTunnelUp {
		t.Fatalf("history %v", got)
	}
	if s := b.Stats(); s.Drops != 1 || s.AvgPause != 8*time.Second {
		t.Fatalf("stats %+v", s)
	}
}

func TestHistoryThroughAPI(t *testing.T) {
	r := newRig(t)
	run := r.start()
	if _, err := os.Stat(filepath.Join(r.dirs.Data, history.File)); err != nil {
		t.Fatalf("history file: %v", err)
	}
	st, body := run.call("GET", "/v1/history", nil)
	if st != 200 || string(body) != "{\"events\":[]}\n" {
		t.Fatalf("history: %d %s", st, body)
	}
	st, body = run.call("GET", "/v1/stats", nil)
	var s map[string]any
	if st != 200 || json.Unmarshal(body, &s) != nil || s["drops"] != float64(0) {
		t.Fatalf("stats: %d %s", st, body)
	}
}

// In safe mode the app actions are marked: nothing was frozen or closed.
func TestRecordMarksSafeAppActions(t *testing.T) {
	for _, safe := range []bool{false, true} {
		clk := &manualClock{now: time.Unix(4_000_000, 0)}
		hl, err := history.Open(filepath.Join(t.TempDir(), history.File))
		if err != nil {
			t.Fatal(err)
		}
		b := &backend{clock: clk, hist: hl, fan: newFanout(), safe: safe}
		b.record(history.Event{Kind: history.KindTunnelDown})
		b.record(history.Event{Kind: history.KindFrozen, Apps: []string{"Claude"}})
		b.record(history.Event{Kind: history.KindClosed, Apps: []string{"Claude"}})
		got := b.History(time.Time{})
		if len(got) != 3 || got[0].Safe || got[1].Safe != safe || got[2].Safe != safe {
			t.Fatalf("safe=%v: %+v", safe, got)
		}
		want := 1
		if safe {
			want = 0
		}
		if s := b.Stats(); s.Closed != want {
			t.Fatalf("safe=%v: closed %d", safe, s.Closed)
		}
		hl.Close()
	}
}
