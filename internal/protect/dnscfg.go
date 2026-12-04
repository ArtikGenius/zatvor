package protect

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

// DNS config analysis (D5). From the Xray config that runs now it tells,
// for each protected service domain, whether the domain is resolved
// through the proxy outbound: either it is routed to a proxy outbound by
// name (the server at the other end resolves it), or Xray resolves it
// itself through a DNS server whose queries are routed to a proxy
// outbound. Bad means the name is resolved outside the proxy path (the
// system resolver, a "+local" server, a server routed direct, or the
// domain itself routed to a freedom outbound). Anything the analysis
// cannot decide from the file alone (geosite and geoip lists, sniffed
// protocols, users, balancers over mixed outbounds) is unknown, which is
// shown but never a freeze reason: only a bad answer freezes.
//
// The config holds secrets; it is only parsed here, never logged or
// returned.

type xConfig struct {
	Routing struct {
		DomainStrategy string           `json:"domainStrategy"`
		Rules          []map[string]any `json:"rules"`
		Balancers      []struct {
			Tag      string   `json:"tag"`
			Selector []string `json:"selector"`
		} `json:"balancers"`
	} `json:"routing"`
	DNS *struct {
		Tag     string `json:"tag"`
		Servers []any  `json:"servers"`
	} `json:"dns"`
	Outbounds []struct {
		Tag      string `json:"tag"`
		Protocol string `json:"protocol"`
	} `json:"outbounds"`
	Inbounds []struct {
		Tag  string `json:"tag"`
		Port any    `json:"port"`
	} `json:"inbounds"`
}

type tri int

const (
	no tri = iota
	maybe
	yes
)

// outbound kinds
const (
	kProxy   = "proxy"
	kDirect  = "direct"
	kBlock   = "block"
	kUnknown = "unknown"
)

// routeCtx is one connection as the router sees it.
type routeCtx struct {
	domain  string
	ip      netip.Addr
	inbound string
	network string
	port    int
}

// dnsAnalysis is a parsed config.
type dnsAnalysis struct {
	c xConfig
}

func parseConfig(cfg []byte) (*dnsAnalysis, bool) {
	var a dnsAnalysis
	if len(cfg) == 0 || json.Unmarshal(cfg, &a.c) != nil {
		return nil, false
	}
	return &a, true
}

// InboundTag returns the tag of the inbound listening on port, or "".
func (a *dnsAnalysis) inboundTag(port int) string {
	for _, in := range a.c.Inbounds {
		if portOf(in.Port) == port && port != 0 {
			return in.Tag
		}
	}
	return ""
}

func portOf(v any) int {
	switch p := v.(type) {
	case float64:
		return int(p)
	case string:
		n, _ := strconv.Atoi(p)
		return n
	}
	return 0
}

// AnalyzeDNS decides, for each domain, how traffic from inbound to it is
// resolved under cfg (see the package comment above). The overall verdict
// is bad if any domain is bad, else unknown if any is unknown, else ok. No
// domains, or a config that cannot be parsed, is unknown.
func AnalyzeDNS(cfg []byte, inbound string, domains []string) (rules.Verdict, map[string]rules.Verdict) {
	a, ok := parseConfig(cfg)
	per := map[string]rules.Verdict{}
	if !ok || len(domains) == 0 {
		for _, d := range domains {
			per[d] = rules.Unknown
		}
		return rules.Unknown, per
	}
	return a.analyze(inbound, domains)
}

func (a *dnsAnalysis) analyze(inbound string, domains []string) (rules.Verdict, map[string]rules.Verdict) {
	per := map[string]rules.Verdict{}
	all := rules.OK
	for _, d := range domains {
		v := a.domain(inbound, strings.ToLower(strings.TrimSpace(d)))
		per[d] = v
		switch {
		case v == rules.Bad:
			all = rules.Bad
		case v == rules.Unknown && all == rules.OK:
			all = rules.Unknown
		}
	}
	if len(domains) == 0 {
		all = rules.Unknown
	}
	return all, per
}

func verdictOfKind(k string) rules.Verdict {
	switch k {
	case kProxy, kBlock: // blocked traffic resolves nothing anywhere
		return rules.OK
	case kDirect:
		return rules.Bad
	}
	return rules.Unknown
}

