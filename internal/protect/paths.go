package protect

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// PathKind is how an app reaches the network, and so how its probe goes.
type PathKind string

const (
	PathSystem PathKind = "system" // the system proxy setting (WinHTTP)
	PathEnv    PathKind = "env"    // an HTTPS_PROXY the app reads
	PathDirect PathKind = "direct" // no proxy
)

// PathSpec names a probe path. URL is the proxy of PathEnv.
type PathSpec struct {
	Kind PathKind
	URL  string
}

// appPath is the path of one app. A catalog app says its own ("system" or
// "env"); a user's own app follows the system proxy, which is what a
// Windows app without proxy options of its own does. fallback is the path
// of an env app that names no proxy of its own (envPath).
func appPath(ref settings.AppRef, cat map[string]catalog.App, home string, env func(string) string, fallback PathSpec) PathSpec {
	if ref.Catalog != "" {
		if a, ok := cat[ref.Catalog]; ok && a.Proxy == "env" {
			return envPath(a.ID, home, env, fallback)
		}
	}
	return PathSpec{Kind: PathSystem}
}

// envPath is the proxy an "env" app uses (K28): for Claude Code the
// env.HTTPS_PROXY of ~/.claude/settings.json, else HTTPS_PROXY of the
// user's environment, else fallback: in protection-only mode direct (no
// proxy at all); in our tunnel mode the dev-tools inbound, which the shell
// blocks and wrappers of Zatvor hand to these tools, or the system path
// when its port is not known (final review C1; spec §7.3 "the same inbound
// and routing the app itself uses"). The file is only read, on every call,
// so a change the user makes shows at the next probe.
func envPath(appID, home string, env func(string) string, fallback PathSpec) PathSpec {
	if appID == "claude-code" && home != "" {
		if u := claudeSettingsProxy(filepath.Join(home, ".claude", "settings.json")); u != "" {
			return PathSpec{Kind: PathEnv, URL: u}
		}
	}
	if env != nil {
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
			if u := usableProxy(env(k)); u != "" {
				return PathSpec{Kind: PathEnv, URL: u}
			}
		}
	}
	return fallback
}

// claudeSettingsProxy reads env.HTTPS_PROXY (or https_proxy) of Claude
// Code's settings file; "" when absent or unreadable. Read only.
func claudeSettingsProxy(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 1<<20 {
		return ""
	}
	var doc struct {
		Env map[string]any `json:"env"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return ""
	}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		if s, ok := doc.Env[k].(string); ok {
			if u := usableProxy(s); u != "" {
				return u
			}
		}
	}
	return ""
}

// usableProxy trims v and accepts a URL with a host; a bare host:port is
// taken as http, as curl and Node do.
func usableProxy(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if !strings.Contains(v, "://") {
		v = "http://" + v
	}
	if u, err := url.Parse(v); err != nil || u.Host == "" {
		return ""
	}
	return v
}

// isLoopbackProxy reports whether a proxy URL names this machine.
func isLoopbackProxy(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}
