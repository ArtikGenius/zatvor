//go:build !windows

package connreset

// Reset is not supported on this OS.
func Reset([]int) (int, error) { return 0, ErrUnsupported }

// ResetWithLog is not supported on this OS.
func ResetWithLog([]int, func(string, ...any)) (int, []int, error) { return 0, nil, ErrUnsupported }
