//go:build !windows

package netwatch

import "context"

// Start returns a channel that never fires and is closed when ctx ends.
func Start(ctx context.Context) (<-chan Event, error) {
	h := newHub()
	go func() {
		<-ctx.Done()
		h.close()
	}()
	return h.out, nil
}

// GatewayMAC is not supported here.
func GatewayMAC() (string, error) { return "", ErrUnsupported }
