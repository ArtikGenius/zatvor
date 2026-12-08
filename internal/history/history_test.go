package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)

func TestBlinkOnce(t *testing.T) {
	var n Notifier
	if got := n.Decide(Event{Kind: KindTunnelDown, At: t0}, t0); got != nil {
		t.Fatalf("tunnel_down alone: %+v", got)
	}
	up := Event{Kind: KindTunnelUp, At: t0.Add(8 * time.Second), Dur: 8*time.Second + 400*time.Millisecond}
	got := n.Decide(up, up.At)
	if got == nil || got.Kind != NoticeBlink || !got.Quiet || got.Text["ru"] != "VPN моргнул на 8 с" || got.Text["en"] != "VPN blinked for 8 s" {
		t.Fatalf("blink: %+v", got)
	}
	if again := n.Decide(up, up.At); again != nil {
		t.Fatalf("second blink: %+v", again)
	}
	// A longer pause is no blink.
	n.Decide(Event{Kind: KindTunnelDown}, t0)
	if got := n.Decide(Event{Kind: KindTunnelUp, Dur: 45 * time.Second}, t0.Add(45*time.Second)); got != nil {
		t.Fatalf("long pause: %+v", got)
	}
	// A tunnel_up with no tunnel_down says nothing.
	if got := n.Decide(Event{Kind: KindTunnelUp, Dur: 5 * time.Second}, t0); got != nil {
		t.Fatalf("orphan up: %+v", got)
	}
}

func TestLeakOncePerDay(t *testing.T) {
	var n Notifier
	e := Event{Kind: KindLeak, Reason: "dns"}
	if n.Decide(e, t0) == nil {
		t.Fatal("first leak not announced")
	}
	if n.Decide(e, t0.Add(23*time.Hour)) != nil {
		t.Fatal("same reason within 24 h")
	}
	if n.Decide(Event{Kind: KindLeak, Reason: "ipv6"}, t0.Add(time.Hour)) == nil {
		t.Fatal("another reason is its own")
	}
	if n.Decide(e, t0.Add(24*time.Hour)) == nil {
		t.Fatal("after 24 h it is announced again")
	}
}

func TestNoEmptyApps(t *testing.T) {
	var n Notifier
	if got := n.Decide(Event{Kind: KindFrozen, Group: "g"}, t0); got != nil {
		t.Fatalf("frozen without apps: %+v", got)
	}
	if got := n.Decide(Event{Kind: KindClosed, Group: "g"}, t0); got != nil {
		t.Fatalf("closed without apps: %+v", got)
	}
	got := n.Decide(Event{Kind: KindClosed, Apps: []string{"a.exe", "b.exe"}}, t0)
	if got == nil || got.Text["en"] != "Closed: a.exe, b.exe" {
		t.Fatalf("closed: %+v", got)
	}
	got = n.Decide(Event{Kind: KindFrozen, Apps: []string{"a.exe"}}, t0)
	if got == nil || got.Kind != NoticePaused {
		t.Fatalf("paused: %+v", got)
	}
	for _, k := range []string{KindResumed, KindProfile} {
		if n.Decide(Event{Kind: k, Apps: []string{"x"}}, t0) != nil {
			t.Fatalf("%s gives a notice", k)
		}
	}
	for _, txt := range []string{got.Text["ru"], got.Text["en"]} {
		if strings.Contains(txt, ": -") {
			t.Fatalf("text %q", txt)
		}
	}
}

