package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/settings"
)

const settingsBody = `{"protection":{"enabled":true,"mode":"tunnel","closeAfterSec":60,"groups":[` +
	`{"id":"claude","name":"Claude","apps":[{"catalog":"claude"}],"rule":{"tunnelOnly":false,"countries":["DE"],"cidrs":["192.0.2.0/24"]}}]}}`

type allowAPI struct {
	*fakeAPI
	mu  sync.Mutex
	put *settings.Protection
}

func newAllowAPI(t *testing.T, putStatus int, putBody string) *allowAPI {
	a := &allowAPI{}
	a.fakeAPI = newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/settings": serve(200, settingsBody),
		"PUT /v1/protection": func(w http.ResponseWriter, r *http.Request) {
			var p settings.Protection
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Error(err)
			}
			a.mu.Lock()
			a.put = &p
			a.mu.Unlock()
			writeJSON(w, putStatus, putBody)
		},
	})
	return a
}

func TestAllowRefusesAutoIPv6(t *testing.T) {
	a := newAllowAPI(t, 200, `{"enabled":true,"mode":"tunnel","groups":[]}`)
	code, out, errOut := zatvor(t, a.token, "allow", "add", "NL", "--data-dir", a.dataDir)
	if code != 0 {
		t.Fatalf("allow add NL = %d %q %q", code, out, errOut)
	}
	r := a.put.Groups[0].Rule
	if strings.Join(r.Countries, ",") != "DE,NL" {
		t.Fatalf("countries %v, want DE,NL", r.Countries)
	}
	if len(r.CIDRs) != 1 || r.CIDRs[0] != "192.0.2.0/24" {
		t.Fatalf("cidrs %v: a country added addresses", r.CIDRs)
	}
	for _, c := range r.CIDRs {
		if strings.Contains(c, ":") {
			t.Fatalf("an IPv6 address appeared: %v", r.CIDRs)
		}
	}
	// An IPv6 address only as an explicit value.
	if code, _, _ := zatvor(t, a.token, "allow", "add", "2001:db8::1", "--data-dir", a.dataDir); code != 0 {
		t.Fatal("explicit IPv6 refused")
	}
	if got := a.put.Groups[0].Rule.CIDRs; len(got) != 2 || got[1] != "2001:db8::1/128" {
		t.Fatalf("cidrs %v", got)
	}
}

func TestAllowListRemoveAndErrors(t *testing.T) {
	a := newAllowAPI(t, 200, `{}`)
	code, out, _ := zatvor(t, a.token, "allow", "list", "--group", "claude", "--data-dir", a.dataDir)
	if code != 0 || !strings.Contains(out, "country  DE") || !strings.Contains(out, "address  192.0.2.0/24") {
		t.Fatalf("list = %d %q", code, out)
	}
	if code, _, _ := zatvor(t, a.token, "allow", "remove", "de", "--data-dir", a.dataDir); code != 0 || len(a.put.Groups[0].Rule.Countries) != 0 {
		t.Fatalf("remove de: %d %+v", code, a.put)
	}
	if code, _, errOut := zatvor(t, a.token, "allow", "remove", "FR", "--data-dir", a.dataDir); code != 1 || !strings.Contains(errOut, "not in the allowed list") {
		t.Fatalf("remove absent: %d %q", code, errOut)
	}
	for _, args := range [][]string{{"allow"}, {"allow", "add"}, {"allow", "add", "Russia"}, {"allow", "frob", "NL"}, {"allow", "add", "NL", "--group", "nope"}} {
		if code, _, _ := zatvor(t, "", append(args, "--data-dir", a.dataDir)...); code != 2 {
			t.Errorf("zatvor %q = %d, want 2", args, code)
		}
	}
}

func TestAllowShowsValidationError(t *testing.T) {
	a := newAllowAPI(t, 422, `{"code":"bad_rule","message":"group 0: a CIDR is not valid"}`)
	code, _, errOut := zatvor(t, a.token, "allow", "add", "10.0.0.0/8", "--data-dir", a.dataDir)
	if code != 1 || !strings.Contains(errOut, "bad_rule") {
		t.Fatalf("= %d %q, want 1 with bad_rule", code, errOut)
	}
}

func TestProtectionPause(t *testing.T) {
	var got string
	var mu sync.Mutex
	f := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/protection/pause": func(w http.ResponseWriter, r *http.Request) {
			var b struct{ Minutes int }
			_ = json.NewDecoder(r.Body).Decode(&b)
			mu.Lock()
			got = strings.Join([]string{got, string(rune('0' + b.Minutes/15))}, "")
			mu.Unlock()
			writeJSON(w, 200, `{"enabled":true,"mode":"tunnel","pausedUntil":"2026-12-03T12:15:00Z","groups":[]}`)
		},
		"POST /v1/protection/resume": serve(200, `{"enabled":true,"mode":"tunnel","groups":[]}`),
		"GET /v1/protection":         serve(200, `{"enabled":true,"mode":"tunnel","groups":[{"id":"g","name":"G","state":"ok","apps":[{"name":"Claude","status":"running","procs":2}]}],"warnings":[]}`),
	})
	// Without --yes the answer decides; the prompt is the D2 text.
	var out, errb strings.Builder
	_ = out
	_ = errb
	code, o, _ := zatvorIn(t, "", "n\n", "protection", "pause", "15m", "--data-dir", f.dataDir)
	if code != 1 || !strings.Contains(o, "Программы будут выходить в сеть без проверки адреса. Продолжить? [y/N]") || got != "" {
		t.Fatalf("no: %d %q (sent %q)", code, o, got)
	}
	if code, _, _ := zatvorIn(t, "", "", "protection", "pause", "15m", "--data-dir", f.dataDir); code != 1 || got != "" {
		t.Fatalf("EOF is no: %d", code)
	}
	if code, _, e := zatvorIn(t, "", "y\n", "protection", "pause", "1h", "--data-dir", f.dataDir); code != 0 || got != "4" {
		t.Fatalf("yes: %d %q (sent %q)", code, e, got)
	}
	if code, _, _ := zatvorIn(t, "", "", "protection", "pause", "15m", "--yes", "--data-dir", f.dataDir); code != 0 || got != "41" {
		t.Fatalf("--yes: %d (sent %q)", code, got)
	}
	if code, _, _ := zatvorIn(t, "", "", "protection", "pause", "2h", "--yes", "--data-dir", f.dataDir); code != 2 {
		t.Fatalf("2h: %d, want 2", code)
	}
	if code, o, _ := zatvorIn(t, "", "", "protection", "status", "--data-dir", f.dataDir); code != 0 || !strings.Contains(o, "group G: ok") {
		t.Fatalf("status: %d %q", code, o)
	}
	if code, o, _ := zatvorIn(t, "", "", "protection", "resume", "--data-dir", f.dataDir); code != 0 || !strings.Contains(o, "protection is on") {
		t.Fatalf("resume: %d %q", code, o)
	}
}

