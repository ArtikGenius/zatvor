package engine

import (
	"net/netip"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

// TestToCheckCountsAgreeingServices: the UI says "N of M services agree".
func TestToCheckCountsAgreeingServices(t *testing.T) {
	a, b := netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("203.0.113.6")
	ans := func(addrs ...netip.Addr) probe.Result {
		r := probe.Result{}
		for _, x := range addrs {
			r.Answers = append(r.Answers, rules.Answer{Service: "s", Addr: x})
		}
		return r
	}
	if got := toCheck(ans(a, a, a), 4); got.Status != OK || got.Agree != 3 || got.Total != 3 {
		t.Fatalf("3 of 3: %+v", got)
	}
	if got := toCheck(ans(a, b, a), 4); got.Status != OK || got.Agree != 2 || got.Total != 3 {
		t.Fatalf("2 of 3: %+v", got)
	}
	if got := toCheck(ans(a, b), 4); got.Status != Bad || got.Agree != 0 || got.Total != 0 {
		t.Fatalf("disagreement: %+v", got)
	}
}