func TestStatsWeek(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	h := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 30, 0, 0, time.Local) }
	ev := []Event{
		// the 7 days before: 2 drops
		{At: ago(13 * 24 * time.Hour), Kind: KindTunnelDown},
		{At: ago(8 * 24 * time.Hour), Kind: KindTunnelDown},
		{At: ago(8 * 24 * time.Hour), Kind: KindTunnelUp, Dur: time.Hour}, // not in the average
		{At: ago(20 * 24 * time.Hour), Kind: KindTunnelDown},              // older: nowhere
		// this week: 3 drops, 2 of them at 09
		{At: h(4, 9), Kind: KindTunnelDown},
		{At: h(5, 9), Kind: KindTunnelDown},
		{At: h(6, 21), Kind: KindTunnelDown},
		{At: h(4, 9), Kind: KindTunnelUp, Dur: 10 * time.Second},
		{At: h(5, 9), Kind: KindTunnelUp, Dur: 20 * time.Second},
		{At: h(6, 21), Kind: KindTunnelUp, Dur: 30 * time.Second},
		{At: h(6, 22), Kind: KindClosed, Apps: []string{"a", "b", "c"}},
		{At: h(7, 22), Kind: KindClosed},
		{At: h(7, 23), Kind: KindFrozen, Apps: []string{"a"}},
	}
	s := ComputeStats(ev, now)
	if s.Drops != 3 || s.DropsPrevWeek != 2 || s.AvgPause != 20*time.Second || s.Closed != 2 {
		t.Fatalf("stats %+v", s)
	}
	if s.ByHour[9] != 2 || s.ByHour[21] != 1 {
		t.Fatalf("by hour %v", s.ByHour)
	}
	busiest := 0
	for i, c := range s.ByHour {
		if c > s.ByHour[busiest] {
			busiest = i
		}
	}
	if busiest != 9 {
		t.Fatalf("busiest hour %d", busiest)
	}
	if z := ComputeStats(nil, now); z.AvgPause != 0 || z.Drops != 0 {
		t.Fatalf("empty %+v", z)
	}
}

func TestRotate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, File)
	l, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.max = 600
	for i := 0; i < 60; i++ {
		l.Add(Event{At: t0.Add(time.Duration(i) * time.Second), Kind: KindTunnelDown, Reason: "r"})
	}
	for _, f := range []string{p, p + ".1", p + ".2"} {
		st, err := os.Stat(f)
		if err != nil || st.Size() > 600 {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	if _, err := os.Stat(p + ".3"); err == nil {
		t.Fatal("a fourth file")
	}
	ev := l.Since(time.Time{})
	if len(ev) == 0 || len(ev) >= 60 {
		t.Fatalf("kept %d events", len(ev))
	}
	// Oldest first, ending at the newest event.
	for i := 1; i < len(ev); i++ {
		if ev[i].At.Before(ev[i-1].At) {
			t.Fatal("not in order")
		}
	}
	if !ev[len(ev)-1].At.Equal(t0.Add(59 * time.Second)) {
		t.Fatalf("last %v", ev[len(ev)-1].At)
	}
}

func TestTornLastLineSkipped(t *testing.T) {
	p := filepath.Join(t.TempDir(), File)
	l, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	l.Add(Event{At: t0, Kind: KindTunnelDown})
	l.Close()
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"at":"2026-12-03T12:00:05Z","kind":"tunn`)
	f.Close()
	l, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Add(Event{At: t0.Add(time.Minute), Kind: KindTunnelUp, Dur: time.Second})
	ev := l.Since(time.Time{})
	if len(ev) != 2 || ev[0].Kind != KindTunnelDown || ev[1].Kind != KindTunnelUp || ev[1].Dur != time.Second {
		t.Fatalf("%+v", ev)
	}
	if got := l.Since(t0.Add(time.Second)); len(got) != 1 {
		t.Fatalf("since: %+v", got)
	}
}

func TestConcurrentAdd(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), File))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Go(func() {
			for i := 0; i < 50; i++ {
				l.Add(Event{Kind: KindTunnelDown, Apps: []string{"a"}})
				l.Since(time.Time{})
			}
		})
	}
	wg.Wait()
	if n := len(l.Since(time.Time{})); n != 400 {
		t.Fatalf("%d events", n)
	}
}

