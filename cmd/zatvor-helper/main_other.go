//go:build !windows

package main

import (
	"fmt"
	"io"
)

func elevated() bool { return false }

func unsupported(stderr io.Writer) int {
	fmt.Fprintln(stderr, "zatvor-helper: runs only on Windows")
	return 1
}

func runService(stderr io.Writer) int               { return unsupported(stderr) }
func runConsole(_ options, _, stderr io.Writer) int { return unsupported(stderr) }
func runCleanup(_, stderr io.Writer) int            { return unsupported(stderr) }
