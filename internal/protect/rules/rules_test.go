package rules

import (
	"net/netip"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/settings"
)

var table = map[string]string{
	"185.12.40.17": "NL", "185.12.41.9": "NL", "5.8.1.1": "RU",
	"2001:db8::1": "NL", "2001:db8::2": "DE", "203.0.113.5": "DE",
}

func country(a netip.Addr) string { return table[a.String()] }

func ans(addrs ...string) []Answer {
	var out []Answer
	for i, s := range addrs {
		out = append(out, Answer{Service: string(rune('a' + i)), Addr: netip.MustParseAddr(s)})
	}
	return out
}

func obs(family int, addrs ...string) Observation {
	return Observation{Family: family, Answers: ans(addrs...), Country: country}
}

func TestEvaluateCountry(t *testing.T) {
	r := settings.Rule{Countries: []string{"NL"}}
	if v := Evaluate(r, obs(4, "185.12.40.17", "185.12.41.9")); v != "ok" {
		t.Errorf("two NL answers = %s, want ok (K17)", v)
	}
	if v := Evaluate(r, obs(4, "185.12.40.17", "185.12.41.9", "5.8.1.1")); v != "bad" {
		t.Errorf("late RU answer = %s, want bad (K15)", v)
	}
	if v := Evaluate(r, obs(4)); v != "unknown" {
		t.Errorf("zero answers = %s", v)
	}
	if v := Evaluate(r, obs(4, "185.12.40.17")); v != "unknown" {
		t.Errorf("one answer = %s", v)
	}
	// an address the table does not know is never ok
	if v := Evaluate(r, obs(4, "185.12.40.17", "198.51.100.1")); v != "unknown" {
		t.Errorf("unknown country = %s", v)
	}
}

func TestEvaluateCIDR(t *testing.T) {
	r := settings.Rule{CIDRs: []string{"185.12.40.0/24"}}
	if v := Evaluate(r, obs(4, "185.12.40.17", "185.12.40.18")); v != "ok" {
		t.Errorf("inside = %s", v)
	}
	if v := Evaluate(r, obs(4, "185.12.41.9")); v != "bad" {
		t.Errorf("outside = %s", v)
	}
	r6 := settings.Rule{CIDRs: []string{"2001:db8::/32"}}
	if v := Evaluate(r6, obs(4, "185.12.40.17")); v != "bad" {
		t.Errorf("v6 cidr allowed a v4 address = %s (K20)", v)
	}
	if v := Evaluate(r, obs(6, "2001:db8::1")); v != "bad" {
		t.Errorf("v4 cidr allowed a v6 address = %s (K20)", v)
	}
	if v := Evaluate(r6, obs(6, "2001:db8::1", "2001:db8::3")); v != "ok" {
		t.Errorf("v6 inside = %s", v)
	}
}

func TestEvaluateTunnelOnly(t *testing.T) {
	r := settings.Rule{TunnelOnly: true}
	exit := []netip.Addr{netip.MustParseAddr("203.0.113.5")}
	o := obs(4, "203.0.113.5", "203.0.113.5")
	o.TunnelUp, o.TunnelExit, o.TunnelCountry = true, exit, "DE"
	if v := Evaluate(r, o); v != "ok" {
		t.Errorf("exit address = %s", v)
	}
	o2 := obs(4, "2001:db8::2") // not v4: ignored family, no answers
	o2.TunnelUp, o2.TunnelExit, o2.TunnelCountry = true, exit, "DE"
	if v := Evaluate(r, o2); v != "unknown" {
		t.Errorf("other family only = %s", v)
	}
	o3 := obs(6, "2001:db8::2", "2001:db8::2")
	o3.TunnelUp, o3.TunnelExit, o3.TunnelCountry = true, exit, "DE"
	if v := Evaluate(r, o3); v != "ok" {
		t.Errorf("same country, two answers = %s", v)
	}
	o4 := obs(4, "185.12.40.17")
	o4.TunnelUp, o4.TunnelExit, o4.TunnelCountry = true, exit, "DE"
	if v := Evaluate(r, o4); v != "bad" {
		t.Errorf("other country = %s", v)
	}
	o.TunnelUp = false
	if v := Evaluate(r, o); v != "bad" {
		t.Errorf("tunnel down = %s", v)
	}
}

func TestEmptyRuleNeverOK(t *testing.T) {
	for _, o := range []Observation{obs(4, "185.12.40.17"), obs(4, "185.12.40.17", "185.12.41.9"), obs(4)} {
		o.TunnelUp = true
		if v := Evaluate(settings.Rule{}, o); v != "bad" {
			t.Errorf("empty rule = %s (K19)", v)
		}
	}
}

func TestSuggestNeverHome(t *testing.T) {
	v4, v6 := netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("2001:db8::2")
	got := Suggest(settings.Rule{}, v4, v6, "DE")
	want := []Suggestion{{"country", "DE"}, {"ipv4", "203.0.113.5"}, {"ipv6", "2001:db8::2"}}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("got %v", got)
	}
	r := settings.Rule{Countries: []string{"DE"}, CIDRs: []string{"203.0.113.0/24"}}
	got = Suggest(r, v4, v6, "DE")
	if len(got) != 1 || got[0] != want[2] {
		t.Fatalf("already allowed values proposed: %v", got)
	}
	if got := Suggest(settings.Rule{}, netip.Addr{}, netip.Addr{}, ""); len(got) != 0 {
		t.Fatalf("no tunnel values, got %v", got)
	}
}

func TestCIDRNeedsTwoAnswers(t *testing.T) {
	r := settings.Rule{CIDRs: []string{"185.12.40.0/24"}}
	if v := Evaluate(r, obs(4, "185.12.40.17")); v != "unknown" {
		t.Errorf("one allowed answer = %s", v)
	}
	if v := Evaluate(r, obs(4, "185.12.40.17", "185.12.40.18")); v != "ok" {
		t.Errorf("two allowed answers = %s", v)
	}
	if v := Evaluate(r, obs(4, "185.12.40.17", "185.12.41.9")); v != "bad" {
		t.Errorf("one outside = %s", v)
	}
}

func TestTunnelOnlyNeedsTwoAnswers(t *testing.T) {
	r := settings.Rule{TunnelOnly: true}
	exit := []netip.Addr{netip.MustParseAddr("203.0.113.5")}
	o := obs(4, "203.0.113.5")
	o.TunnelUp, o.TunnelExit, o.TunnelCountry = true, exit, "DE"
	if v := Evaluate(r, o); v != "unknown" {
		t.Errorf("one answer = %s", v)
	}
	o = obs(4, "203.0.113.5", "203.0.113.5")
	o.TunnelUp, o.TunnelExit, o.TunnelCountry = true, exit, "DE"
	if v := Evaluate(r, o); v != "ok" {
		t.Errorf("two answers = %s", v)
	}
}

func TestSingleTraceDecides(t *testing.T) {
	r := settings.Rule{CIDRs: []string{"185.12.40.0/24"}}
	o := obs(4, "185.12.40.17")
	o.Single = true
	if v := Evaluate(r, o); v != "ok" {
		t.Errorf("one allowed = %s", v)
	}
	o = obs(4, "185.12.41.9")
	o.Single = true
	if v := Evaluate(r, o); v != "bad" {
		t.Errorf("one outside = %s", v)
	}
	o = obs(4)
	o.Single = true
	if v := Evaluate(r, o); v != "unknown" {
		t.Errorf("none = %s", v)
	}
}
