package protect

import (
	"time"

	"github.com/ArtikGenius/zatvor/internal/settings"
)

// Cadences (spec §7.3, §7.4; constraints).
const (
	scanFast = 250 * time.Millisecond // any group not ok
	scanSlow = 2 * time.Second        // all groups ok (or idle, paused, off)

	ipEveryTunnel = 60 * time.Second // our tunnel mode: the tunnel check period
	ipEveryOnly   = 5 * time.Second  // protection-only: the IP check period
	routeEvery    = 2 * time.Minute  // route trace, plus at once on events

	// scopedEvery is the least time between two scoped rounds of one group
	// (a run's address checks), like the trouble cadence.
	scopedEvery = 2 * time.Second

	// wakeFloor is the least sleep of the loop, so a pending request can
	// never make it spin.
	wakeFloor = 50 * time.Millisecond

	troubleFast    = 2 * time.Second  // trouble: probes every 2 s ...
	troubleFastFor = time.Minute      // ... for the first minute ...
	troubleSlow    = 10 * time.Second // ... then every 10 s (K24)

	dnsEvery    = 10 * time.Minute // whoami A query at most this often (K23)
	bypassEvery = 5 * time.Second  // TCP table read for the bypass view (D4)
)

// scanEvery is the process scan period.
func scanEvery(anyNotOK bool) time.Duration {
	if anyNotOK {
		return scanFast
	}
	return scanSlow
}

// probeEvery is the period of the IP check: the mode's own while all is ok,
// the trouble cadence while any group is not ok (troubleSince is when that
// began).
func probeEvery(mode string, trouble bool, troubleSince, now time.Time) time.Duration {
	if trouble {
		if now.Sub(troubleSince) < troubleFastFor {
			return troubleFast
		}
		return troubleSlow
	}
	if mode == settings.ModeProtectionOnly {
		return ipEveryOnly
	}
	return ipEveryTunnel
}

// earliest returns the earliest non-zero time of ts, or far when none.
func earliest(far time.Time, ts ...time.Time) time.Time {
	out := far
	for _, t := range ts {
		if !t.IsZero() && t.Before(out) {
			out = t
		}
	}
	return out
}
