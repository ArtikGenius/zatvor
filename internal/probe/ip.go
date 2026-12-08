package probe

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

// Public IP-check services, HTTPS, three independent operators per family.
var (
	IPv4Services = []string{"https://api.ipify.org", "https://ipv4.icanhazip.com", "https://v4.ident.me"}
	IPv6Services = []string{"https://api6.ipify.org", "https://ipv6.icanhazip.com", "https://v6.ident.me"}
)

const maxIPBody = 256

// Result is one exit-address probe of one family. Gen is the caller's
// network generation, carried unchanged.
//
// Status is reachability only: ok when at least two answers of the family
// arrived (their values are not compared), unknown otherwise, none for
// family 6 when no answer came, every failure says "no route"/"no AAAA" and
// IPv4 is reachable on the same path. It is never bad. Whether the
// addresses are allowed, and whether they agree, is decided only by
// rules.Evaluate over Answers (a late dissenting answer makes it bad there).
type Result struct {
	Gen     uint64
	At      time.Time
	Answers []rules.Answer
	Status  Status
}

// IP asks every service of services for the exit address, in parallel, each
// through its own fresh client, and waits for all of them, up to 10 s: late
// answers count (K15). Answers of the other family are dropped.
func IP(ctx context.Context, p Path, family int, services []string, gen uint64) Result {
	return ask(ctx, p, family, services, gen, false)
}

// IPFirstAgree is IP that returns as soon as two services agree on one
// address, so it may hold fewer Answers. For the tunnel check, where connect
// must stay fast; protection decisions use IP.
func IPFirstAgree(ctx context.Context, p Path, family int, services []string, gen uint64) Result {
	return ask(ctx, p, family, services, gen, true)
}

// ProxiedIPv6 is the IPv6 result of a path that goes through a proxy
// (T9-5). With IPv4 ok on that path and no IPv6 answer, the proxy has no
// IPv6 egress (an HTTP proxy then answers 502, or 200 and closes, which is
// not a recognised "unreachable"), and the app's IPv6 goes through the same
// proxy: nothing can leave by IPv6, so it is none. A direct path keeps its
// result, where none comes from the OS route check; so does a path whose
// IPv4 is not ok.
func ProxiedIPv6(v4, v6 Result, proxied bool) Result {
	if proxied && v4.Status == StatusOK && v6.Status == StatusUnknown && len(v6.Answers) == 0 {
		v6.Status = StatusNone
	}
	return v6
}

// routeCheckLimit bounds the route check made after the answers are in.
const routeCheckLimit = 2 * time.Second

type reply struct {
	addr netip.Addr
	err  error
}

func ask(parent context.Context, p Path, family int, services []string, gen uint64, early bool) Result {
	ctx, cancel := context.WithTimeout(parent, window)
	defer cancel()
	type item struct {
		svc string
		reply
	}
	ch := make(chan item, len(services)) // buffered: a stopped collector leaks nothing
	for _, svc := range services {
		go func() {
			a, err := askOne(ctx, p, family, svc)
			ch <- item{svc, reply{a, err}}
		}()
	}
	var answers []rules.Answer
	votes := map[netip.Addr]int{}
	failed, unreach := 0, 0
collect:
	for range services {
		select {
		case <-ctx.Done():
			break collect // what arrived by the end of the window counts
		case r := <-ch:
			if r.err != nil || !r.addr.IsValid() {
				failed++
				if unreachable(r.err, family) {
					unreach++
				}
				continue
			}
			answers = append(answers, rules.Answer{Service: r.svc, Addr: r.addr})
			votes[r.addr]++
			if early && votes[r.addr] >= 2 {
				break collect
			}
		}
	}
	res := Result{Gen: gen, At: time.Now(), Answers: answers, Status: StatusUnknown}
	if len(answers) >= 2 {
		res.Status = StatusOK
	}
	if family == 6 && len(answers) == 0 && len(services) > 0 {
		// The route check runs under the caller's context (the probe window
		// is spent by now) with its own short bound.
		rctx, rcancel := context.WithTimeout(parent, routeCheckLimit)
		defer rcancel()
		if ((failed > 0 && unreach == failed) || !p.hasRoute(rctx, 6)) && p.hasRoute(rctx, 4) {
			res.Status = StatusNone
		}
	}
	return res
}

// askOne returns the address service saw; an answer of the other family is
// an error-free invalid address (no answer).
func askOne(ctx context.Context, p Path, family int, svc string) (netip.Addr, error) {
	code, body, err := p.get(ctx, family, svc, maxIPBody)
	if err != nil {
		return netip.Addr{}, err
	}
	if code != 200 {
		return netip.Addr{}, nil
	}
	a, err := netip.ParseAddr(strings.TrimSpace(string(body)))
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, nil
	}
	a = a.Unmap()
	if (family == 4) != a.Is4() {
		return netip.Addr{}, nil
	}
	return a, nil
}

// retryAfter is the clock of WithRetry, replaced in tests.
var retryAfter = time.After

// WithRetry runs f and, when the result is unknown, once more after 2 s
// (K18: a network that has just come up needs a moment).
func WithRetry(ctx context.Context, f func() Result) Result {
	return WithRetryAfter(ctx, retryAfter, f)
}

// WithRetryAfter is WithRetry with the caller's timer (a fake clock in
// tests).
func WithRetryAfter(ctx context.Context, after func(time.Duration) <-chan time.Time, f func() Result) Result {
	res := f()
	if res.Status != StatusUnknown {
		return res
	}
	select {
	case <-ctx.Done():
		return res
	case <-after(2 * time.Second):
	}
	return f()
}
