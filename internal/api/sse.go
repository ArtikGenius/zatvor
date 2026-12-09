package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/subsvc"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// EventKind is the SSE event name.
type EventKind string

const (
	EventState        EventKind = "state"
	EventSubscription EventKind = "subscription"
	EventWarning      EventKind = "warning"
	EventTraffic      EventKind = "traffic"
	// EventShow: someone asked the UI to show its window. It has no data
	// of its own; the stream carries {}, as an SSE event needs a data line.
	EventShow EventKind = "show"
	// EventNotify carries a history.Notice: a quiet or loud notification
	// the UI shows.
	EventNotify EventKind = "notify"
	// EventProtection carries a protect.View. A stream sends at most four a
	// second: a newer one replaces one not yet sent.
	EventProtection EventKind = "protection"
	// EventHelper carries a sysapi.HelperStatus: the privileged helper
	// came, went or changed its state.
	EventHelper EventKind = "helper"
)

// Event is one entry of GET /v1/events. Only the field of its Kind is used.
type Event struct {
	Kind         EventKind
	State        engine.State
	Subscription subsvc.Event
	Warning      engine.Error
	Traffic      Traffic
	Notice       history.Notice
	Protection   protect.View
	Helper       sysapi.HelperStatus
}

// ProtectionEvent reports the protection state.
func ProtectionEvent(v protect.View) Event { return Event{Kind: EventProtection, Protection: v} }

// HelperEvent reports the helper status.
func HelperEvent(h sysapi.HelperStatus) Event { return Event{Kind: EventHelper, Helper: h} }

// Traffic is one sample of the tunnel's traffic: the speed in bytes per
// second over the last interval and the totals since Xray started.
type Traffic struct {
	Up, Down           int64 // B/s
	UpTotal, DownTotal int64 // bytes
}

// NotifyEvent reports a notification decided by the history's Notifier.
func NotifyEvent(n history.Notice) Event { return Event{Kind: EventNotify, Notice: n} }

// ShowEvent asks the subscribers (the UI) to show their window.
func ShowEvent() Event { return Event{Kind: EventShow} }

// TrafficEvent reports a traffic sample.
func TrafficEvent(t Traffic) Event { return Event{Kind: EventTraffic, Traffic: t} }

type trafficJSON struct {
	Up        int64 `json:"up"`
	Down      int64 `json:"down"`
	UpTotal   int64 `json:"upTotal"`
	DownTotal int64 `json:"downTotal"`
}

// StateEvent reports an engine state.
func StateEvent(s engine.State) Event { return Event{Kind: EventState, State: s} }

// SubscriptionEvent reports an update result of subsvc.
func SubscriptionEvent(e subsvc.Event) Event {
	return Event{Kind: EventSubscription, Subscription: e}
}

// WarningEvent reports a warning (an engine warning code and message).
func WarningEvent(w engine.Error) Event { return Event{Kind: EventWarning, Warning: w} }

// subscriptionJSON is the data of a subscription event.
type subscriptionJSON struct {
	ID     string   `json:"id"`
	Result string   `json:"result"` // "updated", "failed" or "edited"
	Code   string   `json:"code,omitempty"`
	Diff   diffJSON `json:"diff"`
}

func (e Event) data() any {
	switch e.Kind {
	case EventSubscription:
		res := "updated"
		switch e.Subscription.Kind {
		case subsvc.Failed:
			res = "failed"
		case subsvc.Edited:
			res = "edited"
		}
		return subscriptionJSON{e.Subscription.ID, res, e.Subscription.Code, diffOf(e.Subscription.Diff)}
	case EventTraffic:
		t := e.Traffic
		return trafficJSON{t.Up, t.Down, t.UpTotal, t.DownTotal}
	case EventNotify:
		return e.Notice
	case EventProtection:
		return e.Protection
	case EventHelper:
		return e.Helper
	case EventShow:
		return struct{}{}
	case EventWarning:
		return errorJSON{e.Warning.Code, e.Warning.Message}
	default:
		return e.State
	}
}

func writeEvent(w io.Writer, e Event) error {
	b, err := json.Marshal(e.data())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Kind, b)
	return err
}

// keepAlive is the interval of the comment lines that keep idle streams
// open through clients with read timeouts.
var keepAlive = 25 * time.Second

// protectionEvery is the shortest gap between two protection events of one
// stream (at most 4 a second); a newer view waiting for its turn replaces
// the one before it.
var protectionEvery = 250 * time.Millisecond

// events streams Server-Sent Events: the current state and protection view
// first, then every event of the backend until the client leaves or the
// server stops. Protection events are coalesced (protectionEvery).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ch := s.b.Subscribe(ctx)
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// Every write gets its own deadline, set right before it (never before a
	// wait), so a client that stops reading ends its stream instead of
	// holding this handler forever, while an idle stream stays open.
	deadline := func() { _ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout)) }
	deadline()
	w.WriteHeader(http.StatusOK)
	if writeEvent(w, StateEvent(s.b.Status())) != nil || writeEvent(w, ProtectionEvent(s.b.Protection())) != nil || rc.Flush() != nil {
		return
	}
	lastProt := time.Now()
	var pending *Event
	var flush <-chan time.Time
	tick := time.NewTicker(keepAlive)
	defer tick.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Kind == EventProtection {
				if wait := protectionEvery - time.Since(lastProt); wait > 0 {
					pending = &ev
					if flush == nil {
						flush = time.After(wait)
					}
					continue
				}
				lastProt, pending = time.Now(), nil
			}
			deadline()
			err = writeEvent(w, ev)
		case <-flush:
			flush = nil
			if pending == nil {
				continue
			}
			deadline()
			err = writeEvent(w, *pending)
			lastProt, pending = time.Now(), nil
		case <-tick.C:
			deadline()
			_, err = io.WriteString(w, ": keep-alive\n\n")
		}
		if err != nil || rc.Flush() != nil {
			return
		}
	}
}

// sseWriteTimeout bounds each write to an event stream.
var sseWriteTimeout = 10 * time.Second
