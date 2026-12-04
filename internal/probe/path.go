// Package probe holds the probes that decide whether traffic really leaves
// through the tunnel: the exit address per family, the Cloudflare route
// trace, the DNS resolver in use and the Windows time zone country. A probe
// reaches the network through a Path and never changes any system setting.
package probe

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/proxy"
)

// Status is the probe's reachability view of one result. It is not an allow
// decision: whether an exit address is allowed for an app group is decided
// only by rules.Evaluate over the Answers.
//
//	ok       enough answers arrived (IP: at least two, values not compared)
//	unknown  too little came back to say anything; never counts as ok
//	none     IPv6 only: no IPv6 on this path while IPv4 works ("IPv6 нет")
//
// StatusBad exists for callers that fold their own agreement check into the
// same type (the engine's connect check); probe itself never returns it.
type Status string

const (
	StatusOK      Status = "ok"
	StatusBad     Status = "bad"
	StatusUnknown Status = "unknown"
	StatusNone    Status = "none"
)

// Dialer opens a connection; it is the shape of an http.Transport DialContext.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// Path is how a probe reaches the network. The zero value is Direct(): no
// proxy, the address family forced at dial time and a route check by the OS.
// Every request of a probe builds its own transport from the Path, so no
// connection is shared between services or probes.
type Path struct {
	dial   Dialer
	proxy  func(*http.Request) (*url.URL, error)
	routes func(ctx context.Context, family int) bool // nil: Direct asks the OS, others assume a route
}

// isDirect reports a path with neither dialer nor proxy.
func (p Path) isDirect() bool { return p.dial == nil && p.proxy == nil }

// Via reaches the network through a SOCKS5 server (our probe inbound or the
// mixed inbound). Host names are resolved by the server, not locally.
func Via(socksAddr, user, pass string) Path {
	var auth *proxy.Auth
	if user != "" || pass != "" {
		auth = &proxy.Auth{User: user, Password: pass}
	}
	return Path{dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		d, err := proxy.SOCKS5("tcp", socksAddr, auth, proxy.Direct)
		if err != nil {
			return nil, err
		}
		cd, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("probe: socks dialer has no context support")
		}
		return cd.DialContext(ctx, network, addr)
	}}
}

// FromDialer reaches the network through dial (for instance an already
// authenticated probe inbound dialer of the engine).
func FromDialer(dial Dialer) Path { return Path{dial: dial} }

// EnvProxy reaches the network through the proxy at proxyURL (http, https or
// socks5 scheme), typically a value the caller read from HTTPS_PROXY. An
// unusable URL makes every request fail, so a probe reports unknown.
func EnvProxy(proxyURL string) Path {
	u, err := url.Parse(proxyURL)
	if err != nil || u.Host == "" {
		return Path{proxy: func(*http.Request) (*url.URL, error) {
			return nil, errors.New("probe: bad proxy URL")
		}}
	}
	return Path{proxy: func(*http.Request) (*url.URL, error) { return u, nil }}
}

// Direct reaches the network with the system's own routing, no proxy.
func Direct() Path {
	return Path{}
}

// ProxyFor returns the proxy the path would use for rawURL, nil for none.
func (p Path) ProxyFor(rawURL string) (*url.URL, error) {
	if p.proxy == nil {
		return nil, nil
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return p.proxy(req)
}

// Proxied reports whether a request to rawURL leaves through a proxy on
// this path: a dialer (SOCKS, an inbound), or a proxy the setting resolves
// to for rawURL. A proxy that cannot be resolved counts as not proxied.
func (p Path) Proxied(ctx context.Context, rawURL string) bool {
	if p.dial != nil {
		return true
	}
	if p.proxy == nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return false
	}
	u, err := p.proxy(req)
	return err == nil && u != nil
}

// ProxiedAll reports whether requests to every URL of urls leave through a
// proxy on this path (a bypass or PAC entry that sends one of them direct
// makes it false). An empty list is not proxied.
func (p Path) ProxiedAll(ctx context.Context, urls []string) bool {
	for _, u := range urls {
		if !p.Proxied(ctx, u) {
			return false
		}
	}
	return len(urls) > 0
}

// hasRoute reports whether the path says it can reach family (4 or 6).
func (p Path) hasRoute(ctx context.Context, family int) bool {
	if p.routes != nil {
		return p.routes(ctx, family)
	}
	return !p.isDirect() || directRoute(family)
}

// directRoute asks the OS routing table by connecting a UDP socket, which
// sends no packet.
func directRoute(family int) bool {
	network, addr := "udp4", "8.8.8.8:53"
	if family == 6 {
		network, addr = "udp6", "[2001:4860:4860::8888]:53"
	}
	c, err := net.Dial(network, addr)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// transport builds a fresh single-use transport: no keep-alive, no reuse.
func (p Path) transport(family int) *http.Transport {
	tr := &http.Transport{
		Proxy:               p.proxy,
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: window,
	}
	switch {
	case p.dial != nil:
		tr.DialContext = p.dial
	case p.isDirect() && (family == 4 || family == 6):
		network := "tcp" + string(rune('0'+family))
		var d net.Dialer
		tr.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
			return d.DialContext(ctx, network, addr)
		}
	}
	return tr
}

const window = 10 * time.Second // every probe request's own limit

// get does one GET through a fresh client and returns the status and at most
// max bytes of body (over max: an error).
func (p Path) get(ctx context.Context, family int, rawURL string, max int) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	tr := p.transport(family)
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(max)+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(b) > max {
		return resp.StatusCode, nil, errors.New("probe: answer too long")
	}
	return resp.StatusCode, b, nil
}

// unreachable reports whether err says, by type and code and never by
// text (messages are localized), that the path has no route of the family:
// a network or host unreachable socket error, a SOCKS5 "network unreachable"
// or "host unreachable" reply (the library gives those as fixed strings), or,
// for IPv6, a name that has no AAAA record (the IPv6 services are v6 only).
func unreachable(err error, family int) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ENETUNREACH, syscall.EHOSTUNREACH,
			10051, 10065: // WSAENETUNREACH, WSAEHOSTUNREACH
			return true
		}
	}
	var dns *net.DNSError
	if family == 6 && errors.As(err, &dns) && dns.IsNotFound {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && strings.HasPrefix(op.Op, "socks") && op.Err != nil {
		switch op.Err.Error() {
		case "network unreachable", "host unreachable":
			return true
		}
	}
	return false
}
