package probe

import (
	"context"
	"net"
	"net/netip"
	"time"
)

// DNSResult is one resolver identity probe. Status is ok when the answer was
// an address, unknown otherwise; never bad (judging the address is the
// caller's job).
type DNSResult struct {
	Gen      uint64
	At       time.Time
	Resolver netip.Addr
	Status   Status
}

// lookupWhoami is replaced in tests.
var lookupWhoami = func(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", "whoami.akamai.net")
	var out []string
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out, err
}

// Resolver does one A query of whoami.akamai.net through the system
// resolver; the answer is the address the authoritative server saw the
// query come from, that is the resolver actually in use. Never a TXT query.
func Resolver(ctx context.Context, gen uint64) DNSResult {
	res := DNSResult{Gen: gen, Status: StatusUnknown}
	ips, err := lookupWhoami(ctx)
	res.At = time.Now()
	if err != nil {
		return res
	}
	for _, s := range ips {
		if a, err := netip.ParseAddr(s); err == nil && a.Is4() {
			res.Resolver, res.Status = a, StatusOK
			return res
		}
	}
	return res
}
