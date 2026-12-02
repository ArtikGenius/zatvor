package daemon

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/gen"
	"github.com/ArtikGenius/zatvor/internal/ojson"
	"github.com/ArtikGenius/zatvor/internal/profile"
)

const (
	latencyTimeout = 5 * time.Second // one probe through one profile
	latencyWorkers = 4               // profiles measured at the same time
)

// Latency measures each profile through its own outbound with its own
// temporary Xray (one profile per run: one invalid profile must not fail the
// others), never through the current tunnel. One test runs at a time.
func (b *backend) Latency(ctx context.Context, ids []string) ([]api.LatencyResult, error) {
	ctx, done, err := b.enter(ctx)
	defer done()
	if err != nil {
		return nil, err
	}
	all := b.Profiles()
	var ps []profile.Profile
	if len(ids) == 0 {
		for _, p := range all {
			if !p.Disabled {
				ps = append(ps, p)
			}
		}
	} else {
		byID := make(map[string]profile.Profile, len(all))
		for _, p := range all {
			byID[p.ID] = p
		}
		seen := map[string]bool{}
		for _, id := range ids {
			p, ok := byID[id]
			if !ok {
				return nil, &api.Error{Code: api.CodeNotFound, Message: "no such profile"}
			}
			if !seen[id] {
				seen[id] = true
				ps = append(ps, p)
			}
		}
	}
	if !b.latBusy.CompareAndSwap(false, true) {
		return nil, &api.Error{Code: api.CodeBusy, Message: "a latency test is already running"}
	}
	defer b.latBusy.Store(false)

	res := make([]api.LatencyResult, len(ps))
	sem := make(chan struct{}, latencyWorkers)
	var wg sync.WaitGroup
	for i, p := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res[i] = b.measureOne(ctx, p)
		}()
	}
	wg.Wait()
	return res, nil
}

func (b *backend) measureOne(ctx context.Context, p profile.Profile) api.LatencyResult {
	r := api.LatencyResult{ID: p.ID}
	ob, err := latencyOutbound(p)
	if err != nil {
		r.Code = engine.CodeBuildFailed
		return r
	}
	out := b.latency(ctx, b.xrayPath, b.geoDir, []*ojson.Object{ob}, "", latencyTimeout)
	switch {
	case len(out) != 1:
		r.Code = api.CodeLatencyFailed
	case out[0].Err == nil:
		ms := int(out[0].RTT / time.Millisecond)
		r.MS = &ms
	case ctx.Err() != nil:
		r.Code = engine.CodeCanceled
	case isTimeout(out[0].Err):
		r.Code = api.CodeLatencyTimeout
	default:
		r.Code = api.CodeLatencyFailed
	}
	return r
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// latencyOutbound builds the profile's config the way a connect does
// (gen.Build) and returns the outbound that carries tunnel traffic: the
// routing source and the ports do not matter for it, so fixed ones are used.
// Helper outbounds a JSON profile chains through (dialerProxy) are not part
// of it.
func latencyOutbound(p profile.Profile) (*ojson.Object, error) {
	p.RoutingSource = profile.Source{Kind: profile.SourcePreset, Preset: profile.PresetAllProxy}
	cfg, rep, err := gen.Build(gen.Input{Profile: p, Ports: gen.Ports{Mixed: 1, Probe: 2, DevTools: 3, API: 4},
		ProbeUser: "u", ProbePass: "p"})
	if err != nil {
		return nil, err
	}
	root, err := ojson.Parse(cfg)
	if err != nil {
		return nil, err
	}
	obj, _ := root.(*ojson.Object)
	if obj == nil || len(rep.ProxyOutbounds) == 0 {
		return nil, errors.New("daemon: no proxy outbound")
	}
	outs, _ := obj.Get("outbounds")
	list, _ := outs.([]any)
	for _, o := range list {
		if ob, ok := o.(*ojson.Object); ok {
			if tag, _ := ob.Get("tag"); tag == rep.ProxyOutbounds[0] {
				return ob, nil
			}
		}
	}
	return nil, errors.New("daemon: the proxy outbound is missing")
}
