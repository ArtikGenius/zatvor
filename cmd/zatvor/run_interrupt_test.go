//go:build !windows

package main

import (
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// M2: Ctrl+C that arrives while the command is registered, before it is
// resumed, ends the run and the child (exit 130); the child never runs on
// without an owner.
func TestRunInterruptBeforeResumeStopsChild(t *testing.T) {
	withCreated(t)
	t.Setenv("ZATVOR_TEST_HELPER", "sleep")
	f := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/run/check": serve(200, `{"allowed":true}`),
		"POST /v1/run": func(w http.ResponseWriter, _ *http.Request) {
			_ = syscall.Kill(os.Getpid(), syscall.SIGINT) // caught by run, not fatal
			time.Sleep(200 * time.Millisecond)
			writeJSON(w, 200, okReg)
		},
		"GET /v1/run/x": serve(200, `{"id":"x","done":true,"closed":false}`),
	})
	start := time.Now()
	code, _, errOut := runCLI(t, f.dataDir)
	if code != 130 || !strings.Contains(errOut, "interrupted") || time.Since(start) > 15*time.Second {
		t.Fatalf("run = %d %q after %v, want 130 and the child stopped", code, errOut, time.Since(start))
	}
}
