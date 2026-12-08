//go:build !windows

package wfp

import "github.com/ArtikGenius/zatvor/internal/helper/rules"

// Engine is a WFP session; on this OS every method fails with ErrUnsupported.
type Engine struct {
	// Logf, if set, receives what Apply skips.
	Logf func(string, ...any)
}

func Open() (*Engine, error) { return nil, ErrUnsupported }

func (*Engine) Apply([]rules.Rule) error { return ErrUnsupported }
func (*Engine) Cleanup() error           { return ErrUnsupported }
func (*Engine) Count() (int, error)      { return 0, ErrUnsupported }
func (*Engine) Close()                   {}
