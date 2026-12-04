package probe

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

// v4OnlyProxy is a local HTTP forward proxy whose upstream has no IPv6:
// the IPv4 services answer, an IPv6 one gets 502, or (CONNECT) 200 and a
// close, as Xray's mixed inbound does.
func v4OnlyProxy(t *testing.T, mode string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				host := req.Host
				switch {
				case strings.HasPrefix(host, "v4"):
					io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 11\r\nConnection: close\r\n\r\n203.0.113.9")
				case mode == "502":
					io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
				case req.Method == http.MethodConnect:
					io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n") // then close
				}
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestIPv6ThroughIPv4OnlyProxyIsNone (T9-5): over a proxy without IPv6
// egress the raw IPv6 probe is unknown with no answers (502, or 200 and a
// close); with IPv4 ok on the same proxied path that is none.
func TestIPv6ThroughIPv4OnlyProxyIsNone(t *testing.T) {
	ctx := context.Background()
	v4 := []string{"http://v4a.test/", "http://v4b.test/", "http://v4c.test/"}
	for _, tc := range []struct{ mode, scheme string }{{"502", "http"}, {"502", "https"}, {"close", "https"}} {
		p := EnvProxy(v4OnlyProxy(t, tc.mode))
		v6svc := []string{tc.scheme + "://v6a.test/", tc.scheme + "://v6b.test/", tc.scheme + "://v6c.test/"}
		r4 := IP(ctx, p, 4, v4, 1)
		r6 := IP(ctx, p, 6, v6svc, 1)
		if r4.Status != StatusOK || r6.Status != StatusUnknown || len(r6.Answers) != 0 {
			t.Fatalf("%s %s: raw v4 %s, v6 %s with %d answers", tc.mode, tc.scheme, r4.Status, r6.Status, len(r6.Answers))
		}
		if !p.Proxied(ctx, v6svc[0]) {
			t.Fatalf("%s: an env proxy path is not proxied", tc.mode)
		}
		if got := ProxiedIPv6(r4, r6, p.Proxied(ctx, v6svc[0])).Status; got != StatusNone {
			t.Fatalf("%s %s: IPv6 %s, want none", tc.mode, tc.scheme, got)
		}
	}
}

// TestProxiedIPv6KeepsUnknown: on a direct path, or with IPv4 not ok, an
// IPv6 probe without answers stays unknown; answers are never touched.
func TestProxiedIPv6KeepsUnknown(t *testing.T) {
	ctx := context.Background()
	if Direct().Proxied(ctx, IPv6Services[0]) {
		t.Fatal("the direct path is proxied")
	}
	flaky := FromDialer(func(context.Context, string, string) (net.Conn, error) {
		return nil, io.ErrUnexpectedEOF // a route, and failures
	})
	if !flaky.Proxied(ctx, IPv6Services[0]) {
		t.Fatal("a dialer path is not proxied")
	}
	ok4 := Result{Status: StatusOK}
	unk6 := Result{Status: StatusUnknown}
	if got := ProxiedIPv6(ok4, unk6, false).Status; got != StatusUnknown {
		t.Fatalf("direct: %s, want unknown", got)
	}
	if got := ProxiedIPv6(Result{Status: StatusUnknown}, unk6, true).Status; got != StatusUnknown {
		t.Fatalf("IPv4 not ok: %s, want unknown", got)
	}
	one := Result{Status: StatusUnknown, Answers: make([]rules.Answer, 1)}
	if got := ProxiedIPv6(ok4, one, true).Status; got != StatusUnknown {
		t.Fatalf("one IPv6 answer: %s, want unknown (evaluated)", got)
	}
	bad := EnvProxy("::not a url")
	if bad.Proxied(ctx, IPv6Services[0]) {
		t.Fatal("an unusable proxy counts as proxied")
	}
}

// TestProxiedAllCoversEveryIPv6Service: a bypass entry for one IPv6
// service host makes the path not proxied for the IPv6 check.
func TestProxiedAllCoversEveryIPv6Service(t *testing.T) {
	ctx := context.Background()
	all := systemProxyPath(&fakeWinHTTP{cfg: ieConfig{Proxy: "p.test:8080"}})
	if !all.ProxiedAll(ctx, IPv6Services) {
		t.Fatal("a system proxy for every host is not proxied")
	}
	some := systemProxyPath(&fakeWinHTTP{cfg: ieConfig{Proxy: "p.test:8080", Bypass: "*.icanhazip.com"}})
	if !some.Proxied(ctx, IPv6Services[0]) || some.ProxiedAll(ctx, IPv6Services) {
		t.Fatal("a bypassed IPv6 service host still counts as proxied")
	}
	if Direct().ProxiedAll(ctx, IPv6Services) || all.ProxiedAll(ctx, nil) {
		t.Fatal("direct or an empty list counts as proxied")
	}
}
