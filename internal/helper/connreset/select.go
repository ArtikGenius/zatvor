// Package connreset resets the established TCP connections of given
// processes, so that a new WFP block also stops connections made before it.
//
// Only IPv4 connections can be reset (SetTcpEntry with
// MIB_TCP_STATE_DELETE_TCB); Windows has no reset for IPv6, so IPv6 rows are
// reported as not reset and rely on the block plus the freeze fallback.
// Connections to loopback are never reset (local servers, our own proxy).
package connreset

import (
	"errors"
	"net/netip"
)

// ErrUnsupported is returned on systems other than Windows.
var ErrUnsupported = errors.New("connreset: not supported on this OS")

// TCP states (MIB_TCP_STATE).
const (
	StateEstablished = 5
	stateDeleteTCB   = 12
)

// Row is one TCP connection of the system table.
type Row struct {
	PID    int
	State  uint32
	Local  netip.AddrPort
	Remote netip.Addr
	raw    [5]uint32 // the IPv4 MIB_TCPROW as read, for SetTcpEntry
}

func pidSet(pids []int) map[int]bool {
	m := make(map[int]bool, len(pids))
	for _, p := range pids {
		m[p] = true
	}
	return m
}

// Select returns the rows to reset: established, owned by one of pids, to a
// remote address that is neither loopback nor unspecified.
func Select(rows []Row, pids map[int]bool) []Row {
	var out []Row
	for _, r := range rows {
		rem := r.Remote.Unmap()
		if r.State != StateEstablished || !pids[r.PID] || !rem.IsValid() || rem.IsLoopback() || rem.IsUnspecified() {
			continue
		}
		out = append(out, r)
	}
	return out
}
