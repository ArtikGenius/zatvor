package subsvc

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
)

func fixture(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var se *Error
	if !errors.As(err, &se) || se.Code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

func manualSub(t *testing.T, e *env) profile.Subscription {
	t.Helper()
	subs, _ := e.st.Load()
	for _, s := range subs {
		if s.ID == ManualID {
			return s
		}
	}
	t.Fatal("no manual subscription")
	return profile.Subscription{}
}

type countFetcher struct {
	mu sync.Mutex
	n  int
}

func (c *countFetcher) Fetch(context.Context, subfetch.Request) (subfetch.Result, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return subfetch.Result{}, errors.New("no network in this test")
}

func TestImportURL(t *testing.T) {
	p := newProvider(t, nodeA+nodeB)
	e := newEnv(t, nil)
	res, err := e.svc.Import(context.Background(), "  "+p.URL+"/sub?token=abc \n", ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "subscription" || len(res.Subscription.Profiles) != 2 || res.Subscription.Manual {
		t.Fatalf("%+v", res)
	}
	if p.hits.Load() != 1 {
		t.Fatalf("fetches = %d, want 1", p.hits.Load())
	}
	if strings.Contains(res.Subscription.URL, "token") {
		t.Fatal("URL not reduced")
	}
}

func TestImportURLThroughTunnel(t *testing.T) {
	p := newProvider(t, nodeA)
	e := newEnv(t, nil)
	var dials atomic.Int32
	e.tun.dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, n, a)
	}
	e.tun.up.Store(true)
	if _, err := e.svc.Import(context.Background(), p.URL+"/s", ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	if dials.Load() != 1 || p.hits.Load() != 1 {
		t.Fatalf("dials=%d hits=%d", dials.Load(), p.hits.Load())
	}
}

func TestImportLinks(t *testing.T) {
	cf := &countFetcher{}
	e := newEnv(t, func(d *Deps) { d.Fetcher = cf })
	ctx := context.Background()

	res, err := e.svc.Import(ctx, nodeA, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "profiles" || res.Subscription.ID != ManualID || !res.Subscription.Manual || res.Subscription.Title != "" {
		t.Fatalf("%+v", res)
	}
	if len(res.Diff.Added) != 1 {
		t.Fatalf("diff %+v", res.Diff)
	}
	// Several links in base64 add to the same subscription; nodeA is not duplicated.
	b64 := base64.StdEncoding.EncodeToString([]byte(nodeA + nodeB + nodeC))
	res, err = e.svc.Import(ctx, b64, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diff.Added) != 2 || len(res.Diff.Changed) != 0 || len(res.Diff.Removed) != 0 {
		t.Fatalf("diff %+v", res.Diff)
	}
	m := manualSub(t, e)
	if len(m.Profiles) != 3 || !m.Manual || m.URL != "" {
		t.Fatalf("manual: %d profiles, %+v", len(m.Profiles), m.Manual)
	}
	// The same content again: unchanged.
	res, err = e.svc.Import(ctx, nodeB, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diff.Added)+len(res.Diff.Changed)+len(res.Diff.Removed) != 0 || len(manualSub(t, e).Profiles) != 3 {
		t.Fatalf("diff %+v", res.Diff)
	}
	// Xray JSON object and array.
	for _, f := range []string{"subs/object.json", "subs/array.json"} {
		if _, err := e.svc.Import(ctx, fixture(t, f), ImportOptions{}); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	before := len(manualSub(t, e).Profiles)
	if before < 4 {
		t.Fatalf("profiles = %d after JSON imports", before)
	}
	if _, err := e.svc.Import(ctx, fixture(t, "subs/object.json"), ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := len(manualSub(t, e).Profiles); got != before {
		t.Fatalf("JSON duplicated: %d -> %d", before, got)
	}
	if cf.n != 0 {
		t.Fatal("import fetched")
	}
}

func TestManualNeverFetched(t *testing.T) {
	cf := &countFetcher{}
	e := newEnv(t, func(d *Deps) { d.Fetcher = cf })
	if _, err := e.svc.Import(context.Background(), nodeA, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	e.tun.up.Store(true)
	e.clk.advance(100 * 24 * time.Hour)
	e.svc.runDue(context.Background())
	if cf.n != 0 {
		t.Fatalf("scheduler fetched the manual subscription %d times", cf.n)
	}
	for _, trig := range []Trigger{User, Start, Scheduled} {
		_, err := e.svc.Update(context.Background(), ManualID, trig)
		wantCode(t, err, CodeManualSubscription)
	}
	if cf.n != 0 {
		t.Fatal("Update fetched")
	}
	if err := e.svc.Remove(ManualID); err != nil {
		t.Fatal(err)
	}
	if subs, _ := e.st.Load(); len(subs) != 0 {
		t.Fatalf("subs left: %d", len(subs))
	}
}

func TestImportHappRouting(t *testing.T) {
	p := newProvider(t, nodeA)
	e := newEnv(t, nil)
	sub := e.seed(t, p.URL+"/s", 0)
	ctx := context.Background()
	link := strings.TrimSpace(fixture(t, "fixtures/happ-routing-link.txt"))

	_, err := e.svc.Import(ctx, link, ImportOptions{})
	wantCode(t, err, CodeRoutingNeedsSubscription)
	_, err = e.svc.Import(ctx, link, ImportOptions{Subscription: "nope"})
	wantCode(t, err, CodeNotFound)

	res, err := e.svc.Import(ctx, link, ImportOptions{Subscription: sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "happ-routing" || res.Subscription.ID != sub.ID {
		t.Fatalf("%+v", res)
	}
	subs, _ := e.st.Load()
	if subs[0].HappRouting == nil || subs[0].HappRouting.Name != "Example RU-direct" {
		t.Fatalf("HappRouting = %+v", subs[0].HappRouting)
	}
	// JSON form replaces it, and Edit(happ) now selects it.
	js := strings.Replace(fixture(t, "fixtures/happ-routing.json"), "Example RU-direct", "Second", 1)
	if _, err := e.svc.Import(ctx, js, ImportOptions{Subscription: sub.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Edit(sub.ID, EditRequest{Routing: &profile.Source{Kind: profile.SourceHapp}}); err != nil {
		t.Fatal(err)
	}
	subs, _ = e.st.Load()
	if rs := subs[0].Profiles[0].RoutingSource; rs.Happ == nil || rs.Happ.Name != "Second" {
		t.Fatalf("source %+v", rs)
	}
}

func TestImportRefusals(t *testing.T) {
	var logs []string
	var mu sync.Mutex
	e := newEnv(t, func(d *Deps) {
		d.Logf = func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }
	})
	const secret = "S3CR3T-pass-0000"
	cases := []struct{ name, text, code string }{
		{"encrypted", "happ://crypt4/" + secret, CodeEncryptedNotSupported},
		{"clash", "port: 7890\nproxies:\n  - name: a\n    type: ss\n    password: " + secret + "\n", CodeClashNotSupported},
		{"garbage", "hello " + secret + " world", CodeUnrecognized},
		{"unknown-scheme", "foo://" + secret, CodeUnrecognized},
		{"bad-json", `{"x": "` + secret + `"}`, CodeUnrecognized},
		{"empty", "  \n\t ", CodeBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.svc.Import(context.Background(), c.text, ImportOptions{})
			wantCode(t, err, c.code)
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error holds the input: %v", err)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(strings.Join(logs, "\n"), secret) {
		t.Fatal("log holds the input")
	}
	if subs, _ := e.st.Load(); len(subs) != 0 {
		t.Fatal("a refusal created a subscription")
	}
}

func TestImportValidates(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.BuildCheck = func(p profile.Profile) error {
			if p.Name == "beta" {
				return errors.New("schema")
			}
			return nil
		}
	})
	ctx := context.Background()
	if _, err := e.svc.Import(ctx, nodeA, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	saves := e.st.saves
	_, err := e.svc.Import(ctx, nodeC+nodeB, ImportOptions{})
	wantCode(t, err, CodeInvalidProfile)
	m := manualSub(t, e)
	if len(m.Profiles) != 1 || e.st.saves != saves {
		t.Fatalf("manual changed: %d profiles, %d saves", len(m.Profiles), e.st.saves-saves)
	}
}
