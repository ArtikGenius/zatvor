package netwatch

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"
)

// Read-only: reads the route and neighbour tables of the runner.
func TestGatewayMACShape(t *testing.T) {
	mac, err := GatewayMAC()
	if errors.Is(err, ErrNoGateway) {
		t.Skip("no default gateway MAC on this machine")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`).MatchString(mac) {
		t.Fatalf("bad MAC shape: %q", mac)
	}
}

// Registers the OS notifications (read-only) and unregisters on cancel.
func TestStartStopWindows(t *testing.T) {
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		ch, err := Start(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		timeout := time.After(5 * time.Second)
		for open := true; open; {
			select {
			case _, open = <-ch:
			case <-timeout:
				t.Fatal("channel not closed after cancel")
			}
		}
	}
}
