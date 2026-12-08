package engine_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/netwatch"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
)

// stepHealth advances the fake clock by the health period and waits until
// the loop has handled it and armed the next one.
func stepHealth(t *testing.T, g *rig, wantChecks int) {
	t.Helper()
	g.clk.Advance(60 * time.Second)
	waitFor(t, "health check", func() bool { return g.w.count("check") >= wantChecks })
	waitFor(t, "health timer re-armed", func() bool { return g.clk.waitsFor(60 * time.Second) })
}

func TestPeriodicCheck60s(t *testing.T) {
	g := newRig(t, nil)
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "health timer", func() bool { return g.clk.waitsFor(60 * time.Second) })
	base := g.w.count("check")
	for i := 1; i <= 3; i++ {
		stepHealth(t, g, base+i)
	}
	if n := g.w.count("check") - base; n != 3 {
		t.Fatalf("%d periodic checks in 180 s, want 3", n)
	}
	if n := g.w.volumeCount(); n != 1 {
		t.Fatalf("volume probe ran %d times, want only the one after connect", n)
	}
	if st := g.e.State(); st.Phase != engine.Connected {
		t.Fatalf("state = %+v", st)
	}

	if err := g.e.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := g.w.count("check")
	g.clk.Advance(10 * time.Minute)
	g.clk.Advance(10 * time.Minute)
	if n := g.w.count("check"); n != before {
		t.Fatalf("%d checks while disconnected", n-before)
	}
}

func TestPeriodicCheckBadDegrades(t *testing.T) {
	g := newRig(t, nil)
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "health timer", func() bool { return g.clk.waitsFor(60 * time.Second) })
	g.w.mu.Lock()
	g.w.checks = []engine.CheckResult{{Status: engine.Bad}}
	g.w.mu.Unlock()
	g.clk.Advance(60 * time.Second)
	st := waitPhase(t, g.e, engine.Degraded)
	if st.Err == nil || st.Err.Code != engine.CodeCheckBad {
		t.Fatalf("state = %+v", st)
	}
	if g.w.count("revert") == 0 {
		t.Error("the proxy was not reverted")
	}
	// The recovery timer re-checks and re-applies.
	g.clk.Advance(10 * time.Second)
	waitPhase(t, g.e, engine.Connected)
}

func TestPeriodicCheckUnknownRetriesOnce(t *testing.T) {
	g := newRig(t, nil)
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "health timer", func() bool { return g.clk.waitsFor(60 * time.Second) })
	base := g.w.count("check")
	g.w.mu.Lock()
	g.w.checks = []engine.CheckResult{{Status: engine.Unknown}} // then OK
	g.w.mu.Unlock()
	g.clk.Advance(60 * time.Second)
	// The retry waits 2 s on the engine clock before the second ask.
	waitFor(t, "first answer", func() bool { return g.w.count("check") == base+1 })
	waitFor(t, "retry timer", func() bool { return g.clk.waitsFor(2 * time.Second) })
	g.clk.Advance(2 * time.Second)
	waitFor(t, "retry", func() bool { return g.w.count("check") == base+2 })
	waitFor(t, "state", func() bool { return g.e.State().Check.Status == engine.OK })
	if st := g.e.State(); st.Phase != engine.Connected {
		t.Fatalf("state = %+v", st)
	}
}

func TestVolumeProbeAfterConnect(t *testing.T) {
	g := newRig(t, nil)
	g.w.volume = func() error { return errors.New("stalled") }
	err := g.e.Connect(context.Background(), linkProfile(t))
	if errCode(t, err) != "tunnel_check_volume" {
		t.Fatalf("Connect = %v, want tunnel_check_volume", err)
	}
	if n := g.w.count("apply"); n != 0 {
		t.Fatalf("Apply ran %d times with a stalled volume probe", n)
	}
	if g.w.count("stop") == 0 {
		t.Error("Xray was not stopped")
	}
	if st := g.e.State(); st.Phase != engine.Failed || st.Err == nil || st.Err.Code != "tunnel_check_volume" {
		t.Fatalf("state = %+v", st)
	}
}

