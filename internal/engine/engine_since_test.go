package engine_test

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/ojson"
	"github.com/ArtikGenius/zatvor/internal/profile"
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
