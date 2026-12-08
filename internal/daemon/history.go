package daemon

import (
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
)

// record adds e to the local history and publishes the quiet notice the
// Notifier decides on, if any. It is the one entry point for history
// events: the engine's (tunnelTracker, through pump) and, in Task 9, the
// protection manager's frozen/resumed/closed/leak events. Safe for
// concurrent use; a daemon without a history file (it could not be
// opened) only publishes notices.
func (b *backend) record(e history.Event) {
	now := b.clock.Now()
	if e.At.IsZero() {
		e.At = now
	}
	if b.safe && history.AppAction(e.Kind) {
		e.Safe = true // safe mode froze or closed nothing: it only recorded
	}
	b.hist.Add(e)
	if n := b.notifier.Decide(e, now); n != nil {
		b.fan.publish(api.NotifyEvent(*n))
	}
}

// History is the local event history from since on, oldest first.
func (b *backend) History(since time.Time) []history.Event { return b.hist.Since(since) }

// Stats is the VPN health of the last 7 days.
func (b *backend) Stats() history.Stats {
	now := b.clock.Now()
	return history.ComputeStats(b.hist.Since(now.Add(-2*history.Week)), now)
}

// tunnelTracker turns the engine's state changes into history events: a
// tunnel_down when the engine leaves Connected for Degraded, a tunnel_up
// (with the pause as Dur) when it is Connected again, a failover event when
// that happened on another profile than the one that dropped, and a profile
// event when the user switches profile. Only the pump goroutine uses it.
type tunnelTracker struct {
	open        bool      // a tunnel_down without its tunnel_up
	downAt      time.Time // when it began
	downProfile string    // the profile that dropped
	profile     string    // the profile of the last Connected state
}

func (t *tunnelTracker) observe(s engine.State, now time.Time) []history.Event {
	var out []history.Event
	switch s.Phase {
	case engine.Degraded:
		if !t.open {
			t.open, t.downAt, t.downProfile = true, now, t.profile
			ev := history.Event{At: now, Kind: history.KindTunnelDown, Exit: s.Country}
			if s.Err != nil {
				ev.Reason = s.Err.Code
			}
			out = append(out, ev)
		}
	case engine.Connected:
		switch {
		case t.open:
			t.open = false
			out = append(out, history.Event{At: now, Kind: history.KindTunnelUp, Dur: now.Sub(t.downAt), Exit: s.Country})
			if t.downProfile != "" && s.Profile != t.downProfile {
				out = append(out, history.Event{At: now, Kind: history.KindFailover, Exit: s.Country})
			}
		case t.profile != "" && s.Profile != t.profile:
			out = append(out, history.Event{At: now, Kind: history.KindProfile, Exit: s.Country})
		}
		t.profile = s.Profile
	case engine.Disconnected, engine.Failed:
		// The user left or the connect gave up: the pause is not a
		// blink, and the next connect is not a switch.
		t.open, t.profile = false, ""
	}
	return out
}
