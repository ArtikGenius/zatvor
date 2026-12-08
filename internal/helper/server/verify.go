package server

import "strings"

// sameImagePath compares a client's raw process image path (as the kernel
// recorded it, never resolved through the file system, which the client
// may control) with the trusted executable's resolved path
// (GetFinalPathNameByHandle), case-insensitively. Only the \\?\ (and
// \\?\UNC\) prefix is removed from either; any other spelling of the same
// file (8.3 names, "..", junctions) does not match: a refused zatvord is
// fail-safe, a wrongly accepted one is not.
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
