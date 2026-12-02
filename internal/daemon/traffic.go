package daemon

import (
	"context"
	"strconv"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/xrayrun"
	"github.com/ArtikGenius/zatvor/internal/xraystats"
)

const (
	// sampleEvery is the traffic sampling interval.
	sampleEvery = time.Second
	// statsLogEvery is the shortest time between two logged stats errors.
	statsLogEvery = time.Minute
)

// sampler publishes a traffic event every second while at least one event
// subscriber is connected and the tunnel is up. With no subscriber it holds
// no timer at all: it waits on wake.
type sampler struct {
	clock   xrayrun.Clock
	subs    func() int
	wake    <-chan struct{}
	state   func() engine.State
	tags    func() []string // the outbounds that carry tunnel traffic
	query   func(ctx context.Context, addr string, tags []string) (up, down int64, err error)
	publish func(api.Event)
	logf    func(string, ...any)
}

// queryXray reads the totals from the stats API at addr.
func queryXray(ctx context.Context, addr string, tags []string) (int64, int64, error) {
	return xraystats.Client{Addr: addr, Tags: tags}.Traffic(ctx)
}

type totals struct {
	at       time.Time
	up, down int64
}

func (s *sampler) run(ctx context.Context) {
	var (
		prev    *totals
		lastLog time.Time
	)
	for {
		if s.subs() == 0 {
			prev = nil
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			}
			continue
		}
		tick := s.clock.After(sampleEvery)
		for s.subs() > 0 {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
				continue
			case <-tick:
			}
			tick = s.clock.After(sampleEvery)
			s.sample(ctx, &prev, &lastLog)
		}
	}
}

func (s *sampler) sample(ctx context.Context, prev **totals, lastLog *time.Time) {
	st := s.state()
	if st.Phase != engine.Connected || st.Ports.API == 0 {
		*prev = nil
		return
	}
	now := s.clock.Now()
	up, down, err := s.query(ctx, "127.0.0.1:"+strconv.Itoa(st.Ports.API), s.tags())
	if err != nil {
		if lastLog.IsZero() || now.Sub(*lastLog) >= statsLogEvery {
			*lastLog = now
			s.logf("stats: cannot read the traffic counters")
		}
		return
	}
	t := api.Traffic{UpTotal: up, DownTotal: down}
	// Totals that went down mean Xray restarted: no rate for this sample.
	if p := *prev; p != nil && now.After(p.at) && up >= p.up && down >= p.down {
		el := float64(now.Sub(p.at)) / float64(time.Second)
		t.Up = int64(float64(up-p.up) / el)
		t.Down = int64(float64(down-p.down) / el)
	}
	*prev = &totals{now, up, down}
	s.publish(api.TrafficEvent(t))
}
