//go:build windows

package protect

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetExtendedTcpTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

const (
	tcpTableOwnerPIDConnections = 4 // TCP_TABLE_OWNER_PID_CONNECTIONS
	afInet                      = 2
	afInet6                     = 23
)

// tcpConns reads the IPv4 and IPv6 connection tables with their owning
// PIDs (GetExtendedTcpTable). Read only; a failure gives no rows.
func tcpConns() []tcpConn {
	out := parseTCP4(extendedTCPTable(afInet))
	return append(out, parseTCP6(extendedTCPTable(afInet6))...)
}

func extendedTCPTable(family uint32) []byte {
	if procGetExtendedTcpTable.Find() != nil {
		return nil
	}
	size := uint32(16 << 10)
	for try := 0; try < 4; try++ {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
			0, uintptr(family), tcpTableOwnerPIDConnections, 0)
		switch windows.Errno(r) {
		case 0:
			return buf[:size]
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += 4 << 10 // the table may grow between the calls
		default:
			return nil
		}
	}
	return nil
}
