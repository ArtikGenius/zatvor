package engine

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
)

// DefaultCheckServices are the public IP-check services of the tunnel
// check: HTTPS, none in .ru, three independent operators (spec R3.10).
var DefaultCheckServices = slices.Clone(probe.IPv4Services)

// Status is a tri-state check outcome. Only OK is good: the zero value and
// Unknown never count as OK (pitfall K13).
type Status string

const (
	Unknown Status = "unknown" // too few answers to decide
	OK      Status = "ok"      // two services agree on the exit address
	Bad     Status = "bad"     // services of one address family disagree
	None    Status = "none"    // IPv6Status only: the path has no IPv6
)

// CheckResult is one tunnel check. Family 4 decides Status; family 6 is
// reported apart in IPv6Status (empty when it was not checked). IPv4/IPv6
// hold the agreed exit address of that family, only when it is OK. Gen is the engine's network
// generation the check ran in.
type CheckResult struct {
	Status Status `json:"status"`
	IPv4   string `json:"ipv4,omitempty"`
	IPv6   string `json:"ipv6,omitempty"`
	// IPv6Status is the family 6 result: ok, bad, unknown or none (no IPv6
	// on the path); "" when no IPv6 service was asked. It never changes Status.
	IPv6Status Status    `json:"ipv6_status,omitempty"`
	At         time.Time `json:"at"`
	Gen        uint64    `json:"gen"`
}

// check6Timeout bounds the IPv6 part of the default checker, so a path whose
// IPv6 silently hangs cannot slow connect down.
const check6Timeout = 4 * time.Second

// TunnelCheck asks the family 4 services, in parallel and through dial (the
// authenticated probe inbound), for the exit address, via
// probe.IPFirstAgree. It is OK once two services name the same address, Bad
// when at least two answers exist and none two agree, and Unknown
// otherwise. It returns as soon as two services agree. Answers of the other
// family are ignored here.
func TunnelCheck(ctx context.Context, dial subfetch.Dialer, services []string) CheckResult {
	return toCheck(probe.IPFirstAgree(ctx, probe.FromDialer(probe.Dialer(dial)), 4, services, 0), 4)
}

// tunnelCheckBoth is TunnelCheck plus the IPv6 services, run in parallel.
func tunnelCheckBoth(ctx context.Context, dial subfetch.Dialer, svcs4, svcs6 []string) CheckResult {
	if len(svcs6) == 0 {
		return TunnelCheck(ctx, dial, svcs4)
	}
	var wg sync.WaitGroup
	var r6 CheckResult
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx6, cancel := context.WithTimeout(ctx, check6Timeout)
		defer cancel()
		r6 = toCheck(probe.IPFirstAgree(ctx6, probe.FromDialer(probe.Dialer(dial)), 6, svcs6, 0), 6)
	}()
	res := TunnelCheck(ctx, dial, svcs4)
	wg.Wait()
	res.IPv6, res.IPv6Status = r6.IPv6, r6.Status
	return res
}

// toCheck turns a probe result into the engine's connect-check view. The
// engine's own agreement check lives here, not in probe: OK when two answers
// name the same address (that address is reported), Bad when two or more
// answers exist and none two agree, Unknown otherwise; None only for family 6.
func toCheck(r probe.Result, family int) CheckResult {
	res := CheckResult{At: r.At, Status: Unknown}
	if r.Status == probe.StatusNone && family == 6 {
		res.Status = None
		return res
	}
	votes := map[netip.Addr]int{}
	for _, a := range r.Answers {
		votes[a.Addr]++
		if votes[a.Addr] < 2 {
			continue
		}
		res.Status = OK
		if family == 4 {
			res.IPv4 = a.Addr.String()
		} else {
			res.IPv6 = a.Addr.String()
		}
		return res
	}
	if len(r.Answers) >= 2 {
		res.Status = Bad
	}
	return res
}
