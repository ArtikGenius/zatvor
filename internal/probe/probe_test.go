package probe

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// rig is one test server answering by Host header, reached through a fake
// SOCKS-style dialer that ignores the requested address.
type rig struct {
	srv   *httptest.Server
	conns atomic.Int32
	h     map[string]http.HandlerFunc
	mu    sync.Mutex
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{h: map[string]http.HandlerFunc{}}
	r.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		h := r.h[q.Host]
		r.mu.Unlock()
		if h == nil {
			http.NotFound(w, q)
			return
		}
		h(w, q)
	}))
	r.srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			r.conns.Add(1)
		}
	}
	r.srv.Start()
	t.Cleanup(r.srv.Close)
	return r
}

func (r *rig) answer(host, body string, delay time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.h[host] = func(w http.ResponseWriter, q *http.Request) {
		time.Sleep(delay)
		io.WriteString(w, body)
	}
}

func (r *rig) path() Path {
	return FromDialer(func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", r.srv.Listener.Addr().String())
	})
}

func svcs(hosts ...string) []string {
	var o []string
	for _, h := range hosts {
		o = append(o, "http://"+h+"/")
	}
	return o
}

func TestIPWaitsForLateAnswer(t *testing.T) {
	r := newRig(t)
	r.answer("a.test", "203.0.113.9\n", 10*time.Millisecond)
	r.answer("b.test", "203.0.113.9\n", 10*time.Millisecond)
	r.answer("c.test", "198.51.100.4\n", 700*time.Millisecond)
	res := IP(context.Background(), r.path(), 4, svcs("a.test", "b.test", "c.test"), 7)
	if len(res.Answers) != 3 {
		t.Fatalf("answers = %+v, want all three (K15)", res.Answers)
	}
	if res.Gen != 7 || res.At.IsZero() {
		t.Fatalf("gen/at = %d %v", res.Gen, res.At)
	}
	if res.Status != StatusOK {
		t.Fatalf("status = %s", res.Status)
	}
}

func TestIPFirstAgreeReturnsEarly(t *testing.T) {
	r := newRig(t)
	r.answer("a.test", "203.0.113.9", 10*time.Millisecond)
	r.answer("b.test", "203.0.113.9", 10*time.Millisecond)
	r.answer("c.test", "198.51.100.4", 1500*time.Millisecond)
	start := time.Now()
	res := IPFirstAgree(context.Background(), r.path(), 4, svcs("a.test", "b.test", "c.test"), 3)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v, want well before the slow service", d)
	}
	if res.Status != StatusOK || len(res.Answers) != 2 || res.Gen != 3 {
		t.Fatalf("res = %+v", res)
	}
}

