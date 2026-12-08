//go:build windows

package probe

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// dynamicTimeZoneInformation is DYNAMIC_TIME_ZONE_INFORMATION.
type dynamicTimeZoneInformation struct {
	Bias                        int32
	StandardName                [32]uint16
	StandardDate                windows.Systemtime
	StandardBias                int32
	DaylightName                [32]uint16
	DaylightDate                windows.Systemtime
	DaylightBias                int32
	TimeZoneKeyName             [128]uint16
	DynamicDaylightTimeDisabled uint8
}

var procGetDynamicTimeZoneInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetDynamicTimeZoneInformation")

func windowsZoneKey() string {
	var tz dynamicTimeZoneInformation
	r, _, _ := procGetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&tz)))
	if r == 0xFFFFFFFF { // TIME_ZONE_ID_INVALID
		return ""
	}
	return syscall.UTF16ToString(tz.TimeZoneKeyName[:])
}
