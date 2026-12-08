package server

import (
	"errors"
	"strings"
)

// Executable names the caller check trusts, in the helper's directory.
const (
	DaemonExe = "zatvord.exe" // full access
	CLIExe    = "zatvor.exe"  // hello and status only
)

// errUntrustedImage refuses a client whose image is not a trusted Zatvor
// executable.
var errUntrustedImage = errors.New("client image is not a trusted Zatvor executable")

// matchImage reports whether a client's raw process image path
// (QueryFullProcessImageName) is the trusted daemon (true) or CLI (false);
// anything else is an error.
//
// The raw path keeps the spelling the client was started with, 8.3 short
// names included (C:\Users\RUNNER~1\...). expand is GetLongPathName: it
// replaces each short component with its long name and leaves every other
// component as it is, so a junction on the path stays a junction-named
// component and never turns into its target. If expand fails the client is
// refused. trusted resolves a trusted executable name in the helper's
// directory (GetFinalPathNameByHandle); an error means not installed.
func matchImage(image string, expand func(string) (string, error), trusted func(name string) (string, error)) (full bool, err error) {
	long, err := expand(image)
	if err != nil || long == "" {
		return false, errUntrustedImage
	}
	for _, c := range []struct {
		name string
		full bool
	}{{DaemonExe, true}, {CLIExe, false}} {
		want, err := trusted(c.name)
		if err != nil {
			continue // not installed
		}
		if sameImagePath(long, want) {
			return c.full, nil
		}
	}
	return false, errUntrustedImage
}

// sameImagePath compares a client's image path (raw, with only its 8.3
// names expanded; never resolved through the file system, which the client
// may control) with the trusted executable's resolved path
// (GetFinalPathNameByHandle), case-insensitively. Only the \\?\ (and
// \\?\UNC\) prefix is removed from either; any other spelling of the same
// file ("..", junctions, unexpanded 8.3 names) does not match: a refused
// zatvord is fail-safe, a wrongly accepted one is not.
func sameImagePath(image, trusted string) bool {
	image, trusted = trimLongPrefix(image), trimLongPrefix(trusted)
	return image != "" && trusted != "" && strings.EqualFold(image, trusted)
}

func trimLongPrefix(p string) string {
	switch {
	case len(p) >= 8 && strings.EqualFold(p[:8], `\\?\UNC\`):
		return `\\` + p[8:]
	case strings.HasPrefix(p, `\\?\`):
		return p[4:]
	}
	return p
}