func (a *dnsAnalysis) domain(inbound, d string) rules.Verdict {
	x := routeCtx{domain: d, inbound: inbound, network: "tcp", port: 443}
	strategy := strings.ToLower(a.c.Routing.DomainStrategy)
	for _, r := range a.c.Routing.Rules {
		if strategy == "ipondemand" {
			if _, hasIP := r["ip"]; hasIP {
				return a.resolve(d) // resolved at the first IP rule
			}
		}
		switch matchRule(r, x) {
		case yes:
			return verdictOfKind(a.targetKind(r))
		case maybe:
			return rules.Unknown
		}
	}
	if strategy == "ipifnonmatch" || strategy == "ipondemand" {
		return a.resolve(d)
	}
	return verdictOfKind(a.defaultKind())
}

// resolve is how Xray's own DNS module would reach a server for d.
func (a *dnsAnalysis) resolve(d string) rules.Verdict {
	if a.c.DNS == nil || len(a.c.DNS.Servers) == 0 {
		return rules.Bad // the built-in default is the system resolver
	}
	type server struct {
		addr, tag string
		domains   []string
		skip      bool
	}
	var list []server
	for _, s := range a.c.DNS.Servers {
		switch v := s.(type) {
		case string:
			list = append(list, server{addr: v})
		case map[string]any:
			sv := server{addr: str(v["address"]), tag: str(v["tag"]), domains: strs(v["domains"])}
			if b, ok := v["skipFallback"].(bool); ok {
				sv.skip = b
			}
			list = append(list, sv)
		default:
			return rules.Unknown
		}
	}
	var first *server
	for i := range list {
		if len(list[i].domains) == 0 {
			continue
		}
		switch matchDomains(list[i].domains, d) {
		case yes:
			if first == nil {
				first = &list[i]
			}
		case maybe:
			if first == nil {
				return rules.Unknown
			}
		}
	}
	if first == nil {
		for i := range list {
			if !list[i].skip {
				first = &list[i]
				break
			}
		}
	}
	if first == nil {
		return rules.Unknown
	}
	tag := first.tag
	if tag == "" {
		tag = a.c.DNS.Tag
	}
	return a.serverVerdict(first.addr, tag)
}

func (a *dnsAnalysis) serverVerdict(addr, tag string) rules.Verdict {
	addr = strings.TrimSpace(strings.ToLower(addr))
	switch {
	case addr == "localhost":
		return rules.Bad
	case addr == "fakedns":
		return rules.OK
	case strings.Contains(addr, "+local://"):
		return rules.Bad
	}
	network, port, host := "udp", 53, addr
	if scheme, rest, ok := strings.Cut(addr, "://"); ok {
		host = rest
		switch scheme {
		case "https", "h2c":
			network, port = "tcp", 443
		case "tcp":
			network = "tcp"
		case "quic":
			port = 853
		default:
			return rules.Unknown
		}
	}
	if i := strings.IndexAny(host, "/"); i >= 0 {
		host = host[:i]
	}
	if ap, err := netip.ParseAddrPort(host); err == nil {
		host, port = ap.Addr().String(), int(ap.Port())
	} else if h, p, ok := strings.Cut(host, ":"); ok && !strings.Contains(p, ":") {
		if n, err := strconv.Atoi(p); err == nil {
			host, port = h, n
		}
	}
	x := routeCtx{inbound: tag, network: network, port: port}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		x.ip = ip
	} else {
		x.domain = host
	}
	for _, r := range a.c.Routing.Rules {
		switch matchRule(r, x) {
		case yes:
			return verdictOfKind(a.targetKind(r))
		case maybe:
			return rules.Unknown
		}
	}
	if x.ip.IsValid() {
		return verdictOfKind(a.defaultKind())
	}
	// A server named by host name may need its own resolution; only an
	// AsIs router decides it here.
	if s := strings.ToLower(a.c.Routing.DomainStrategy); s == "" || s == "asis" {
		return verdictOfKind(a.defaultKind())
	}
	return rules.Unknown
}

func (a *dnsAnalysis) defaultKind() string {
	if len(a.c.Outbounds) == 0 {
		return kUnknown
	}
	return a.kindOf(a.c.Outbounds[0].Tag)
}

func (a *dnsAnalysis) kindOf(tag string) string {
	for _, o := range a.c.Outbounds {
		if o.Tag == tag {
			switch strings.ToLower(o.Protocol) {
			case "freedom":
				return kDirect
			case "blackhole":
				return kBlock
			case "dns", "loopback", "":
				return kUnknown
			}
			return kProxy
		}
	}
	return kUnknown
}

