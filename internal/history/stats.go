package history

import (
	"encoding/json"
	"time"
)

// Week is the window of Stats.
const Week = 7 * 24 * time.Hour

// Stats is the VPN health of the last week.
type Stats struct {
	// Drops counts tunnel_down events of the last 7 days, DropsPrevWeek
	// those of the 7 days before.
	Drops, DropsPrevWeek int
	// AvgPause averages the Dur of the tunnel_up events of the last 7 days.
	AvgPause time.Duration
	// Closed counts closed events (one per event, not per app); those of
	// safe mode closed nothing and are not counted.
	Closed int
	// ByHour counts tunnel_down events by local hour of the day.
	ByHour [24]int
}

type statsJSON struct {
	Drops         int     `json:"drops"`
	DropsPrevWeek int     `json:"dropsPrevWeek"`
	AvgPauseMs    int64   `json:"avgPauseMs"`
	Closed        int     `json:"closed"`
	ByHour        [24]int `json:"byHour"`
}

func (s Stats) MarshalJSON() ([]byte, error) {
	return json.Marshal(statsJSON{s.Drops, s.DropsPrevWeek, s.AvgPause.Milliseconds(), s.Closed, s.ByHour})
}

// ComputeStats is Stats over events, with now as the end of the window.
func ComputeStats(events []Event, now time.Time) Stats {
	var s Stats
	var pauses time.Duration
	var ups int
	cur, prev := now.Add(-Week), now.Add(-2*Week)
	for _, e := range events {
		switch {
		case e.At.After(cur):
			switch e.Kind {
			case KindTunnelDown:
				s.Drops++
				s.ByHour[e.At.In(time.Local).Hour()]++
			case KindTunnelUp:
				pauses += e.Dur
				ups++
			case KindClosed:
				if !e.Safe {
					s.Closed++
				}
			}
		case e.At.After(prev) && e.Kind == KindTunnelDown:
			s.DropsPrevWeek++
		}
	}
	if ups > 0 {
		s.AvgPause = pauses / time.Duration(ups)
	}
	return s
}
