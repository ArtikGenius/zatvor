//go:build windows

package main

import (
	"sync"

	"github.com/ArtikGenius/zatvor/internal/helper/connreset"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/helper/wfp"
)

// wfpBackend is the real netBackend. Its WFP session is opened on first
// use and again after a failure, so a helper whose filtering engine was not
// reachable at start still serves (status shows wfp "error" and zatvord
// falls back to freezing) and recovers once it is.
type wfpBackend struct {
	logf func(string, ...any)

	mu sync.Mutex
	e  *wfp.Engine
}

func newNetBackend(logf func(string, ...any)) netBackend { return &wfpBackend{logf: logf} }

func (b *wfpBackend) engine() (*wfp.Engine, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.e != nil {
		return b.e, nil
	}
	e, err := wfp.Open()
	if err != nil {
		return nil, err
	}
	e.Logf = b.logf
	b.e = e
	return e, nil
}

func (b *wfpBackend) Apply(rs []rules.Rule) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	return e.Apply(rs)
}

func (b *wfpBackend) Reset(pids []int) ([]int, error) {
	n, unreset, err := connreset.ResetWithLog(pids, b.logf)
	b.logf("helper: reset %d TCP connections of %d processes (%d not fully)", n, len(pids), len(unreset))
	return unreset, err
}

func (b *wfpBackend) Cleanup() error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	return e.Cleanup()
}

func (b *wfpBackend) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.e != nil {
		b.e.Close()
		b.e = nil
	}
}
