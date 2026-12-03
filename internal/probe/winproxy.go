package probe

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// ieConfig is the per-user Internet Options proxy setting as WinHTTP reports
// it (WINHTTP_CURRENT_USER_IE_PROXY_CONFIG).
type ieConfig struct {
	AutoDetect    bool
	AutoConfigURL string
	Proxy         string // "host:port" or "http=host:port;https=host:port"
	Bypass        string // ";"-separated patterns, "<local>"
}

// winHTTP is the seam over the read-only WinHTTP calls, so tests can fake
// the system. Nothing in it writes a setting.
type winHTTP interface {
	// IEConfig is WinHttpGetIEProxyConfigForCurrentUser.
	IEConfig() (ieConfig, error)
	// ProxyForURL is WinHttpGetProxyForUrl with auto-detect and/or the PAC
	// URL of cfg; it returns a proxy list in the same syntax as ieConfig.Proxy
	// ("" with a nil error means direct).
	ProxyForURL(rawURL string, cfg ieConfig) (string, error)
}

// systemProxyPath builds a Path that follows the system proxy setting. The
// IE config is read inside the proxy function, for every request, so the
// setting is re-read by every probe whoever holds the Path. Every URL is
// resolved by WinHTTP (PAC and auto-detect honoured) under the request's
// context: a lookup that outlives the probe window is an error, never
// direct.
func systemProxyPath(w winHTTP) Path {
	return Path{
		proxy: func(req *http.Request) (*url.URL, error) {
			cfg, err := w.IEConfig()
			if err != nil {
				return nil, err
			}
			return resolveProxy(req.Context(), w, cfg, req.URL)
		},
		// With a proxy the family's route is the proxy's business; when the
		// system setting resolves to direct, ask the OS routing table.
		routes: func(family int) bool {
			u := IPv4Services[0]
			if family == 6 {
				u = IPv6Services[0]
			}
			pu, err := url.Parse(u)
			if err != nil {
				return true
			}
			ctx, cancel := context.WithTimeout(context.Background(), window)
			defer cancel()
			cfg, err := w.IEConfig()
			if err != nil {
				return true
			}
			if px, err := resolveProxy(ctx, w, cfg, pu); err != nil || px != nil {
				return true
			}
			return directRoute(family)
		},
	}
}

type proxyAnswer struct {
	list string
	err  error
}

func resolveProxy(ctx context.Context, w winHTTP, cfg ieConfig, u *url.URL) (*url.URL, error) {
	list, have := cfg.Proxy, false
	if cfg.AutoDetect || cfg.AutoConfigURL != "" {
		ch := make(chan proxyAnswer, 1)
		go func() {
			l, err := w.ProxyForURL(u.String(), cfg)
			ch <- proxyAnswer{l, err}
		}()
		select {
		case <-ctx.Done():
			return nil, ctx.Err() // a lookup that timed out is never direct
		case a := <-ch:
			if a.err == nil {
				list, have = a.list, true
			} else if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// On another failure fall back to the static setting, as browsers do.
		}
	}
	if !have && bypassed(cfg.Bypass, u.Hostname()) {
		return nil, nil
	}
	return pickProxy(list, u.Scheme)
}

// pickProxy chooses the proxy for scheme from a WinHTTP proxy list: an entry
// of the scheme or a bare one first, else a socks= entry, used as a SOCKS5
// proxy as browsers do; nil for direct.
func pickProxy(list, scheme string) (*url.URL, error) {
	var socks string
	for _, entry := range strings.FieldsFunc(list, func(r rune) bool { return r == ';' || r == ' ' }) {
		key, val := "", entry
		if k, v, ok := strings.Cut(entry, "="); ok {
			key, val = strings.ToLower(k), v
		}
		if val == "" {
			continue
		}
		if key == "socks" {
			if socks == "" {
				socks = val
			}
			continue
		}
		if key != "" && key != scheme {
			continue
		}
		return parseProxy(val, "http")
	}
	if socks != "" {
		return parseProxy(socks, "socks5")
	}
	return nil, nil
}

func parseProxy(val, defScheme string) (*url.URL, error) {
	if !strings.Contains(val, "://") {
		val = defScheme + "://" + val
	}
	pu, err := url.Parse(val)
	if err != nil || pu.Host == "" {
		return nil, errors.New("probe: bad system proxy entry")
	}
	return pu, nil
}

// bypassed reports whether host matches the bypass list.
func bypassed(list, host string) bool {
	host = strings.ToLower(host)
	for _, pat := range strings.FieldsFunc(strings.ToLower(list), func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
		if pat == "<local>" {
			if !strings.Contains(host, ".") {
				return true
			}
			continue
		}
		if ok, _ := path.Match(pat, host); ok {
			return true
		}
	}
	return false
}