func (a *dnsAnalysis) targetKind(r map[string]any) string {
	if t := str(r["outboundTag"]); t != "" {
		return a.kindOf(t)
	}
	bt := str(r["balancerTag"])
	for _, b := range a.c.Routing.Balancers {
		if b.Tag != bt {
			continue
		}
		kind := ""
		for _, o := range a.c.Outbounds {
			for _, sel := range b.Selector {
				if strings.HasPrefix(o.Tag, sel) {
					k := a.kindOf(o.Tag)
					if kind != "" && k != kind {
						return kUnknown
					}
					kind = k
				}
			}
		}
		if kind == "" {
			return kUnknown
		}
		return kind
	}
	return kUnknown
}

// ruleKeysIgnored are rule fields that are not conditions.
var ruleKeysIgnored = map[string]bool{"type": true, "outboundTag": true, "balancerTag": true, "ruleTag": true}

// matchRule evaluates every condition of a routing rule against x.
func matchRule(r map[string]any, x routeCtx) tri {
	res := yes
	conds := 0
	for k, v := range r {
		if ruleKeysIgnored[k] {
			continue
		}
		conds++
		var t tri
		switch k {
		case "domain", "domains":
			if x.domain == "" {
				t = no
			} else {
				t = matchDomains(strs(v), x.domain)
			}
		case "ip":
			t = matchIPs(strs(v), x.ip)
		case "network":
			t = no
			for _, n := range strings.Split(str(v), ",") {
				if strings.TrimSpace(strings.ToLower(n)) == x.network {
					t = yes
				}
			}
		case "port":
			t = matchPort(v, x.port)
		case "inboundTag":
			t = no
			for _, tag := range strs(v) {
				if tag == x.inbound && x.inbound != "" {
					t = yes
				}
			}
		default: // source, user, protocol, attrs, process, ...: not decidable here
			t = maybe
		}
		if t < res {
			res = t
		}
	}
	if conds == 0 {
		return no // Xray rejects a rule without conditions
	}
	return res
}

func matchDomains(list []string, d string) tri {
	res := no
	for _, e := range list {
		e = strings.ToLower(strings.TrimSpace(e))
		var t tri
		switch {
		case strings.HasPrefix(e, "full:"):
			t = b2t(d == e[5:])
		case strings.HasPrefix(e, "domain:"):
			s := e[7:]
			t = b2t(d == s || strings.HasSuffix(d, "."+s))
		case strings.HasPrefix(e, "keyword:"):
			t = b2t(strings.Contains(d, e[8:]))
		case strings.HasPrefix(e, "regexp:"):
			re, err := regexp.Compile(e[7:])
			if err != nil {
				t = maybe
			} else {
				t = b2t(re.MatchString(d))
			}
		case strings.HasPrefix(e, "geosite:"), strings.HasPrefix(e, "ext:"), strings.HasPrefix(e, "dotless:"):
			t = maybe
		default:
			t = b2t(e != "" && strings.Contains(d, e))
		}
		if t > res {
			res = t
		}
		if res == yes {
			return yes
		}
	}
	return res
}

func matchIPs(list []string, ip netip.Addr) tri {
	if !ip.IsValid() {
		return no
	}
	res := no
	for _, e := range list {
		e = strings.ToLower(strings.TrimSpace(e))
		var t tri
		switch {
		case e == "geoip:private":
			t = b2t(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified())
		case strings.HasPrefix(e, "geoip:"), strings.HasPrefix(e, "ext:"):
			t = maybe
		default:
			if p, err := netip.ParsePrefix(e); err == nil {
				t = b2t(p.Contains(ip))
			} else if a, err := netip.ParseAddr(e); err == nil {
				t = b2t(a == ip)
			} else {
				t = maybe
			}
		}
		if t > res {
			res = t
		}
	}
	return res
}

func matchPort(v any, port int) tri {
	switch p := v.(type) {
	case float64:
		return b2t(int(p) == port)
	case string:
		for _, part := range strings.Split(p, ",") {
			part = strings.TrimSpace(part)
			lo, hi, isRange := strings.Cut(part, "-")
			a, err1 := strconv.Atoi(strings.TrimSpace(lo))
			b := a
			var err2 error
			if isRange {
				b, err2 = strconv.Atoi(strings.TrimSpace(hi))
			}
			if err1 != nil || err2 != nil {
				return maybe
			}
			if port >= a && port <= b {
				return yes
			}
		}
		return no
	}
	return maybe
}

func b2t(b bool) tri {
	if b {
		return yes
	}
	return no
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func strs(v any) []string {
	switch l := v.(type) {
	case string:
		return []string{l}
	case []any:
		out := make([]string, 0, len(l))
		for _, e := range l {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
