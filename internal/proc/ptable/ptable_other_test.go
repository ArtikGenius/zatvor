//go:build !windows

package ptable

import (
	"errors"
	"testing"
)

func TestSnapshotUnsupported(t *testing.T) {
	if _, err := New().Snapshot(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
}
