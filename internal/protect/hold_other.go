//go:build !windows

package protect

import "github.com/ArtikGenius/zatvor/internal/sysapi"

// DefaultHold: only Windows can hold a process; without a hold no child of
// an exited process is adopted.
func DefaultHold(sysapi.ProcID) (ProcHold, error) { return nil, ErrHoldUnsupported }
