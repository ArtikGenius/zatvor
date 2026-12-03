package probe

import (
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

// systemProxyPath builds a Path that follows the system proxy setting as of
// now: the IE config is read once here (a probe calls SystemProxy afresh
// each time) and every URL is resolved by WinHTTP, so a PAC file or
// auto-detection is honoured per URL.
func systemProxyPath(w winHTTP) Path {
	cfg, cfgErr := w.IEConfig()
	return Path{proxy: func(req *http.Request) (*url.URL, error) {
		if cfgErr != nil {
			return nil, cfgErr
		}
		return resolveProxy(w, cfg, req.URL)
	}}
}

func resolveProxy(w winHTTP, cfg ieConfig, u *url.URL) (*url.URL, error) {
	list, have := cfg.Proxy, false
	if cfg.AutoDetect || cfg.AutoConfigURL != "" {
		if l, err := w.ProxyForURL(u.String(), cfg); err == nil {
			list, have = l, true
		}
		// On failure fall back to the static setting, as browsers do.
	}
	if !have && bypassed(cfg.Bypass, u.Hostname()) {
		return nil, nil
	}
	return pickProxy(list, u.Scheme)
}

// pickProxy chooses the proxy for scheme from a WinHTTP proxy list; nil for
// direct.
func pickProxy(list, scheme string) (*url.URL, error) {
	for _, entry := range strings.FieldsFunc(list, func(r rune) bool { return r == ';' || r == ' ' }) {
		key, val := "", entry
		if k, v, ok := strings.Cut(entry, "="); ok {
			key, val = strings.ToLower(k), v
		}
		if key != "" && key != scheme {
			continue // another scheme's entry, or socks=
		}
		if val == "" {
			continue
		}
		if !strings.Contains(val, "://") {
			val = "http://" + val
		}
		pu, err := url.Parse(val)
		if err != nil || pu.Host == "" {
			return nil, errors.New("probe: bad system proxy entry")
		}
		return pu, nil
	}
	return nil, nil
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
