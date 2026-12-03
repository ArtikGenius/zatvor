//go:build !windows

package ptable

type unsupported struct{}

func newTable() Table { return unsupported{} }

func (unsupported) Snapshot() ([]Proc, error) { return nil, ErrUnsupported }
