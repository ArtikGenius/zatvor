//go:build !windows

package client

import "github.com/ArtikGenius/zatvor/internal/helper/pipe"

// There is no helper off Windows: Dial reports pipe.ErrUnsupported, which
// the client shows as "absent".
func defaultDial() (Conn, error) { return nil, pipe.ErrUnsupported }

func defaultVerify(Conn) error { return nil }
