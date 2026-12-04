//go:build !windows

package main

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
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

// N3: a Ctrl+C that came while the command ran (and that it survived) does
// not end the wait for the command's child processes.
func TestRunOldInterruptDoesNotEndTheWait(t *testing.T) {
	withCreated(t)
	t.Setenv("ZATVOR_TEST_HELPER", "intsleep")
	var n int
	var mu sync.Mutex
	f := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/run/check": serve(200, `{"allowed":true}`),
		"POST /v1/run": func(w http.ResponseWriter, _ *http.Request) {
			go func() { // after the command started
				time.Sleep(300 * time.Millisecond)
				_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
			}()
			writeJSON(w, 200, okReg)
		},
		"GET /v1/run/x": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			n++
			done := n >= 4
			mu.Unlock()
			writeJSON(w, 200, `{"id":"x","done":`+strconv.FormatBool(done)+`,"closed":false}`)
		},
	})
	code, _, errOut := runCLI(t, f.dataDir)
	mu.Lock()
	polls := n
	mu.Unlock()
	if code != 0 || polls < 4 || !strings.Contains(errOut, "ждём") {
		t.Fatalf("run = %d %q after %d status reads, want to wait until the group was done", code, errOut, polls)
	}
}