func TestIPStatuses(t *testing.T) {
	r := newRig(t)
	r.answer("a.test", "203.0.113.9", 0)
	r.answer("b.test", "198.51.100.4", 0)
	r.answer("v6.test", "2001:db8::1", 0)
	r.answer("junk.test", "<html>portal</html>", 0)
	cases := []struct {
		name string
		s    []string
		want Status
	}{
		{"disagreeing answers are still only reachability", svcs("a.test", "b.test"), StatusOK},
		{"one answer", svcs("a.test", "junk.test"), StatusUnknown},
		{"other family ignored", svcs("a.test", "v6.test"), StatusUnknown},
		{"404", svcs("nope.test", "nope2.test"), StatusUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IP(context.Background(), r.path(), 4, tc.s, 0).Status; got != tc.want {
				t.Fatalf("status = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestIPFreshClientNoKeepAlive(t *testing.T) {
	r := newRig(t)
	r.answer("a.test", "203.0.113.9", 0)
	p := r.path()
	IP(context.Background(), p, 4, svcs("a.test"), 1)
	IP(context.Background(), p, 4, svcs("a.test"), 2)
	if n := r.conns.Load(); n != 2 {
		t.Fatalf("connections = %d, want 2 (no reuse)", n)
	}
	// Two services of one probe do not share a connection either.
	r.conns.Store(0)
	r.answer("b.test", "203.0.113.9", 0)
	IP(context.Background(), p, 4, svcs("a.test", "b.test"), 3)
	if n := r.conns.Load(); n != 2 {
		t.Fatalf("connections = %d, want 2", n)
	}
}

func TestIPv6None(t *testing.T) {
	v4only := FromDialer(func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}
	})
	res := IP(context.Background(), v4only, 6, IPv6Services, 1)
	if res.Status != StatusNone {
		t.Fatalf("status = %s, want none", res.Status)
	}
	// A reachable-but-failing path (timeout style error) is unknown, not none.
	flaky := FromDialer(func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("connection reset")
	})
	if got := IP(context.Background(), flaky, 6, IPv6Services, 1).Status; got != StatusUnknown {
		t.Fatalf("flaky status = %s, want unknown", got)
	}
	// A path that says it has no route of the family is none as well.
	p := flaky
	p.routes = func(_ context.Context, f int) bool { return f != 6 }
	if got := IP(context.Background(), p, 6, IPv6Services, 1).Status; got != StatusNone {
		t.Fatalf("no-route status = %s, want none", got)
	}
}

func TestServiceLists(t *testing.T) {
	if strings.Join(IPv4Services, ",") != "https://api.ipify.org,https://ipv4.icanhazip.com,https://v4.ident.me" {
		t.Errorf("IPv4Services = %v", IPv4Services)
	}
	if strings.Join(IPv6Services, ",") != "https://api6.ipify.org,https://ipv6.icanhazip.com,https://v6.ident.me" {
		t.Errorf("IPv6Services = %v", IPv6Services)
	}
}

func TestTraceParse(t *testing.T) {
	r := newRig(t)
	r.mu.Lock()
	r.h["ok.test"] = func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/cdn-cgi/trace" {
			http.NotFound(w, q)
			return
		}
		io.WriteString(w, "fl=1\nip=185.12.40.17\nloc=NL\nwarp=off\n")
	}
	r.h["noip.test"] = func(w http.ResponseWriter, q *http.Request) { io.WriteString(w, "loc=NL\n") }
	r.h["noloc.test"] = func(w http.ResponseWriter, q *http.Request) { io.WriteString(w, "ip=185.12.40.17\n") }
	r.h["badip.test"] = func(w http.ResponseWriter, q *http.Request) { io.WriteString(w, "ip=junk\nloc=NL\n") }
	r.mu.Unlock()
	p := r.path()
	got := traceURL(context.Background(), p, "http://ok.test/cdn-cgi/trace", 5)
	if got.Status != StatusOK || got.IP.String() != "185.12.40.17" || got.Loc != "NL" || got.Gen != 5 || got.At.IsZero() {
		t.Fatalf("ok: %+v", got)
	}
	for _, h := range []string{"gone.test", "noip.test", "noloc.test", "badip.test"} {
		g := traceURL(context.Background(), p, "http://"+h+"/cdn-cgi/trace", 1)
		if g.Status != StatusUnknown {
			t.Errorf("%s: status = %s, want unknown (never bad)", h, g.Status)
		}
	}
}

func TestRetryOnce(t *testing.T) {
	var waited []time.Duration
	old := retryAfter
	retryAfter = func(d time.Duration) <-chan time.Time {
		waited = append(waited, d)
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	defer func() { retryAfter = old }()

	calls := 0
	res := WithRetry(context.Background(), func() Result {
		calls++
		if calls == 1 {
			return Result{Status: StatusUnknown}
		}
		return Result{Status: StatusOK}
	})
	if res.Status != StatusOK || calls != 2 || len(waited) != 1 || waited[0] != 2*time.Second {
		t.Fatalf("res=%s calls=%d waited=%v", res.Status, calls, waited)
	}
	calls, waited = 0, nil
	WithRetry(context.Background(), func() Result { calls++; return Result{Status: StatusOK} })
	if calls != 1 || len(waited) != 0 {
		t.Fatalf("ok result retried: %d %v", calls, waited)
	}
	calls = 0
	res = WithRetry(context.Background(), func() Result { calls++; return Result{Status: StatusUnknown} })
	if calls != 2 || res.Status != StatusUnknown {
		t.Fatalf("calls=%d res=%s, want exactly one retry", calls, res.Status)
	}
}

func TestTimeZoneTable(t *testing.T) {
	for k, want := range map[string]string{
		"Russian Standard Time":   "RU",
		"W. Europe Standard Time": "DE",
		"No Such Standard Time":   "",
		"":                        "",
	} {
		if got := countryOfWindowsZone(k); got != want {
			t.Errorf("%q -> %q, want %q", k, got, want)
		}
	}
}

func TestResolverStatuses(t *testing.T) {
	old := lookupWhoami
	defer func() { lookupWhoami = old }()
	lookupWhoami = func(context.Context) ([]string, error) { return []string{"203.0.113.53"}, nil }
	if r := Resolver(context.Background(), 9); r.Status != StatusOK || r.Resolver.String() != "203.0.113.53" || r.Gen != 9 {
		t.Fatalf("%+v", r)
	}
	lookupWhoami = func(context.Context) ([]string, error) { return nil, fmt.Errorf("nxdomain") }
	if r := Resolver(context.Background(), 9); r.Status != StatusUnknown || r.Resolver.IsValid() {
		t.Fatalf("%+v", r)
	}
}

// Status is reachability only: A, A and a late dissenting B stay ok here and
// rules.Evaluate alone turns the dissent into bad.
func TestIPNeverBad(t *testing.T) {
	r := newRig(t)
	r.answer("a.test", "203.0.113.9", 0)
	r.answer("a2.test", "203.0.113.9", 0)
	r.answer("b.test", "198.51.100.4", 300*time.Millisecond)
	res := IP(context.Background(), r.path(), 4, svcs("a.test", "a2.test", "b.test"), 1)
	if res.Status != StatusOK || len(res.Answers) != 3 {
		t.Fatalf("%+v", res)
	}
}

func TestNoneOnlyForIPv6(t *testing.T) {
	down := FromDialer(func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}
	})
	if got := IP(context.Background(), down, 4, IPv4Services, 1).Status; got != StatusUnknown {
		t.Fatalf("family 4 outage = %s, want unknown", got)
	}
	// IPv6 with IPv4 also down is an outage, not "no IPv6".
	p := down
	p.routes = func(context.Context, int) bool { return false }
	if got := IP(context.Background(), p, 6, IPv6Services, 1).Status; got != StatusUnknown {
		t.Fatalf("both down = %s, want unknown", got)
	}
}

