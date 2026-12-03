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
// Status is the reachability view over Answers of the probed family:
// ok when at least two answers name the same address, bad when at least two
// answers exist and none two agree, unknown otherwise, none when the family
// is not available on the path. It is not an allow decision: that is made
// by rules.Evaluate over Answers, where answers in the same allowed country
// agree even with different addresses.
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

type reply struct {
	addr netip.Addr
	err  error
}

func ask(ctx context.Context, p Path, family int, services []string, gen uint64, early bool) Result {
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	ch := make(chan struct {
		svc string
		reply
	}, len(services))
	for _, svc := range services {
		go func() {
			a, err := askOne(ctx, p, family, svc)
			ch <- struct {
				svc string
				reply
			}{svc, reply{a, err}}
		}()
	}
	var answers []rules.Answer
	votes := map[netip.Addr]int{}
	failed, unreach := 0, 0
	for range services {
		r := <-ch
		if r.err != nil || !r.addr.IsValid() {
			failed++
			if unreachable(r.err) {
				unreach++
			}
			continue
		}
		answers = append(answers, rules.Answer{Service: r.svc, Addr: r.addr})
		votes[r.addr]++
		if early && votes[r.addr] >= 2 {
			break
		}
	}
	res := Result{Gen: gen, At: time.Now(), Answers: answers}
	res.Status = statusOf(answers, votes)
	if len(answers) == 0 && len(services) > 0 &&
		((failed > 0 && unreach == failed) || !p.hasRoute(family)) {
		res.Status = StatusNone
	}
	return res
}

func statusOf(answers []rules.Answer, votes map[netip.Addr]int) Status {
	for _, n := range votes {
		if n >= 2 {
			return StatusOK
		}
	}
	if len(answers) >= 2 {
		return StatusBad
	}
	return StatusUnknown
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
	res := f()
	if res.Status != StatusUnknown {
		return res
	}
	select {
	case <-ctx.Done():
		return res
	case <-retryAfter(2 * time.Second):
	}
	return f()
}
