//go:build !windows

package main

import "errors"

// runWindow opens a window only on Windows.
func runWindow(bool, func()) error { return errors.New("-window is supported on Windows only") }
