package safemode

import "testing"

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolveDevDefaultsSafe(t *testing.T) {
	mode, src := Resolve(nil, envOf(nil))
	if mode != Safe || src != SourceBuildDefault {
		t.Fatalf("got %v (%v), want safe (build default)", mode, src)
	}
	if got := mode.String() + " (" + src.String() + ")"; got != "safe (build default)" {
		t.Fatalf("text = %q", got)
	}
}

func TestResolveLiveRefusedWithoutAllow(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"flag", []string{"--live"}, nil},
		{"single-dash flag", []string{"-live"}, nil},
		{"env", nil, map[string]string{"ZATVOR_SAFE": "0"}},
		{"allow not exactly 1", []string{"--live"}, map[string]string{"ZATVOR_ALLOW_LIVE": "true"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mode, src := Resolve(c.args, envOf(c.env))
			if mode != Safe || src != SourceLiveRefused {
				t.Fatalf("got %v (%v), want safe (live refused)", mode, src)
			}
		})
	}
	// With the allow switch the same request goes through.
	mode, src := Resolve([]string{"--live"}, envOf(map[string]string{"ZATVOR_ALLOW_LIVE": "1"}))
	if mode != Live || src != SourceFlag {
		t.Fatalf("allowed: got %v (%v), want live (flag)", mode, src)
	}
}

func TestResolveEnvOverridesDefault(t *testing.T) {
	allow := map[string]string{"ZATVOR_SAFE": "0", "ZATVOR_ALLOW_LIVE": "1"}
	if mode, src := Resolve(nil, envOf(allow)); mode != Live || src != SourceEnv {
		t.Fatalf("ZATVOR_SAFE=0: got %v (%v), want live (env)", mode, src)
	}
	if mode, src := Resolve(nil, envOf(map[string]string{"ZATVOR_SAFE": "1"})); mode != Safe || src != SourceEnv {
		t.Fatalf("ZATVOR_SAFE=1: got %v (%v), want safe (env)", mode, src)
	}
	// Any other value is doubt: safe.
	if mode, src := Resolve(nil, envOf(map[string]string{"ZATVOR_SAFE": "no", "ZATVOR_ALLOW_LIVE": "1"})); mode != Safe || src != SourceEnv {
		t.Fatalf("ZATVOR_SAFE=no: got %v (%v), want safe (env)", mode, src)
	}
}

func TestResolveFlagWinsOverEnv(t *testing.T) {
	env := envOf(map[string]string{"ZATVOR_SAFE": "0", "ZATVOR_ALLOW_LIVE": "1"})
	if mode, src := Resolve([]string{"--safe"}, env); mode != Safe || src != SourceFlag {
		t.Fatalf("--safe over ZATVOR_SAFE=0: got %v (%v), want safe (flag)", mode, src)
	}
	env = envOf(map[string]string{"ZATVOR_SAFE": "1", "ZATVOR_ALLOW_LIVE": "1"})
	if mode, src := Resolve([]string{"--live"}, env); mode != Live || src != SourceFlag {
		t.Fatalf("--live over ZATVOR_SAFE=1: got %v (%v), want live (flag)", mode, src)
	}
	// Both flags at once: safe wins.
	if mode, src := Resolve([]string{"--live", "--safe"}, env); mode != Safe || src != SourceFlag {
		t.Fatalf("--live --safe: got %v (%v), want safe (flag)", mode, src)
	}
	// Flags after "--" are not flags.
	if mode, src := Resolve([]string{"--", "--live"}, envOf(map[string]string{"ZATVOR_ALLOW_LIVE": "1"})); mode != Safe || src != SourceBuildDefault {
		t.Fatalf("after --: got %v (%v)", mode, src)
	}
}

func TestResolveFlagValueForms(t *testing.T) {
	// Live would win through env if a flag were ignored.
	liveEnv := map[string]string{"ZATVOR_SAFE": "0", "ZATVOR_ALLOW_LIVE": "1"}
	safeEnv := map[string]string{"ZATVOR_SAFE": "1", "ZATVOR_ALLOW_LIVE": "1"}
	cases := []struct {
		args     []string
		env      map[string]string
		wantMode Mode
		wantSrc  Source
	}{
		{[]string{"--safe=true"}, liveEnv, Safe, SourceFlag},
		{[]string{"-safe=true"}, liveEnv, Safe, SourceFlag},
		{[]string{"--safe=1"}, liveEnv, Safe, SourceFlag},
		{[]string{"--safe=T"}, liveEnv, Safe, SourceFlag},
		{[]string{"--safe=maybe"}, liveEnv, Safe, SourceFlag},
		{[]string{"--safe="}, liveEnv, Safe, SourceFlag},
		{[]string{"--live=nope"}, liveEnv, Safe, SourceFlag},
		{[]string{"--live=true", "--safe=true"}, liveEnv, Safe, SourceFlag},
		// --safe=false is not a live request: env/default decide.
		{[]string{"--safe=false"}, liveEnv, Live, SourceEnv},
		{[]string{"--safe=false"}, safeEnv, Safe, SourceEnv},
		{[]string{"--safe=false"}, nil, Safe, SourceBuildDefault},
		// --live=<v> is a live request only when v parses true.
		{[]string{"--live=true"}, safeEnv, Live, SourceFlag},
		{[]string{"-live=1"}, safeEnv, Live, SourceFlag},
		{[]string{"--live=false"}, liveEnv, Live, SourceEnv},
		{[]string{"--live=false"}, safeEnv, Safe, SourceEnv},
		{[]string{"--live=true"}, map[string]string{}, Safe, SourceLiveRefused},
		// Not our flags.
		{[]string{"---live"}, safeEnv, Safe, SourceEnv},
		{[]string{"live"}, safeEnv, Safe, SourceEnv},
		{[]string{"--lively"}, safeEnv, Safe, SourceEnv},
	}
	for _, c := range cases {
		mode, src := Resolve(c.args, envOf(c.env))
		if mode != c.wantMode || src != c.wantSrc {
			t.Errorf("Resolve(%q, %v) = %v (%v), want %v (%v)", c.args, c.env, mode, src, c.wantMode, c.wantSrc)
		}
	}
}

