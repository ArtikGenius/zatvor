package probe

import (
	"errors"
	"testing"
)

type fakeWinHTTP struct {
	cfg    ieConfig
	pac    string // answer of ProxyForURL
	pacErr error
	asked  int
}

func (f *fakeWinHTTP) IEConfig() (ieConfig, error) { return f.cfg, nil }
func (f *fakeWinHTTP) ProxyForURL(string, ieConfig) (string, error) {
	f.asked++
	return f.pac, f.pacErr
}

func TestSystemProxyResolution(t *testing.T) {
	cases := []struct {
		name string
		f    fakeWinHTTP
		want string // proxy host, "" for direct
	}{
		{"direct", fakeWinHTTP{}, ""},
		{"static bare", fakeWinHTTP{cfg: ieConfig{Proxy: "p.test:8080"}}, "p.test:8080"},
		{"static per scheme", fakeWinHTTP{cfg: ieConfig{Proxy: "http=h.test:1;https=s.test:2;socks=k.test:3"}}, "s.test:2"},
		{"socks only is socks5", fakeWinHTTP{cfg: ieConfig{Proxy: "socks=k.test:3"}}, "k.test:3"},
		{"bypass local", fakeWinHTTP{cfg: ieConfig{Proxy: "p.test:8080", Bypass: "<local>;*.ipify.org"}}, ""},
		{"pac wins", fakeWinHTTP{cfg: ieConfig{AutoDetect: true, Proxy: "p.test:8080"}, pac: "pac.test:9"}, "pac.test:9"},
		{"pac says direct", fakeWinHTTP{cfg: ieConfig{AutoDetect: true, Proxy: "p.test:8080"}}, ""},
		{"pac fails, static", fakeWinHTTP{cfg: ieConfig{AutoConfigURL: "http://x/pac", Proxy: "p.test:8080"}, pacErr: errors.New("x")}, "p.test:8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := systemProxyPath(&tc.f).ProxyFor("https://api.ipify.org")
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if u != nil {
				got = u.Host
			}
			if got != tc.want {
				t.Fatalf("proxy = %q, want %q", got, tc.want)
			}
		})
	}
}

// slowWinHTTP never answers a PAC lookup until released.
type slowWinHTTP struct{ block chan struct{} }

func (s *slowWinHTTP) IEConfig() (ieConfig, error) { return ieConfig{AutoDetect: true}, nil }
func (s *slowWinHTTP) ProxyForURL(string, ieConfig) (string, error) {
	<-s.block
	return "", nil
}
