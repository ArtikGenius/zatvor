//go:build systemtest && windows

package server

import "golang.org/x/sys/windows"

// TargetInfoOf reads a process's TargetInfo, for the system tests.
func TargetInfoOf(pid int) (TargetInfo, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return TargetInfo{}, err
	}
	defer windows.CloseHandle(h)
	return targetInfo(h)
}

// LongPath and FinalPath are the two sides of the caller check's image
// comparison, for the system tests' diagnostics.
func LongPath(p string) (string, error)  { return longPath(p) }
func FinalPath(p string) (string, error) { return finalPath(p) }
