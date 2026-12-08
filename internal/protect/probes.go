package protect

import (
	"context"
	"net/netip"

	"github.com/ArtikGenius/zatvor/internal/probe"
)

// ProbeSet is the outside world of the manager's checks. Each call is one
// probe; the manager tags results with its own generations.
type ProbeSet interface {
	// IP asks the IP-check services of family through p (probe.IP: the full
	// 10 s window, late answers count; P1).
	IP(ctx context.Context, p PathSpec, family int, gen uint64) probe.Result
	// Trace is the route trace of host through p.
	Trace(ctx context.Context, p PathSpec, host string, gen uint64) probe.TraceResult
	// Resolver is the whoami resolver check (a warning only, D5).
	Resolver(ctx context.Context, gen uint64) probe.DNSResult
	// TimeZone is the country of the Windows time zone, "" when unknown.
	TimeZone() string
	// Country maps an address to its ISO country, "" when unknown.
	Country(netip.Addr) string
	// SystemProxyURL is the system proxy for an HTTPS URL, "" for direct.
	SystemProxyURL() string
	// Proxied reports whether every IPv6 check of p leaves through a proxy
	// (probe.ProxiedIPv6, T9-5).
	Proxied(ctx context.Context, p PathSpec) bool
}

// Probes is the real ProbeSet over package probe.
type Probes struct {
	// CountryOf maps an address to its country (the engine's geo table).
	CountryOf func(netip.Addr) string
	// Load prepares CountryOf (the deferred geo table); it is called before
	// every IP probe, off the manager's lock, and must be idempotent.
	Load func()
}

// path builds the probe.Path of p. SystemProxy is built afresh for every
// probe, so a changed proxy setting shows at once (carry 10).
func (Probes) path(p PathSpec) probe.Path {
	switch p.Kind {
	case PathEnv:
		return probe.EnvProxy(p.URL)
	case PathDirect:
		return probe.Direct()
	}
	return probe.SystemProxy()
}

func (r Probes) IP(ctx context.Context, p PathSpec, family int, gen uint64) probe.Result {
	if r.Load != nil {
		r.Load()
	}
	svcs := probe.IPv4Services
	if family == 6 {
		svcs = probe.IPv6Services
	}
	return probe.IP(ctx, r.path(p), family, svcs, gen)
}

func (r Probes) Trace(ctx context.Context, p PathSpec, host string, gen uint64) probe.TraceResult {
	return probe.Trace(ctx, r.path(p), host, gen)
}

func (Probes) Resolver(ctx context.Context, gen uint64) probe.DNSResult {
	return probe.Resolver(ctx, gen)
}

func (Probes) TimeZone() string { return probe.TimeZoneCountry() }

func (r Probes) Country(a netip.Addr) string {
	if r.CountryOf == nil {
		return ""
	}
	return r.CountryOf(a)
}

// Proxied: every IPv6 service the IPv6 probe asks goes through a proxy on
// p (a bypass entry for any of them makes it false).
func (r Probes) Proxied(ctx context.Context, p PathSpec) bool {
	return r.path(p).ProxiedAll(ctx, probe.IPv6Services)
}

func (Probes) SystemProxyURL() string {
	u, err := probe.SystemProxy().ProxyFor("https://api.ipify.org")
	if err != nil || u == nil {
		return ""
	}
	return u.String()
}
