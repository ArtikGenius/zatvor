package server

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	secur32                       = windows.NewLazySystemDLL("secur32.dll")
	procLsaEnumerateLogonSessions = secur32.NewProc("LsaEnumerateLogonSessions")
	procLsaFreeReturnBuffer       = secur32.NewProc("LsaFreeReturnBuffer")

	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procGetTickCount64 = kernel32.NewProc("GetTickCount64")
)

// LogonSessions is the real Deps.Sessions: the LUIDs (LogonKey form) of the
// logon sessions that exist now (LsaEnumerateLogonSessions), or nil if
// they cannot be listed.
func LogonSessions() map[string]bool {
	m, err := logonSessions()
	if err != nil {
		return nil
	}
	return m
}

func logonSessions() (map[string]bool, error) {
	if err := procLsaEnumerateLogonSessions.Find(); err != nil {
		return nil, err
	}
	var count uint32
	var list *windows.LUID
	r, _, _ := procLsaEnumerateLogonSessions.Call(uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&list)))
	if st := windows.NTStatus(r); st != windows.STATUS_SUCCESS {
		return nil, fmt.Errorf("LsaEnumerateLogonSessions: %w", st)
	}
	defer procLsaFreeReturnBuffer.Call(uintptr(unsafe.Pointer(list)))
	m := make(map[string]bool, count)
	for _, l := range unsafe.Slice(list, count) {
		m[LogonKey(l)] = true
	}
	return m, nil
}

// BootClock is the real Clock: now minus GetTickCount64, to the minute.
type BootClock struct{}

func (BootClock) BootTime() time.Time {
	r, _, _ := procGetTickCount64.Call()
	return time.Now().Add(-time.Duration(r) * time.Millisecond).Round(time.Minute)
}
