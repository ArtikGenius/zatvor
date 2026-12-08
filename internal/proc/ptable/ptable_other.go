//go:build !windows

package ptable

import "time"

type unsupported struct{}

func newTable() Table { return unsupported{} }

func (unsupported) Snapshot() ([]Proc, error) { return nil, ErrUnsupported }

func created(int) (time.Time, error) { return time.Time{}, ErrUnsupported }
