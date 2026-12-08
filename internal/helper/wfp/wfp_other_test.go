//go:build !windows

package wfp

import (
	"errors"
	"testing"
)

func TestUnsupported(t *testing.T) {
	if _, err := Open(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Open = %v", err)
	}
	var e Engine
	if !errors.Is(e.Apply(nil), ErrUnsupported) || !errors.Is(e.Cleanup(), ErrUnsupported) {
		t.Fatal("methods must fail with ErrUnsupported")
	}
}
