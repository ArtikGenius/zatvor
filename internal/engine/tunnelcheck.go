package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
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
	IPv6Status Status `json:"ipv6_status,omitempty"`
	// Agree and Total are the family's answers that name the winning address
	// and all its answers ("3 of 3 services agree"); the family 4 ones, and 0
	// without an answer. A check that returned early has fewer answers.
	Agree int       `json:"agree,omitempty"`
	Total int       `json:"total,omitempty"`
	At    time.Time `json:"at"`
	Gen   uint64    `json:"gen"`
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
			res.Total = len(r.Answers)
			for _, b := range r.Answers {
				if b.Addr == a.Addr {
					res.Agree++
				}
			}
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

// Volume probe (D6): a tunnel that answers small requests may still stall
// under real traffic, so after every connect and recovery 128 KiB are
// fetched through the probe inbound.
const (
	// VolumeURL serves exactly VolumeBytes bytes.
	VolumeURL     = "https://speed.cloudflare.com/__down?bytes=131072"
	VolumeBytes   = 131072
	VolumeTimeout = 15 * time.Second
)

// DefaultVolume is the default Deps.Volume: GET VolumeURL through dial and
// read VolumeBytes bytes within VolumeTimeout.
func DefaultVolume(ctx context.Context, dial subfetch.Dialer) error {
	return volumeProbe(ctx, dial, VolumeURL, VolumeBytes, VolumeTimeout)
}

// volumeProbe fetches want bytes of url through dial within timeout, on a
// fresh client without keep-alive. A short or slow body is an error.
func volumeProbe(ctx context.Context, dial subfetch.Dialer, url string, want int64, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tr := &http.Transport{DialContext: dial, DisableKeepAlives: true, Proxy: nil}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("volume probe: HTTP status %d", resp.StatusCode)
	}
	n, err := io.CopyN(io.Discard, resp.Body, want)
	if err != nil {
		return fmt.Errorf("volume probe: %d of %d bytes: %w", n, want, err)
	}
	return nil
}
