// Package rules decides, without any I/O, whether what outside services saw of
// an app's traffic satisfies a group's allow rule.
package rules

import (
	"net/netip"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/settings"
)

// Verdict is the tri-state result of a check. Unknown never becomes ok.
type Verdict string

const (
	OK      Verdict = "ok"
	Bad     Verdict = "bad"
	Unknown Verdict = "unknown"
)

// Answer is what one outside service saw as the traffic's source address.
type Answer struct {
	Service string
	Addr    netip.Addr
}

// Observation is the evidence for one address family.
type Observation struct {
	Family int // 4 or 6
	// Single marks a one-source observation (a route trace): one answer
	// decides. Otherwise ok needs at least two agreeing answers (spec 7.3).
	Single        bool
	Answers       []Answer
	TunnelUp      bool
	TunnelExit    []netip.Addr
	TunnelCountry string
	// Country maps an address to its upper-case ISO 3166 code, or "" when
	// unknown. Nil means every country is unknown.
	Country func(netip.Addr) string
}

// Suggestion is a value the UI may offer to add to a rule.
type Suggestion struct {
	Kind  string `json:"kind"` // "country", "ipv4" or "ipv6"
	Value string `json:"value"`
}

// Evaluate checks the answers of one family against r. A rule with nothing set
// is bad: it is never filled in automatically (K19). Every answer must be
// allowed, late ones included (K15); ok needs
// at least two answers unless the observation is Single; answers agree when
// they share an allowed country even with different addresses (K17). Answers of the other family are ignored
// (K20).
func Evaluate(r settings.Rule, obs Observation) Verdict {
	if !r.TunnelOnly && len(r.Countries) == 0 && len(r.CIDRs) == 0 {
		return Bad
	}
	if r.TunnelOnly && !obs.TunnelUp {
		return Bad
	}
	prefixes := parsePrefixes(r.CIDRs)
	var addrs []netip.Addr
	for _, a := range obs.Answers {
		ad := a.Addr.Unmap()
		if ad.IsValid() && familyOf(ad) == obs.Family {
			addrs = append(addrs, ad)
		}
	}
	if len(addrs) == 0 {
		return Unknown
	}
	verdict := OK
	for _, ad := range addrs {
		if inPrefixes(prefixes, ad) || (r.TunnelOnly && contains(obs.TunnelExit, ad)) {
			continue
		}
		c := ""
		if obs.Country != nil {
			c = strings.ToUpper(obs.Country(ad))
		}
		if c == "" {
			verdict = Unknown // cannot be judged; a later bad still wins
			continue
		}
		if hasCountry(r.Countries, c) || (r.TunnelOnly && c == strings.ToUpper(obs.TunnelCountry)) {
			continue
		}
		return Bad
	}
	if verdict == OK && !obs.Single && len(addrs) < 2 {
		return Unknown
	}
	return verdict
}

// Suggest proposes the tunnel's own exit values for r: its country and its
// addresses, each family separately. It never proposes anything else, so the
// user's home address cannot appear. Values r already allows are left out.
func Suggest(r settings.Rule, exitV4, exitV6 netip.Addr, country string) []Suggestion {
	var out []Suggestion
	country = strings.ToUpper(country)
	if country != "" && !hasCountry(r.Countries, country) {
		out = append(out, Suggestion{"country", country})
	}
	prefixes := parsePrefixes(r.CIDRs)
	if a := exitV4.Unmap(); a.IsValid() && a.Is4() && !inPrefixes(prefixes, a) {
		out = append(out, Suggestion{"ipv4", a.String()})
	}
	if a := exitV6; a.IsValid() && a.Is6() && !a.Is4In6() && !inPrefixes(prefixes, a) {
		out = append(out, Suggestion{"ipv6", a.String()})
	}
	return out
}

func familyOf(a netip.Addr) int {
	if a.Is4() {
		return 4
	}
	return 6
}

func parsePrefixes(cidrs []string) []netip.Prefix {
	var out []netip.Prefix
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(strings.TrimSpace(c)); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

// inPrefixes is family strict: a v4 prefix never contains a v6 address.
func inPrefixes(ps []netip.Prefix, a netip.Addr) bool {
	for _, p := range ps {
		if p.Addr().Is4() == a.Is4() && p.Contains(a) {
			return true
		}
	}
	return false
}

func contains(list []netip.Addr, a netip.Addr) bool {
	for _, x := range list {
		if x.Unmap() == a {
			return true
		}
	}
	return false
}

func hasCountry(list []string, c string) bool {
	for _, x := range list {
		if strings.EqualFold(strings.TrimSpace(x), c) {
			return true
		}
	}
	return false
}
