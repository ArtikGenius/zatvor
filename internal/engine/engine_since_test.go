package engine_test

import (
	"context"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/gen"
	"github.com/ArtikGenius/zatvor/internal/geo/assets"
	"github.com/ArtikGenius/zatvor/internal/ojson"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
)

func TestSinceAndCountry(t *testing.T) {
	g := newRig(t, func(d *engine.Deps) {
		d.Country = func(ip netip.Addr) string {
			if ip == netip.MustParseAddr("185.12.40.17") {
				return "NL"
			}
			return ""
		}
	})
	g.w.mu.Lock()
	g.w.checks = []engine.CheckResult{{Status: engine.OK, IPv4: "185.12.40.17"}}
	g.w.mu.Unlock()
	if st := g.e.State(); st.Country != "" || st.Since != nil {
		t.Fatalf("before connect: %+v", st)
	}
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	st := waitPhase(t, g.e, engine.Connected)
	if st.Country != "NL" {
		t.Errorf("country = %q, want NL", st.Country)
	}
	if st.Since == nil || !st.Since.Equal(g.clk.Now()) {
		t.Errorf("since = %v, want %v", st.Since, g.clk.Now())
	}
	if err := g.e.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := g.e.State(); st.Country != "" || st.Since != nil {
		t.Fatalf("after disconnect: country %q since %v", st.Country, st.Since)
	}
}

func TestProxyTags(t *testing.T) {
	g := newRig(t, nil)
	if g.e.ProxyTags() != nil {
		t.Fatal("tags before connect")
	}
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, g.e, engine.Connected)
	if got := g.e.ProxyTags(); !slices.Equal(got, []string{"proxy"}) {
		t.Fatalf("link tags = %v", got)
	}

	cfg, err := ojson.Parse([]byte(`{"outbounds":[{"tag":"vless-nl","protocol":"vless"},{"tag":"proxy-dialer","protocol":"socks"}],
	"routing":{"rules":[{"type":"field","network":"tcp,udp","outboundTag":"vless-nl"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	p := profile.Profile{ID: "json-1", Name: "J", Config: cfg.(*ojson.Object)}
	if err := g.e.Connect(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, g.e, engine.Connected)
	if got := g.e.ProxyTags(); !slices.Equal(got, []string{"vless-nl"}) {
		t.Fatalf("json tags = %v, want [vless-nl]", got)
	}
}

// A geo switch rewrites the proxy tags while the traffic sampler reads them.
func TestProxyTagsDuringGeoSwitch(t *testing.T) {
	socks := newSocksRecorder(t)
	pp := testPorts
	pp.Probe = socks.port()
	g := newRig(t, func(d *engine.Deps) {
		d.InitialPorts = pp
		d.Ports = func(prev gen.Ports) (gen.Ports, bool, error) { return pp, prev != pp, nil }
	})
	g.w.bootstrap = true
	release := make(chan struct{})
	g.w.fetch = func(ctx context.Context, pg assets.ProfileGeo, dial subfetch.Dialer) error {
		<-release
		return nil
	}
	if err := g.e.Connect(context.Background(), happProfile(t)); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_ = g.e.ProxyTags()
			}
		}
	}()
	close(release)
	waitFor(t, "switch", func() bool { return len(g.w.startsCopy()) == 2 && !g.e.State().GeoBootstrap })
	close(stop)
	<-done
	if got := g.e.ProxyTags(); len(got) == 0 {
		t.Fatal("no tags after the switch")
	}
}

// The country table is loaded off the engine mutex: while LoadCountry is
// busy the state can still be read and changed, and once it is done the
// country shows up without another state change.
func TestCountryLoadDoesNotHoldTheLock(t *testing.T) {
	var (
		loaded  atomic.Bool
		started = make(chan struct{})
		release = make(chan struct{})
		calls   atomic.Int32
	)
	g := newRig(t, func(d *engine.Deps) {
		d.LoadCountry = func() {
			calls.Add(1)
			close(started)
			<-release
			loaded.Store(true)
		}
		d.Country = func(ip netip.Addr) string {
			if loaded.Load() && ip == netip.MustParseAddr("185.12.40.17") {
				return "NL"
			}
			return ""
		}
	})
	g.w.mu.Lock()
	g.w.checks = []engine.CheckResult{{Status: engine.OK, IPv4: "185.12.40.17"}}
	g.w.mu.Unlock()
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the connect did not start the country load")
	}
	done := make(chan engine.State)
	go func() { done <- g.e.State() }()
	select {
	case st := <-done:
		if st.Country != "" {
			t.Errorf("country %q before the table is loaded", st.Country)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("State() blocked while the country table loads: the engine mutex is held")
	}
	waitPhase(t, g.e, engine.Connected) // the connect itself does not wait for the table
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for g.e.State().Country != "NL" {
		if time.Now().After(deadline) {
			t.Fatalf("country stays %q after the load", g.e.State().Country)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := g.e.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.e.Connect(context.Background(), linkProfile(t)); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, g.e, engine.Connected)
	if n := calls.Load(); n != 1 {
		t.Errorf("LoadCountry ran %d times, want once", n)
	}
}
