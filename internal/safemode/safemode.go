// Package safemode decides whether a Zatvor binary may change the system.
//
// In safe mode nothing on the host is touched: system calls go to the
// recorder in package sysapi instead. The build default (ADR 0004, "Release
// builds") is "safe" for dev builds and tests, "live" for the MSI and the
// macOS CLI build, "safe-only" for the portable zip. A safe build refuses
// live mode unless ZATVOR_ALLOW_LIVE=1 is also set (only CI jobs and dev
// runs set it); the MSI build needs no variable (LiveBuild, D8). Any doubt
// resolves to safe, and an unknown build default never resolves to live.
package safemode

import (
	"runtime"
	"strconv"
	"strings"
)

// buildDefault is set at link time:
// -ldflags "-X github.com/ArtikGenius/zatvor/internal/safemode.buildDefault=live"
// Values: "safe", "live", "safe-only". Anything else is refused.
var buildDefault = "safe"

// liveBuild is set at link time by the MSI build only:
// -ldflags "-X github.com/ArtikGenius/zatvor/internal/safemode.liveBuild=1"
// Any other value, including unset, means a dev or portable build.
var liveBuild = ""

// LiveBuild reports whether this binary was linked as an MSI (live) build.
// The daemon's live gate accepts it in place of ZATVOR_ALLOW_LIVE=1 on
// Windows (ADR 0004; Stage 3a D8). Dev builds and the portable safe-only
// build never have it.
func LiveBuild() bool { return liveBuild == "1" }

// Mode is safe or live.
type Mode int

const (
	Safe Mode = iota
	Live
)

func (m Mode) String() string {
	if m == Live {
		return "live"
	}
	return "safe"
}

// Source says where the mode came from.
type Source int

const (
	SourceBuildDefault Source = iota
	SourceEnv
	SourceFlag
	// SourceLiveRefused: live was asked for but this build needs
	// ZATVOR_ALLOW_LIVE=1, which was not set; the mode is safe.
	SourceLiveRefused
	// SourceBuild: the mode comes from the build ("live" or "safe-only"
	// build default), not from a flag or ZATVOR_SAFE.
	SourceBuild
	// SourceSafeOnlyRefused: --live was given to a safe-only build. The
	// mode is safe and the caller must exit 2.
	SourceSafeOnlyRefused
	// SourceBadBuild: the build default is not a known value. The mode is
	// safe and the caller must exit 2.
	SourceBadBuild
)

// Fatal reports whether the caller must refuse to start (exit 2).
func (s Source) Fatal() bool { return s == SourceSafeOnlyRefused || s == SourceBadBuild }

// Message is the text for a fatal source, empty for the others.
func (s Source) Message() string {
	switch s {
	case SourceSafeOnlyRefused:
		return "this build is safe-only"
	case SourceBadBuild:
		return "invalid build default mode"
	}
	return ""
}

func (s Source) String() string {
	switch s {
	case SourceEnv:
		return "env ZATVOR_SAFE"
	case SourceFlag:
		return "flag"
	case SourceLiveRefused:
		return "live refused: ZATVOR_ALLOW_LIVE=1 not set"
	case SourceBuild:
		return "build default"
	case SourceSafeOnlyRefused:
		return "live refused: this build is safe-only"
	case SourceBadBuild:
		return "invalid build default"
	default:
		return "build default"
	}
}

// Resolve picks the mode. Precedence: flag (--safe/--live in every form the
// flag package accepts, including -safe and --live=true), then env
// ZATVOR_SAFE (1 = safe, 0 = live, anything else = safe), then the build
// default. --safe together with --live is safe; a flag value that is not a
// bool is safe; --safe=false and --live=false request nothing and fall
// through to env/default. Args after "--" are not flags. A live result
// in a build whose default is "safe" (dev builds) needs env
// ZATVOR_ALLOW_LIVE=1 exactly; otherwise the result is (Safe,
// SourceLiveRefused).
//
// Build defaults: "safe" is all of the above. "live" (MSI, macOS CLI) is
// live unless --safe or ZATVOR_SAFE=1 (any other non-empty ZATVOR_SAFE value
// except 0 is doubt: safe) and needs no ZATVOR_ALLOW_LIVE; off Windows,
// where live does not exist, it is safe with SourceBuild. "safe-only" (the
// portable zip) is always safe; --live gives SourceSafeOnlyRefused. Any
// other value gives (Safe, SourceBadBuild).
func Resolve(args []string, env func(string) string) (Mode, Source) {
	return resolve(args, env, runtime.GOOS, buildDefault)
}

func resolve(args []string, env func(string) string, goos, def string) (Mode, Source) {
	if env == nil {
		env = func(string) string { return "" }
	}
	switch def {
	case "safe", "live", "safe-only":
	default:
		return Safe, SourceBadBuild
	}
	mode, src := Safe, SourceBuildDefault
	if def == "live" {
		mode, src = Live, SourceBuild
	}

	var sawSafe, sawLive bool
	for _, a := range args {
		if a == "--" {
			break
		}
		name, val, hasVal := parseFlag(a)
		var on bool
		switch {
		case name != "safe" && name != "live":
			continue
		case !hasVal:
			on = true
		default:
			b, err := strconv.ParseBool(val)
			if err != nil {
				sawSafe = true // unparseable value: doubt, so safe
				continue
			}
			on = b
		}
		// --safe=false and --live=false request nothing.
		if on && name == "safe" {
			sawSafe = true
		}
		if on && name == "live" {
			sawLive = true
		}
	}
	if def == "safe-only" {
		if sawLive && !sawSafe {
			return Safe, SourceSafeOnlyRefused
		}
		return Safe, SourceBuild
	}
	switch {
	case sawSafe:
		mode, src = Safe, SourceFlag
	case sawLive:
		mode, src = Live, SourceFlag
	default:
		if v, ok := lookup(env, "ZATVOR_SAFE"); ok {
			src = SourceEnv
			if v == "0" {
				mode = Live
			} else {
				mode = Safe
			}
		}
	}

	if def == "live" {
		if mode == Live && goos != "windows" {
			return Safe, SourceBuild
		}
		return mode, src
	}
	if mode == Live && env("ZATVOR_ALLOW_LIVE") != "1" {
		return Safe, SourceLiveRefused
	}
	return mode, src
}

// lookup treats an empty value as unset, since env funcs such as os.Getenv
// cannot tell the two apart.
func lookup(env func(string) string, key string) (string, bool) {
	v := env(key)
	return v, v != ""
}

// parseFlag splits "-name", "--name", "-name=v" or "--name=v" the way the
// flag package accepts them. Anything else returns name "".
func parseFlag(a string) (name, val string, hasVal bool) {
	switch {
	case strings.HasPrefix(a, "--"):
		a = a[2:]
	case strings.HasPrefix(a, "-"):
		a = a[1:]
	default:
		return "", "", false
	}
	if a == "" || a[0] == '-' {
		return "", "", false
	}
	name, val, hasVal = strings.Cut(a, "=")
	return name, val, hasVal
}
