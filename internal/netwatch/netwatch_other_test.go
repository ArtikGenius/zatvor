//go:build !windows

package netwatch

import (
	"errors"
	"testing"
)

func TestGatewayMACUnsupported(t *testing.T) {
	if _, err := GatewayMAC(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}
