package history

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Notice kinds.
const (
	NoticeBlink  = "blink"
	NoticePaused = "paused"
	// NoticeFreezeFailed: apps that should be paused could not be.
	NoticeFreezeFailed = "freeze_failed"
	NoticeClosed       = "closed"
	NoticeLeak         = "leak"
	NoticeFailover     = "failover"
)

// BlinkMax is the longest pause that is only a "blink": a tunnel_up this
// soon after its tunnel_down gives one quiet notice; a longer pause gives
// none (the protection manager owns "paused").
const BlinkMax = 30 * time.Second

// LeakEvery is how rarely the same leak reason is announced.
const LeakEvery = 24 * time.Hour

// Notice is a notification the UI shows: a Kind, whether it is quiet (no
// sound, no focus) and its text in "ru" and "en".
type Notice struct {
	Kind  string            `json:"kind"`
	Quiet bool              `json:"quiet"`
	Text  map[string]string `json:"text"`
}

// Notifier turns events into notices. Its state (the open pause, the last
// announcement of each leak reason) is in memory and lost on restart. It is
// safe for concurrent use.
type Notifier struct {
	mu     sync.Mutex
	downAt time.Time // the open tunnel_down; zero: none
	leaks  map[string]time.Time
}

func names(apps []string) string { return strings.Join(apps, ", ") }

// Decide returns the notice for e, or nil. now is the time of the decision
// (the leak window and a pause without its own Dur are measured against it).
func (n *Notifier) Decide(e Event, now time.Time) *Notice {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch e.Kind {
	case KindTunnelDown:
		// Alone it says nothing: the protection manager owns "paused".
		n.downAt = now
		return nil
	case KindTunnelUp:
		if n.downAt.IsZero() {
			return nil
		}
		dur := e.Dur
		if dur <= 0 {
			dur = now.Sub(n.downAt)
		}
		n.downAt = time.Time{}
		if dur < 0 || dur > BlinkMax {
			return nil
		}
		s := int(dur / time.Second)
		return &Notice{Kind: NoticeBlink, Quiet: true, Text: map[string]string{
			"ru": fmt.Sprintf("VPN моргнул на %d с", s),
			"en": fmt.Sprintf("VPN blinked for %d s", s),
		}}
	case KindFrozen:
		if len(e.Apps) == 0 { // K7: nothing running, nothing to say
			return nil
		}
		ru, en := pausedWhy(e.Reason)
		return &Notice{Kind: NoticePaused, Text: map[string]string{
			"ru": ru + names(e.Apps),
			"en": en + names(e.Apps),
		}}
	case KindCut:
		if len(e.Apps) == 0 {
			return nil
		}
		return &Notice{Kind: NoticePaused, Text: map[string]string{
			"ru": "Сеть отключена: " + names(e.Apps),
			"en": "Network cut: " + names(e.Apps),
		}}
	case KindFreezeFailed:
		if len(e.Apps) == 0 {
			return nil
		}
		return &Notice{Kind: NoticeFreezeFailed, Text: map[string]string{
			"ru": "Не удалось поставить приложения на паузу: " + names(e.Apps),
			"en": "Could not pause apps: " + names(e.Apps),
		}}
	case KindClosed:
		if len(e.Apps) == 0 {
			return nil
		}
		return &Notice{Kind: NoticeClosed, Text: map[string]string{
			"ru": "Закрыты: " + names(e.Apps),
			"en": "Closed: " + names(e.Apps),
		}}
	case KindLeak:
		if last, ok := n.leaks[e.Reason]; ok && now.Sub(last) < LeakEvery {
			return nil
		}
		if n.leaks == nil {
			n.leaks = map[string]time.Time{}
		}
		for r, t := range n.leaks { // keep the map small
			if now.Sub(t) >= LeakEvery {
				delete(n.leaks, r)
			}
		}
		n.leaks[e.Reason] = now
		return &Notice{Kind: NoticeLeak, Text: map[string]string{
			"ru": "Возможна утечка трафика мимо VPN",
			"en": "Traffic may be leaking past the VPN",
		}}
	case KindFailover:
		return &Notice{Kind: NoticeFailover, Quiet: true, Text: map[string]string{
			"ru": "VPN переключился на другой сервер",
			"en": "The VPN switched to another server",
		}}
	}
	return nil
}

// pausedWhy is the start of the "paused" notice for a freeze reason (the
// protection automaton's codes): only a tunnel loss is "while the VPN is
// down" (final review M2).
func pausedWhy(reason string) (ru, en string) {
	switch reason {
	case "tunnel_down":
		return "Приложения на паузе, пока нет VPN: ", "Apps paused while the VPN is down: "
	case "not_allowed":
		return "Приложения на паузе: адрес выхода не разрешён: ", "Apps paused: the exit address is not allowed: "
	case "dns_config":
		return "Приложения на паузе: DNS их сервисов идёт мимо туннеля: ", "Apps paused: their services' DNS goes around the tunnel: "
	case "unknown", "unknown_twice":
		return "Приложения на паузе: адрес выхода не удалось проверить: ", "Apps paused: the exit address could not be checked: "
	case "sleep":
		return "Приложения на паузе на время сна: ", "Apps paused for sleep: "
	case "restart":
		return "Приложения на паузе после перезапуска Zatvor: ", "Apps paused after Zatvor restarted: "
	}
	return "Приложения на паузе: ", "Apps paused: "
}
