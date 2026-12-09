package api_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
)

func (e *env) do(method, path, body string) (int, string) {
	e.t.Helper()
	r, _ := http.NewRequest(method, "http://"+e.addr+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := client.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	_, _ = bufio.NewReader(resp.Body).WriteTo(&b)
	return resp.StatusCode, b.String()
}

func TestPutProtectionValidates(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	g := func(app, rule string) string {
		return `{"enabled":true,"mode":"tunnel","closeAfterSec":60,"groups":[{"id":"g","name":"G","apps":[` + app + `],"rule":` + rule + `}]}`
	}
	nl := `{"countries":["NL"]}`
	cases := []struct {
		body string
		st   int
		code string
	}{
		{g(`{"catalog":"no-such-app"}`, nl), 422, "bad_app"},
		{g(`{"catalog":"claude","exe":"x.exe"}`, nl), 422, "bad_app"},
		{g(`{"path":"C:\\\\a.exe","exe":"a.exe"}`, nl), 422, "bad_app"},
		{g(`{}`, nl), 422, "bad_app"},
		{g(`{"exe":"a.exe","args":"--x"}`, nl), 422, "bad_app"},
		{g(`{"exe":"a.exe"}`, `{"cidrs":["300.1.1.1/8"]}`), 422, "bad_rule"},
		{g(`{"exe":"a.exe"}`, `{"countries":["Russia"]}`), 422, "bad_rule"},
		{`{"mode":"vpn"}`, 400, "bad_request"},
		{`{"enabled":true,"surprise":1}`, 400, "bad_request"},
	}
	for i, c := range cases {
		st, body := e.do("PUT", "/v1/protection", c.body)
		if st != c.st || !strings.Contains(body, `"code":"`+c.code+`"`) {
			t.Errorf("case %d: %d %s, want %d %s", i, st, body, c.st, c.code)
		}
	}
	f.mu.Lock()
	reached := f.protSet != nil
	f.mu.Unlock()
	if reached {
		t.Fatal("an invalid configuration reached the backend")
	}
	st, body := e.do("PUT", "/v1/protection", g(`{"catalog":"claude"}`, `{"countries":["NL"],"cidrs":["203.0.113.0/24"]}`))
	f.mu.Lock()
	reached = f.protSet != nil
	f.mu.Unlock()
	if st != 200 || !reached || !strings.Contains(body, `"enabled":true`) {
		t.Fatalf("valid: %d %s", st, body)
	}
}

func TestProtectionRoutes(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	for _, c := range []struct{ body string }{{`{"minutes":10}`}, {`{}`}, {`{"minutes":"15"}`}} {
		if st, body := e.do("POST", "/v1/protection/pause", c.body); st != 400 {
			t.Errorf("pause %s: %d %s, want 400", c.body, st, body)
		}
	}
	st, _ := e.do("POST", "/v1/protection/pause", `{"minutes":60}`)
	f.mu.Lock()
	paused := f.paused
	f.mu.Unlock()
	if st != 200 || paused != time.Hour {
		t.Fatalf("pause 60: %d %v", st, paused)
	}
	if st, _ := e.do("POST", "/v1/protection/resume", ""); st != 200 {
		t.Fatal("resume")
	}
	if st, _ := e.do("POST", "/v1/protection/close", ""); st != 200 {
		t.Fatal("close all")
	}
	if st, _ := e.do("POST", "/v1/protection/close", `{"group":"g1"}`); st != 200 {
		t.Fatal("close g1")
	}
	if st, _ := e.do("POST", "/v1/protection/keep", `{}`); st != 400 {
		t.Fatal("keep without a group")
	}
	if st, _ := e.do("POST", "/v1/protection/keep", `{"group":"g1"}`); st != 200 {
		t.Fatal("keep g1")
	}
	want := []string{"pause", "resume", "close:", "close:g1", "keep:g1"}
	f.mu.Lock()
	calls := strings.Join(f.protCalls, ",")
	f.mu.Unlock()
	if calls != strings.Join(want, ",") {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	f.mu.Lock()
	f.protErr = protect.ErrNoGroup
	f.mu.Unlock()
	if st, body := e.do("POST", "/v1/protection/keep", `{"group":"nope"}`); st != 404 || !strings.Contains(body, "not_found") {
		t.Fatalf("unknown group: %d %s", st, body)
	}
	f.mu.Lock()
	f.protErr = protect.ErrNothingToUndo
	f.mu.Unlock()
	if st, body := e.do("POST", "/v1/protection/undo", ""); st != 409 || !strings.Contains(body, "nothing_to_undo") {
		t.Fatalf("undo: %d %s", st, body)
	}
	if st, body := e.do("GET", "/v1/apps", ""); st != 200 || !strings.Contains(body, `"installed":true`) {
		t.Fatalf("apps: %d %s", st, body)
	}
	if st, body := e.do("GET", "/v1/networks", ""); st != 200 || body != "{\"gatewayMAC\":\"aa:bb:cc:dd:ee:ff\",\"trusted\":true}\n" {
		t.Fatalf("networks: %d %q", st, body)
	}
	if st, body := e.do("GET", "/v1/protection", ""); st != 200 || !strings.Contains(body, `"groups"`) {
		t.Fatalf("get: %d %s", st, body)
	}
}

// TestProtectionEventsCoalesced: 50 views in a burst reach a stream as at
// most a few events (4 a second), and the last one sent is the newest.
func TestProtectionEventsCoalesced(t *testing.T) {
	defer api.SetProtectionEvery(200 * time.Millisecond)()
	f := newFake()
	e := startServer(t, f)
	r, _ := http.NewRequest("GET", "http://"+e.addr+"/v1/events", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sr := &sseReader{bufio.NewScanner(resp.Body)}
	sr.next(t) // state
	sr.next(t) // the current protection view
	start := time.Now()
	for i := 1; i <= 50; i++ {
		f.emit(api.ProtectionEvent(protect.View{Mode: "tunnel", Groups: []protect.GroupView{{ID: "g", State: fsm.StateOK, Apps: []protect.AppView{{Procs: i}}}}}))
		time.Sleep(4 * time.Millisecond)
	}
	f.emit(api.ShowEvent()) // a marker after the burst
	got, last := 0, 0
	for {
		name, data := sr.next(t)
		if name == "show" {
			break
		}
		if name != "protection" {
			continue
		}
		got++
		var v protect.View
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			t.Fatal(err)
		}
		last = v.Groups[0].Apps[0].Procs
	}
	// The burst took ~200 ms+; anything pending is sent before the marker
	// only if its turn came: read on until the newest arrives.
	for last != 50 {
		name, data := sr.next(t)
		if name != "protection" {
			continue
		}
		got++
		var v protect.View
		json.Unmarshal([]byte(data), &v)
		last = v.Groups[0].Apps[0].Procs
	}
	limit := int(time.Since(start)/(200*time.Millisecond)) + 2
	if got > limit {
		t.Fatalf("%d protection events in %v, want at most %d", got, time.Since(start), limit)
	}
	if got < 1 {
		t.Fatal("no protection event")
	}
}

func TestRunRoutes(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	if st, body := e.do("POST", "/v1/run/check", `{"group":"nope"}`); st != 200 || !strings.Contains(body, `"allowed":false`) || !strings.Contains(body, "no_group") {
		t.Fatalf("check = %d %s", st, body)
	}
	if st, body := e.do("POST", "/v1/run/check", ``); st != 200 || !strings.Contains(body, `"allowed":true`) {
		t.Fatalf("check without a body = %d %s", st, body)
	}
	good := `{"command":"curl","pid":10,"created":"2026-12-03T10:00:00.123456789Z","cli":{"pid":9,"created":"2026-12-03T09:00:00Z"}}`
	if st, body := e.do("POST", "/v1/run", good); st != 200 || !strings.Contains(body, `"id":"abc"`) {
		t.Fatalf("run = %d %s", st, body)
	}
	for _, bad := range []string{`{"pid":10}`, `{"pid":0,"created":"2026-12-03T10:00:00Z","cli":{"pid":9,"created":"2026-12-03T09:00:00Z"}}`, `nonsense`} {
		if st, _ := e.do("POST", "/v1/run", bad); st != 400 {
			t.Errorf("run %q = %d, want 400", bad, st)
		}
	}
	if st, body := e.do("GET", "/v1/run/abc", ""); st != 200 || !strings.Contains(body, `"closed":true`) {
		t.Fatalf("status = %d %s", st, body)
	}
	if st, _ := e.do("GET", "/v1/run/zzz", ""); st != 404 {
		t.Fatalf("unknown run = %d, want 404", st)
	}
}

// TestPutProtectionOnProblem: onProblem is part of the protection
// configuration; a known value is stored, an unknown one is refused.
func TestPutProtectionOnProblem(t *testing.T) {
	f := newFake()
	e := startServer(t, f)
	body := func(v string) string {
		return `{"enabled":true,"mode":"tunnel","closeAfterSec":60,"onProblem":"` + v + `","groups":[]}`
	}
	for _, v := range []string{"block", "block+freeze", "freeze", ""} {
		if st, b := e.do("PUT", "/v1/protection", body(v)); st != 200 {
			t.Errorf("onProblem %q: %d %s", v, st, b)
		}
	}
	st, b := e.do("PUT", "/v1/protection", body("explode"))
	if st != 422 && st != 400 {
		t.Errorf("unknown onProblem: %d %s", st, b)
	}
}