func TestCheckNotAllowedIs1(t *testing.T) {
	prot := func(state string, procs int) string {
		return `{"enabled":true,"mode":"tunnel","groups":[{"id":"g","name":"G","state":"` + state + `","reason":"exit_not_allowed","apps":[{"name":"A","status":"frozen","procs":` + itoa(procs) + `}]}]}`
	}
	ok := `{"status":"ok","ipv4":"203.0.113.9","at":"2026-11-22T10:00:00Z","gen":1}`
	cases := []struct {
		name, check, prot string
		checkStatus       int
		want              int
		result            string
	}{
		{"group frozen", ok, prot("suspect", 2), 200, 1, "not_allowed"},
		{"group closed", ok, prot("closed", 0), 200, 1, "not_allowed"},
		{"group ok", ok, prot("ok", 2), 200, 0, "ok"},
		{"idle group, no running apps", ok, prot("idle", 0), 200, 0, "ok"},
		{"group checking", ok, prot("checking", 1), 200, 2, "checking"},
		{"frozen with nothing running is not counted", ok, prot("suspect", 0), 200, 0, "ok"},
		{"bad tunnel stays 1", `{"status":"bad","at":"2026-11-22T10:00:00Z","gen":1}`, prot("ok", 1), 200, 1, "bad"},
		{"unknown tunnel and a frozen group is 1", `{"status":"unknown","at":"2026-11-22T10:00:00Z","gen":1}`, prot("suspect", 1), 200, 1, "not_allowed"},
		{"protection off is ignored", ok, `{"enabled":false,"mode":"tunnel","groups":[{"id":"g","name":"G","state":"suspect","apps":[{"procs":1}]}]}`, 200, 0, "ok"},
		{"protection-only: no tunnel, groups decide", `{"code":"not_connected","message":"not connected"}`, `{"enabled":true,"mode":"protection-only","groups":[]}`, 409, 0, "no_tunnel"},
		{"protection-only, frozen group", `{"code":"not_connected","message":"not connected"}`, strings.Replace(prot("suspect", 1), `"tunnel"`, `"protection-only"`, 1), 409, 1, "not_allowed"},
		{"paused is 2, not 0", ok, `{"enabled":true,"mode":"tunnel","pausedUntil":"2026-12-03T12:15:00Z","groups":[{"id":"g","name":"G","state":"paused","apps":[{"procs":1}]}]}`, 200, 2, "unverified"},
		{"paused without a tunnel is 2", `{"code":"not_connected","message":"not connected"}`, `{"enabled":true,"mode":"protection-only","pausedUntil":"2026-12-03T12:15:00Z","groups":[]}`, 409, 2, "unverified"},
		{"trusted network is 2", ok, `{"enabled":true,"mode":"tunnel","trusted":true,"groups":[{"id":"g","name":"G","state":"off","apps":[{"procs":1}]}]}`, 200, 2, "unverified"},
		{"paused with a frozen group is still 1", ok, `{"enabled":true,"mode":"tunnel","pausedUntil":"2026-12-03T12:15:00Z","groups":[{"id":"g","name":"G","state":"closed","apps":[{"procs":0}]}]}`, 200, 1, "not_allowed"},
		{"tunnel mode not connected stays 1", `{"code":"not_connected","message":"not connected"}`, prot("ok", 1), 409, 1, "not_connected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/check": serve(tc.checkStatus, tc.check), "GET /v1/protection": serve(200, tc.prot)})
			code, out, _ := zatvor(t, f.token, "check", "--json", "--data-dir", f.dataDir)
			var got struct {
				Result string `json:"result"`
				Exit   int    `json:"exit"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil || code != tc.want || got.Exit != tc.want || got.Result != tc.result {
				t.Errorf("check = %d %s, want %d %s", code, out, tc.want, tc.result)
			}
		})
	}
	t.Run("daemon not running is 3", func(t *testing.T) {
		if code, _, _ := zatvor(t, "", "check", "--data-dir", newDataDir(t)); code != 3 {
			t.Fatalf("= %d", code)
		}
	})
	t.Run("human output names the group", func(t *testing.T) {
		f := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/check": serve(200, ok), "GET /v1/protection": serve(200, prot("suspect", 1))})
		code, out, _ := zatvor(t, f.token, "check", "--data-dir", f.dataDir)
		if code != 1 || !strings.Contains(out, "group G: suspect (exit_not_allowed)") {
			t.Fatalf("= %d %q", code, out)
		}
	})
}
