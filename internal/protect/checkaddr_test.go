package protect

import (
	"context"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// With no protected app running nothing probes by itself, so the hero of
// the protection-only mode had no address forever; "Проверить" checks the
// system path at once and fills it.
func TestCheckAddressWithNothingRunning(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h.start()
	h.run(10 * time.Second)
	if n := h.pr.calls(); n != 0 {
		t.Fatalf("%d probes with nothing running, want 0", n)
	}
	if v := h.m.View().Checks.Tunnel.Value; v != "" {
		t.Fatalf("address %q before any check", v)
	}
	res, ok := h.m.CheckAddress(context.Background())
	if !ok {
		t.Fatal("CheckAddress refused in the protection-only mode")
	}
	if res.Status != engine.OK || res.IPv4 != nlIP.String() {
		t.Fatalf("result %+v, want ok %s", res, nlIP)
	}
	c := h.m.View().Checks.Tunnel
	if c.Value != nlIP.String() || c.Country != "NL" || c.Status != "ok" {
		t.Fatalf("tunnel check %+v after CheckAddress", c)
	}
	if len(c.Answers) != 3 || c.Answers[2].Value != nlIP.String() || c.Answers[2].Country != "NL" {
		t.Fatalf("answers %+v, want each service's address and country", c.Answers)
	}
	for _, p := range h.pr.usedPaths() {
		if p.Kind != PathSystem {
			t.Fatalf("probed path %v, want the system path only", p)
		}
	}
}

func TestCheckAddressOnlyInProtectionOnly(t *testing.T) {
	p := protOnly(pathGroup("claude", claudeExe))
	p.Mode = settings.ModeTunnel
	h := newHarness(t, p)
	h.start()
	if _, ok := h.m.CheckAddress(context.Background()); ok {
		t.Fatal("CheckAddress ran in our tunnel mode")
	}
	off := protOnly(pathGroup("claude", claudeExe))
	off.Enabled = false
	h2 := newHarness(t, off)
	h2.start()
	if _, ok := h2.m.CheckAddress(context.Background()); ok {
		t.Fatal("CheckAddress ran with protection off")
	}
}
