//go:build !windows

package probe

import "net/http"

// SystemProxy follows the process environment (HTTP_PROXY, HTTPS_PROXY,
// NO_PROXY) off Windows, per URL.
func SystemProxy() Path { return Path{proxy: http.ProxyFromEnvironment} }
