package main

import (
	"bytes"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
		want options
	}{
		{nil, true, options{}},
		{[]string{"--cleanup"}, true, options{cleanup: true}},
		{[]string{"--console"}, true, options{console: true}},
		{[]string{"--console", "--pipe", `\\.\pipe\zatvor-helper-test-1`, "--trust-dir", `C:\t`, "--state-dir", `C:\s`}, true,
			options{console: true, pipe: `\\.\pipe\zatvor-helper-test-1`, trustDir: `C:\t`, stateDir: `C:\s`}},
		// Overrides only in console mode.
		{[]string{"--pipe", `\\.\pipe\x`}, false, options{}},
		{[]string{"--trust-dir", `C:\t`}, false, options{}},
		{[]string{"--cleanup", "--trust-dir", `C:\t`}, false, options{}},
		{[]string{"--state-dir", `C:\s`}, false, options{}},
		{[]string{"--cleanup", "--console"}, false, options{}},
		{[]string{"--console", "--pipe", `\\server\pipe\x`}, false, options{}},
		{[]string{"--console", "--pipe", `\\.\pipe\`}, false, options{}},
		{[]string{"--console", "--trust-dir", `relative`}, false, options{}},
		{[]string{"extra"}, false, options{}},
	} {
		var errb bytes.Buffer
		got, err := parseArgs(tc.args, &errb)
		if (err == nil) != tc.ok {
			t.Errorf("%q: err = %v, want ok %v", tc.args, err, tc.ok)
			continue
		}
		if tc.ok && got != tc.want {
			t.Errorf("%q: got %+v, want %+v", tc.args, got, tc.want)
		}
	}
}

func TestConsoleAllowed(t *testing.T) {
	on := env(map[string]string{"ZATVOR_HELPER_CONSOLE_TEST": "1"})
	if err := consoleAllowed(on, true); err != nil {
		t.Fatalf("allowed case refused: %v", err)
	}
	for name, c := range map[string]struct {
		env      func(string) string
		elevated bool
	}{
		"not elevated": {on, false},
		"no env":       {env(nil), true},
		"env not 1":    {env(map[string]string{"ZATVOR_HELPER_CONSOLE_TEST": "true"}), true},
	} {
		if err := consoleAllowed(c.env, c.elevated); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
}

func TestConsoleRefusedExitCode(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"--console"}, env(nil), &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "ZATVOR_HELPER_CONSOLE_TEST") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestNotImplementedBackendIsObvious(t *testing.T) {
	b := notImplementedBackend{}
	if err := b.Apply(nil); err == nil || !strings.Contains(err.Error(), "Task 4") {
		t.Fatalf("Apply err = %v", err)
	}
	if b.Reset([]int{1}) == nil || b.Cleanup() == nil {
		t.Fatal("Reset/Cleanup succeeded")
	}
}