// A freeze that failed is announced as failed, never as a pause.
func TestFreezeFailedNotice(t *testing.T) {
	var n Notifier
	got := n.Decide(Event{Kind: KindFreezeFailed, Apps: []string{"Claude"}}, t0)
	if got == nil || got.Kind != NoticeFreezeFailed || !strings.Contains(got.Text["en"], "Could not pause") ||
		!strings.Contains(got.Text["ru"], "Не удалось") || !strings.Contains(got.Text["en"], "Claude") {
		t.Fatalf("notice %+v", got)
	}
	if n.Decide(Event{Kind: KindFreezeFailed}, t0) != nil {
		t.Fatal("a failed freeze without apps was announced")
	}
}

// Final review M2: the "paused" notice says why. Only a tunnel loss is
// "while the VPN is down"; a bad exit or the DNS config freeze while the
// VPN is up says that instead.
func TestFrozenNoticeSaysWhy(t *testing.T) {
	var n Notifier
	for reason, want := range map[string][2]string{
		"tunnel_down":   {"Приложения на паузе, пока нет VPN: Claude", "Apps paused while the VPN is down: Claude"},
		"not_allowed":   {"Приложения на паузе: адрес выхода не разрешён: Claude", "Apps paused: the exit address is not allowed: Claude"},
		"dns_config":    {"Приложения на паузе: DNS их сервисов идёт мимо туннеля: Claude", "Apps paused: their services' DNS goes around the tunnel: Claude"},
		"unknown":       {"Приложения на паузе: адрес выхода не удалось проверить: Claude", "Apps paused: the exit address could not be checked: Claude"},
		"unknown_twice": {"Приложения на паузе: адрес выхода не удалось проверить: Claude", "Apps paused: the exit address could not be checked: Claude"},
		"sleep":         {"Приложения на паузе на время сна: Claude", "Apps paused for sleep: Claude"},
		"restart":       {"Приложения на паузе после перезапуска Zatvor: Claude", "Apps paused after Zatvor restarted: Claude"},
		"":              {"Приложения на паузе: Claude", "Apps paused: Claude"},
	} {
		got := n.Decide(Event{Kind: KindFrozen, Apps: []string{"Claude"}, Reason: reason}, t0)
		if got == nil || got.Text["ru"] != want[0] || got.Text["en"] != want[1] {
			t.Errorf("reason %q: %+v, want %q / %q", reason, got, want[0], want[1])
		}
	}
}

func TestSafeClosesAreNotCounted(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ev := []Event{
		{At: now.Add(-time.Hour), Kind: KindClosed, Apps: []string{"Claude"}},
		{At: now.Add(-2 * time.Hour), Kind: KindClosed, Apps: []string{"Claude"}, Safe: true},
		{At: now.Add(-3 * time.Hour), Kind: KindClosed, Safe: true},
	}
	if s := ComputeStats(ev, now); s.Closed != 1 {
		t.Fatalf("closed %d, want 1: safe mode closed nothing", s.Closed)
	}
}

func TestSafeRoundTrip(t *testing.T) {
	in := Event{At: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC), Kind: KindFrozen, Safe: true}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"safe":true`) {
		t.Fatalf("json %s", b)
	}
	var out Event
	if err := json.Unmarshal(b, &out); err != nil || !out.Safe {
		t.Fatalf("round trip %+v %v", out, err)
	}
	b, _ = json.Marshal(Event{Kind: KindFrozen})
	if strings.Contains(string(b), "safe") {
		t.Fatalf("a live event says safe: %s", b)
	}
}

func TestAppAction(t *testing.T) {
	for k, want := range map[string]bool{KindFrozen: true, KindFreezeFailed: true, KindResumed: true, KindClosed: true, KindTunnelDown: false, KindLeak: false, KindProfile: false} {
		if AppAction(k) != want {
			t.Errorf("AppAction(%q) = %v", k, !want)
		}
	}
}
