package netwatch

import (
	"context"
	"errors"
	"regexp"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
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

// The OS may run the callback on the registering thread before the
// registration call returns (initial notification): Start must still
// return promptly, and the event must not be lost.
func TestStartSurvivesSynchronousCallback(t *testing.T) {
	oldIf, oldRoute := notifyIfChange, notifyRouteChange
	defer func() { notifyIfChange, notifyRouteChange = oldIf, oldRoute }()
	notifyIfChange = func(family uint16, cb uintptr, ctx unsafe.Pointer, initial bool, h *windows.Handle) error {
		syscall.SyscallN(cb, 0, 0, 0) // synchronously, like InitialNotification
		syscall.SyscallN(cb, 0, 0, 0)
		return oldIf(family, cb, ctx, initial, h)
	}
	notifyRouteChange = func(family uint16, cb uintptr, ctx unsafe.Pointer, initial bool, h *windows.Handle) error {
		syscall.SyscallN(cb, 0, 0, 0)
		return oldRoute(family, cb, ctx, initial, h)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type res struct {
		ch  <-chan Event
		err error
	}
	done := make(chan res, 1)
	go func() { ch, err := Start(ctx); done <- res{ch, err} }()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		select {
		case ev := <-r.ch:
			if ev.Kind != KindNet {
				t.Fatalf("event %v", ev.Kind)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the synchronous notification was lost")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start blocked")
	}
}