func TestVolumeProbeAfterRecovery(t *testing.T) {
	g := newRig(t, nil)
	crash(t, g)
	g.w.mu.Lock()
	g.w.volume = func() error { return errors.New("stalled") }
	g.w.mu.Unlock()
	g.w.runner(0).ev <- xrayrun.Event{Kind: xrayrun.Started}
	waitFor(t, "recovery volume probe", func() bool { return g.w.volumeCount() == 2 })
	waitFor(t, "degraded with the volume code", func() bool {
		st := g.e.State()
		return st.Phase == engine.Degraded && st.Err != nil && st.Err.Code == engine.CodeCheckVolume
	})
	if n := g.w.count("apply"); n != 1 {
		t.Fatalf("Apply ran %d times, want only the first connect's", n)
	}
	g.w.mu.Lock()
	g.w.volume = nil
	g.w.mu.Unlock()
	g.clk.Advance(10 * time.Second)
	waitPhase(t, g.e, engine.Connected)
}

func TestNetEventBumpsGenAndRechecks(t *testing.T) {
	ev := make(chan netwatch.Event, 8)
	g := newRig(t, func(d *engine.Deps) { d.NetEvents = ev })
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	st0 := g.e.State()
	base := g.w.count("check")

	ev <- netwatch.Event{Kind: netwatch.KindSleep}
	ev <- netwatch.Event{Kind: netwatch.KindNet}
	waitFor(t, "re-check", func() bool { return g.w.count("check") == base+1 })
	waitFor(t, "state of the new generation", func() bool {
		st := g.e.State()
		return st.NetGen == st0.NetGen+1 && st.Check.Gen == st.NetGen
	})
	if st := g.e.State(); st.Phase != engine.Connected {
		t.Fatalf("state = %+v", st)
	}
	// sleep alone changes nothing.
	if n := g.w.count("check"); n != base+1 {
		t.Fatalf("%d checks, sleep must not re-check", n-base)
	}

	ev <- netwatch.Event{Kind: netwatch.KindWake}
	waitFor(t, "wake re-check", func() bool { return g.w.count("check") == base+2 })
	if st := g.e.State(); st.NetGen != st0.NetGen+2 {
		t.Fatalf("NetGen = %d, want %d", st.NetGen, st0.NetGen+2)
	}
}

func TestStaleCheckDropped(t *testing.T) {
	ev := make(chan netwatch.Event, 8)
	g := newRig(t, func(d *engine.Deps) { d.NetEvents = ev })
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "health timer", func() bool { return g.clk.waitsFor(60 * time.Second) })
	gen0 := g.e.State().NetGen

	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	g.w.mu.Lock()
	g.w.checks = []engine.CheckResult{{Status: engine.OK, IPv4: "198.51.100.1"}, {Status: engine.OK, IPv4: "198.51.100.2"}, {Status: engine.OK, IPv4: "198.51.100.2"}} // the 3rd: the re-check the event asks for
	g.w.onCheck = func(context.Context) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
	}
	g.w.mu.Unlock()

	g.clk.Advance(60 * time.Second) // the periodic check starts and blocks
	<-started
	ev <- netwatch.Event{Kind: netwatch.KindNet}
	waitFor(t, "generation bump", func() bool { return g.e.State().NetGen == gen0+1 })
	close(release)

	waitFor(t, "fresh result", func() bool { return g.e.State().Check.IPv4 == "198.51.100.2" })
	st := g.e.State()
	if st.Check.Gen != st.NetGen {
		t.Fatalf("check gen %d, state gen %d", st.Check.Gen, st.NetGen)
	}
	// Drain the state events: the stale answer never appeared.
	for {
		select {
		case s := <-g.e.Events():
			if s.Check.IPv4 == "198.51.100.1" {
				t.Fatalf("the stale check reached the state: %+v", s.Check)
			}
			continue
		default:
		}
		break
	}
}

