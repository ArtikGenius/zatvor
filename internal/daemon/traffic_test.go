package daemon

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/gen"
	"github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
)

// statsFake is an in-process StatsService on a loopback port.
type statsFake struct {
	command.UnimplementedStatsServiceServer
	calls atomic.Int32
	mu    sync.Mutex
	down  []int64 // totals returned by the successive calls; the last repeats
	err   error
	port  int
}

func (f *statsFake) QueryStats(context.Context, *command.QueryStatsRequest) (*command.QueryStatsResponse, error) {
	n := int(f.calls.Add(1))
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	d := f.down[min(n, len(f.down))-1]
	return &command.QueryStatsResponse{Stat: []*command.Stat{
		{Name: "outbound>>>vless-nl>>>traffic>>>downlink", Value: d},
		{Name: "outbound>>>vless-nl>>>traffic>>>uplink", Value: d / 10},
		// a helper outbound that is not the proxy tag must not count
		{Name: "outbound>>>proxy-dialer>>>traffic>>>downlink", Value: 1_000_000},
	}}, nil
}

func startStatsFake(t *testing.T, down ...int64) *statsFake {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &statsFake{down: down, port: l.Addr().(*net.TCPAddr).Port}
	s := grpc.NewServer()
	command.RegisterStatsServiceServer(s, f)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return f
}

type samplerRig struct {
	clk    *manualClock
	fan    *fanout
	events chan api.Event
	logs   atomic.Int32
	done   chan struct{}
}

func startSampler(t *testing.T, f *statsFake, phase engine.Phase) *samplerRig {
	t.Helper()
	r := &samplerRig{clk: &manualClock{now: time.Unix(3_000_000, 0)}, fan: newFanout(),
		events: make(chan api.Event, 64), done: make(chan struct{})}
	s := &sampler{
		clock: r.clk, subs: r.fan.count, wake: r.fan.wake,
		state:   func() engine.State { return engine.State{Phase: phase, Ports: gen.Ports{API: f.port}} },
		tags:    func() []string { return []string{"vless-nl"} },
		query:   queryXray,
		publish: func(e api.Event) { r.events <- e },
		logf:    func(string, ...any) { r.logs.Add(1) },
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer close(r.done); s.run(ctx) }()
	t.Cleanup(func() { cancel(); <-r.done })
	return r
}

// tick advances one sampling interval once the sampler has its timer set.
func (r *samplerRig) tick(t *testing.T) {
	t.Helper()
	waitUntil(t, "a sampling timer", func() bool { return r.clk.pending() > 0 })
	r.clk.Advance(time.Second)
}

func (c *manualClock) pending() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.waiters) }

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *samplerRig) next(t *testing.T) api.Traffic {
	t.Helper()
	select {
	case e := <-r.events:
		if e.Kind != api.EventTraffic {
			t.Fatalf("event kind %q", e.Kind)
		}
		return e.Traffic
	case <-time.After(5 * time.Second):
		t.Fatal("no traffic event")
	}
	return api.Traffic{}
}

func TestTrafficRate(t *testing.T) {
	f := startStatsFake(t, 1000, 4000)
	r := startSampler(t, f, engine.Connected)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.fan.subscribe(ctx)

	r.tick(t)
	if first := r.next(t); first.Down != 0 || first.DownTotal != 1000 {
		t.Fatalf("first sample = %+v, want totals only", first)
	}
	r.tick(t)
	got := r.next(t)
	if got.Down != 3000 || got.DownTotal != 4000 || got.Up != 300 || got.UpTotal != 400 {
		t.Fatalf("second sample = %+v, want down 3000 up 300", got)
	}
}

func TestTrafficErrorEmitsNothingAndLogsOncePerMinute(t *testing.T) {
	f := startStatsFake(t, 1)
	f.err = context.DeadlineExceeded
	r := startSampler(t, f, engine.Connected)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.fan.subscribe(ctx)

	for i := 1; i <= 61; i++ {
		r.tick(t)
		waitUntil(t, "the query", func() bool { return int(f.calls.Load()) == i })
		// Wait for the sampler to set its next timer before the next tick.
		waitUntil(t, "the next timer", func() bool { return r.clk.pending() > 0 })
		switch i {
		case 59:
			if n := r.logs.Load(); n != 1 {
				t.Fatalf("after 59 s: %d log lines, want 1", n)
			}
		}
	}
	waitUntil(t, "the second log line", func() bool { return r.logs.Load() == 2 })
	if len(r.events) != 0 {
		t.Fatalf("%d events after errors, want none", len(r.events))
	}
}

func TestTrafficOnlyWithSubscriber(t *testing.T) {
	f := startStatsFake(t, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	r := startSampler(t, f, engine.Connected)

	// No subscriber: no timer, no query over 10 s.
	for range 10 {
		r.clk.Advance(time.Second)
	}
	time.Sleep(20 * time.Millisecond)
	if n, p := f.calls.Load(), r.clk.pending(); n != 0 || p != 0 {
		t.Fatalf("idle: %d queries, %d timers; want none", n, p)
	}

	ctx, cancel := context.WithCancel(context.Background())
	r.fan.subscribe(ctx)
	for i := 1; i <= 3; i++ {
		r.tick(t)
		waitUntil(t, "one query per second", func() bool { return int(f.calls.Load()) == i })
	}

	cancel()
	waitUntil(t, "the sampler to idle", func() bool { return r.fan.count() == 0 })
	time.Sleep(20 * time.Millisecond)
	r.clk.Advance(time.Second)
	time.Sleep(20 * time.Millisecond)
	if n := f.calls.Load(); n != 3 {
		t.Fatalf("%d queries after the subscriber left, want still 3", n)
	}
	if p := r.clk.pending(); p != 0 {
		t.Fatalf("%d timers left with no subscriber", p)
	}
}

func TestTrafficNotWhenDisconnected(t *testing.T) {
	f := startStatsFake(t, 1)
	r := startSampler(t, f, engine.Disconnected)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.fan.subscribe(ctx)
	r.tick(t)
	waitUntil(t, "the next timer", func() bool { return r.clk.pending() > 0 })
	if f.calls.Load() != 0 || len(r.events) != 0 {
		t.Fatal("sampled while disconnected")
	}
}
