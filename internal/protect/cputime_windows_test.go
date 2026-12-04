//go:build windows

package protect

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// cpuTime is the user plus kernel CPU time of this process.
func cpuTime(t *testing.T) time.Duration {
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(k.Nanoseconds() + u.Nanoseconds())
}