func TestFailoverOnlyListed(t *testing.T) {
	var asked atomic.Int32
	var next atomic.Pointer[profile.Profile]
	g := newRig(t, func(d *engine.Deps) {
		d.Failover = func() (profile.Profile, bool) {
			asked.Add(1)
			if p := next.Load(); p != nil {
				return *p, true
			}
			return profile.Profile{}, false
		}
	})
	crash(t, g)
	waitFor(t, "failover timer", func() bool { return g.clk.waitsFor(30 * time.Second) })

	// Nothing listed: asked, stays Degraded.
	g.clk.Advance(30 * time.Second)
	waitFor(t, "asked", func() bool { return asked.Load() == 1 })
	waitFor(t, "asked again later", func() bool { return g.clk.waitsFor(30 * time.Second) })
	if st := g.e.State(); st.Phase != engine.Degraded || st.Profile != "prof-1" {
		t.Fatalf("state = %+v", st)
	}
	if n := len(g.w.startsCopy()); n != 1 {
		t.Fatalf("%d Xray starts without a failover", n)
	}

	// A listed profile B.
	b := linkProfile(t)
	b.ID, b.Name = "prof-B", "B"
	next.Store(&b)
	g.clk.Advance(30 * time.Second)
	waitFor(t, "connect to B", func() bool {
		st := g.e.State()
		return st.Phase == engine.Connected && st.Profile == "prof-B"
	})
}

func TestFailoverDisabledByDefault(t *testing.T) {
	g := newRig(t, nil)
	crash(t, g)
	g.clk.Advance(5 * time.Minute)
	g.clk.Advance(5 * time.Minute)
	if st := g.e.State(); st.Phase != engine.Degraded {
		t.Fatalf("state = %+v", st)
	}
}

// ---- the default volume probe ----

func dialTo(srv *httptest.Server) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
}

func TestVolumeProbeDefaultReads128KiB(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.RequestURI()
		_, _ = w.Write(make([]byte, engine.VolumeBytes))
	}))
	defer srv.Close()
	if engine.VolumeURL != "https://speed.cloudflare.com/__down?bytes=131072" || engine.VolumeBytes != 131072 || engine.VolumeTimeout != 15*time.Second {
		t.Fatal("the D6 constants changed")
	}
	if err := engine.VolumeProbe(context.Background(), dialTo(srv), "http://speed.invalid/__down?bytes=131072", engine.VolumeBytes, time.Minute); err != nil {
		t.Fatal(err)
	}
	if path != "/__down?bytes=131072" {
		t.Errorf("path = %q", path)
	}
}

func TestVolumeProbeShortBodyFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 1000))
	}))
	defer srv.Close()
	err := engine.VolumeProbe(context.Background(), dialTo(srv), "http://speed.invalid/x", engine.VolumeBytes, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "1000 of 131072") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeProbeStallFails(t *testing.T) {
	sent, done := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		_, _ = w.Write(make([]byte, 100))
		w.(http.Flusher).Flush()
		close(sent)
		<-done
	}))
	defer srv.Close()
	defer close(done)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-sent; cancel() }() // the stall, ended by the caller
	if err := engine.VolumeProbe(ctx, dialTo(srv), "http://speed.invalid/x", engine.VolumeBytes, time.Minute); err == nil {
		t.Fatal("a stalled body counted as carried")
	}
}

func (w *world) volumeCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.volumes
}

// A user Disconnect that lands between the Failover answer and its Connect
// wins: the failover connect is skipped.
func TestFailoverSkippedAfterUserDisconnect(t *testing.T) {
	b := linkProfile(t)
	b.ID = "prof-B"
	g := newRig(t, func(d *engine.Deps) {
		d.Failover = func() (profile.Profile, bool) { return b, true }
	})
	crash(t, g)
	engine.SetAfterFailover(g.e, func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // do not wait for the loop that is running this hook
		_ = g.e.Disconnect(ctx)
	})
	waitFor(t, "failover timer", func() bool { return g.clk.waitsFor(30 * time.Second) })
	g.clk.Advance(30 * time.Second)
	waitPhase(t, g.e, engine.Disconnected)
	// The loop ends after the hook; give a wrongly started connect no
	// chance to hide: it would register before Disconnected is final.
	waitFor(t, "loop end", func() bool { return g.e.State().Phase == engine.Disconnected })
	if n := len(g.w.startsCopy()); n != 1 {
		t.Fatalf("%d Xray starts, the failover connect must be skipped", n)
	}
	if st := g.e.State(); st.Phase != engine.Disconnected || st.Profile != "" {
		t.Fatalf("state = %+v", st)
	}
}