func TestUnreachableByType(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		family int
		want   bool
	}{
		{"enetunreach", &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}, 6, true},
		{"wsa net unreachable", &net.OpError{Op: "dial", Err: syscall.Errno(10051)}, 6, true},
		{"localized text only", fmt.Errorf("недоступной сети"), 6, false},
		{"no AAAA v6", &net.DNSError{Err: "no such host", IsNotFound: true}, 6, true},
		{"no A v4", &net.DNSError{Err: "no such host", IsNotFound: true}, 4, false},
		{"socks net unreachable", &net.OpError{Op: "socks connect", Err: fmt.Errorf("network unreachable")}, 6, true},
		{"socks general", &net.OpError{Op: "socks connect", Err: fmt.Errorf("general SOCKS server failure")}, 6, false},
		{"refused", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, 6, false},
	}
	for _, tc := range cases {
		if got := unreachable(tc.err, tc.family); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A proxy lookup that never returns must not hold the probe past its window.
func TestIPSlowProxyLookupBounded(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	w := &slowWinHTTP{block: block}
	p := systemProxyPath(w)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := IP(ctx, p, 4, IPv4Services, 1)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
	if res.Status != StatusUnknown || len(res.Answers) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestSocksEntryIsAProxy(t *testing.T) {
	u, err := pickProxy("socks=k.test:3", "https")
	if err != nil || u == nil || u.Scheme != "socks5" || u.Host != "k.test:3" {
		t.Fatalf("%v %v", u, err)
	}
	if u, _ := pickProxy("https=s.test:2;socks=k.test:3", "https"); u == nil || u.Host != "s.test:2" {
		t.Fatalf("scheme entry first: %v", u)
	}
}

func TestZeroPathIsDirect(t *testing.T) {
	var p Path
	if !p.isDirect() {
		t.Fatal("zero Path is not direct")
	}
}

func TestNonePositiveENETUNREACH(t *testing.T) {
	down := FromDialer(func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}
	})
	down.routes = func(context.Context, int) bool { return true } // IPv4 route present
	if got := IP(context.Background(), down, 6, IPv6Services, 1).Status; got != StatusNone {
		t.Fatalf("status = %s, want none", got)
	}
}

// Family 6 through a system proxy whose lookup hangs: the whole probe,
// route check included, stays within the caller's context.
func TestIPv6SlowProxyLookupBounded(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	p := systemProxyPath(&slowWinHTTP{block: block})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := IP(ctx, p, 6, IPv6Services, 1)
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("took %v, want within the caller's 300 ms plus slack", d)
	}
	if res.Status != StatusUnknown {
		t.Fatalf("status = %s, want unknown", res.Status)
	}
}
