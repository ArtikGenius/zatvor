package probe

import (
	"context"
	"net/netip"
	"strings"
	"time"
)

// TraceResult is one route trace. Status is ok when the host named both the
// address and the country, unknown otherwise. It is never bad: a trace has
// one source, and whether it is allowed is rules.Evaluate's call
// (Observation.Single).
type TraceResult struct {
	Gen    uint64
	At     time.Time
	IP     netip.Addr
	Loc    string
	Status Status
}

// Trace asks https://<host>/cdn-cgi/trace for the address and country the
// host sees on the path.
func Trace(ctx context.Context, p Path, host string, gen uint64) TraceResult {
	return traceURL(ctx, p, "https://"+host+"/cdn-cgi/trace", gen)
}

func traceURL(ctx context.Context, p Path, rawURL string, gen uint64) TraceResult {
	res := TraceResult{Gen: gen, Status: StatusUnknown}
	code, body, err := p.get(ctx, 0, rawURL, 4096)
	res.At = time.Now()
	if err != nil || code != 200 {
		return res
	}
	var ip netip.Addr
	var loc string
	for _, line := range strings.Split(string(body), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		switch {
		case !ok:
		case k == "ip":
			if a, err := netip.ParseAddr(v); err == nil && a.Zone() == "" {
				ip = a.Unmap()
			}
		case k == "loc":
			loc = strings.ToUpper(v)
		}
	}
	if !ip.IsValid() || loc == "" {
		return res
	}
	res.IP, res.Loc, res.Status = ip, loc, StatusOK
	return res
}
