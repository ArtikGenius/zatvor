package api_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

func TestHelperRouteAndEvent(t *testing.T) {
	f := newFake()
	f.helper = sysapi.HelperStatus{State: sysapi.StatusAbsent, Reason: sysapi.ReasonSafeMode, Since: time.Unix(1700000000, 0).UTC()}
	e := startServer(t, f)
	st, body := e.do("GET", "/v1/helper", "")
	var got sysapi.HelperStatus
	if st != 200 || json.Unmarshal([]byte(body), &got) != nil || got.State != "absent" || got.Reason != "safe_mode" {
		t.Fatalf("GET /v1/helper: %d %s", st, body)
	}
	r, _ := http.NewRequest("GET", "http://"+e.addr+"/v1/events", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sr := &sseReader{bufio.NewScanner(resp.Body)}
	sr.next(t) // state
	sr.next(t) // protection
	f.emit(api.HelperEvent(sysapi.HelperStatus{State: sysapi.StatusOK, Version: "1.2"}))
	for {
		name, data := sr.next(t)
		if name != "helper" {
			continue
		}
		var h sysapi.HelperStatus
		if err := json.Unmarshal([]byte(data), &h); err != nil || h.State != "ok" || h.Version != "1.2" {
			t.Fatalf("helper event: %s (%v)", data, err)
		}
		return
	}
}
