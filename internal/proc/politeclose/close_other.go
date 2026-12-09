//go:build !windows

package politeclose

import (
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// closeProcs has no implementation off Windows: nothing is asked to close.
func closeProcs(ids []sysapi.ProcID, _ time.Duration) (closed, remaining []sysapi.ProcID) {
	return nil, ids
}
