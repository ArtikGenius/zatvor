//go:build windows

package probe

import "testing"

func TestSystemProxyReadsEachTime(t *testing.T) {
	f := &fakeWinHTTP{cfg: ieConfig{Proxy: "http=proxy-a.test:3128;https=proxy-a.test:3128"}}
	old := sysWinHTTP
	sysWinHTTP = f
	defer func() { sysWinHTTP = old }()

	a, err := SystemProxy().ProxyFor("https://api.ipify.org")
	if err != nil || a == nil || a.Host != "proxy-a.test:3128" {
		t.Fatalf("first: %v %v", a, err)
	}
	f.cfg = ieConfig{Proxy: "proxy-b.test:8080"}
	b, err := SystemProxy().ProxyFor("https://api.ipify.org")
	if err != nil || b == nil || b.Host != "proxy-b.test:8080" {
		t.Fatalf("second: %v %v", b, err)
	}
}