func TestResolveBuildDefaults(t *testing.T) {
	allow := map[string]string{"ZATVOR_ALLOW_LIVE": "1"}
	cases := []struct {
		name string
		def  string
		goos string
		args []string
		env  map[string]string
		mode Mode
		src  Source
	}{
		// safe: today's rules.
		{"safe/plain", "safe", "windows", nil, nil, Safe, SourceBuildDefault},
		{"safe/live without allow", "safe", "windows", []string{"--live"}, nil, Safe, SourceLiveRefused},
		{"safe/live with allow", "safe", "windows", []string{"--live"}, allow, Live, SourceFlag},
		{"safe/env 0 with allow", "safe", "windows", nil, map[string]string{"ZATVOR_SAFE": "0", "ZATVOR_ALLOW_LIVE": "1"}, Live, SourceEnv},
		{"safe/safe and live", "safe", "windows", []string{"--safe", "--live"}, allow, Safe, SourceFlag},
		// live: live on Windows unless asked otherwise.
		{"live/windows plain", "live", "windows", nil, nil, Live, SourceBuild},
		{"live/windows --safe", "live", "windows", []string{"--safe"}, nil, Safe, SourceFlag},
		{"live/windows --safe --live", "live", "windows", []string{"--safe", "--live"}, nil, Safe, SourceFlag},
		{"live/windows --live", "live", "windows", []string{"--live"}, nil, Live, SourceFlag},
		{"live/windows env 1", "live", "windows", nil, map[string]string{"ZATVOR_SAFE": "1"}, Safe, SourceEnv},
		{"live/windows env junk", "live", "windows", nil, map[string]string{"ZATVOR_SAFE": "no"}, Safe, SourceEnv},
		{"live/windows env empty", "live", "windows", nil, map[string]string{"ZATVOR_SAFE": ""}, Live, SourceBuild},
		{"live/windows --safe=junk", "live", "windows", []string{"--safe=maybe"}, nil, Safe, SourceFlag},
		{"live/windows after --", "live", "windows", []string{"--", "--safe"}, nil, Live, SourceBuild},
		{"live/darwin plain", "live", "darwin", nil, nil, Safe, SourceBuild},
		{"live/darwin --live", "live", "darwin", []string{"--live"}, allow, Safe, SourceBuild},
		{"live/darwin env 0", "live", "darwin", nil, map[string]string{"ZATVOR_SAFE": "0"}, Safe, SourceBuild},
		{"live/darwin --safe", "live", "darwin", []string{"--safe"}, nil, Safe, SourceFlag},
		// safe-only: never live.
		{"safe-only/plain", "safe-only", "windows", nil, nil, Safe, SourceBuild},
		{"safe-only/allow env", "safe-only", "windows", nil, allow, Safe, SourceBuild},
		{"safe-only/env 0", "safe-only", "windows", nil, map[string]string{"ZATVOR_SAFE": "0", "ZATVOR_ALLOW_LIVE": "1"}, Safe, SourceBuild},
		{"safe-only/--live", "safe-only", "windows", []string{"--live"}, allow, Safe, SourceSafeOnlyRefused},
		{"safe-only/-live=1", "safe-only", "darwin", []string{"-live=1"}, allow, Safe, SourceSafeOnlyRefused},
		{"safe-only/--safe --live", "safe-only", "windows", []string{"--safe", "--live"}, allow, Safe, SourceBuild},
		{"safe-only/--safe", "safe-only", "windows", []string{"--safe"}, nil, Safe, SourceBuild},
		// anything else: refused, never live.
		{"unknown", "Live", "windows", []string{"--live"}, allow, Safe, SourceBadBuild},
		{"empty", "", "windows", []string{"--live"}, allow, Safe, SourceBadBuild},
		{"junk", "yes", "windows", nil, map[string]string{"ZATVOR_SAFE": "0"}, Safe, SourceBadBuild},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mode, src := resolve(c.args, envOf(c.env), c.goos, c.def)
			if mode != c.mode || src != c.src {
				t.Fatalf("got %v (%v), want %v (%v)", mode, src, c.mode, c.src)
			}
		})
	}
}

func TestBuildDefaultIsSafeInTests(t *testing.T) {
	if buildDefault != "safe" {
		t.Fatalf("buildDefault = %q, tests and dev builds must keep safe", buildDefault)
	}
}

func TestFatalSources(t *testing.T) {
	for _, s := range []Source{SourceSafeOnlyRefused, SourceBadBuild} {
		if !s.Fatal() || s.Message() == "" {
			t.Fatalf("%v must be fatal with a message", s)
		}
	}
	if SourceBuild.Fatal() || SourceLiveRefused.Fatal() {
		t.Fatal("non-fatal sources reported fatal")
	}
}

func TestLiveBuildDefaultsFalse(t *testing.T) {
	if LiveBuild() {
		t.Fatal("LiveBuild() is true without the link-time flag")
	}
}
