package protect

import (
	"encoding/binary"
	"net/netip"
)

// Bypass detection (D4). In system-proxy mode a protected process talks to
// the proxy on loopback only; an established TCP connection of it to any
// other address went around the proxy. It is shown ("не защищён: идёт мимо
// прокси"), never a freeze reason. The TCP tables are only read.

// tcpConn is one row of the TCP table that matters here.
type tcpConn struct {
	pid    int
	remote netip.Addr
	state  uint32
}

// tcpEstablished is MIB_TCP_STATE_ESTAB.
const tcpEstablished = 5

// bypassing returns the pids of conns that have an established connection
// to an address the proxy would have carried, restricted to pids. The
// addresses our system proxy's bypass list sends direct by design are
// left out (sysproxy: <local>, 127.*, 10.*, 172.16-31.*, 192.168.*), with
// link-local and IPv6 unique-local ones: a router page, a NAS or a LAN
// peer is no leak past the VPN (final review I3).
func bypassing(conns []tcpConn, pids []int) map[int]bool {
	want := make(map[int]bool, len(pids))
	for _, p := range pids {
		want[p] = true
	}
	out := map[int]bool{}
	for _, c := range conns {
		if c.state != tcpEstablished || !want[c.pid] || !c.remote.IsValid() {
			continue
		}
		if lan(c.remote.Unmap()) {
			continue
		}
		out[c.pid] = true
	}
	return out
}

// lan: an address that never goes through the proxy: loopback,
// unspecified, private (10/8, 172.16/12, 192.168/16, fc00::/7) or
// link-local.
func lan(a netip.Addr) bool {
	return a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast()
}

// parseTCP4 reads a MIB_TCPTABLE_OWNER_PID: a uint32 count, then rows of
// six uint32 (state, local addr, local port, remote addr, remote port,
// pid); addresses are in network byte order.
func parseTCP4(b []byte) []tcpConn {
	if len(b) < 4 {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(b))
	const row = 24
	var out []tcpConn
	for i := 0; i < n && 4+(i+1)*row <= len(b); i++ {
		r := b[4+i*row:]
		var a [4]byte
		copy(a[:], r[12:16])
		out = append(out, tcpConn{
			state:  binary.LittleEndian.Uint32(r[0:4]),
			remote: netip.AddrFrom4(a),
			pid:    int(binary.LittleEndian.Uint32(r[20:24])),
		})
	}
	return out
}

// parseTCP6 reads a MIB_TCP6TABLE_OWNER_PID: a uint32 count, then rows of
// local addr [16], local scope, local port, remote addr [16], remote scope,
// remote port, state, pid.
func parseTCP6(b []byte) []tcpConn {
	if len(b) < 4 {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(b))
	const row = 56
	var out []tcpConn
	for i := 0; i < n && 4+(i+1)*row <= len(b); i++ {
		r := b[4+i*row:]
		var a [16]byte
		copy(a[:], r[24:40])
		out = append(out, tcpConn{
			remote: netip.AddrFrom16(a),
			state:  binary.LittleEndian.Uint32(r[48:52]),
			pid:    int(binary.LittleEndian.Uint32(r[52:56])),
		})
	}
	return out
}

// DefaultBypass is the bypass check of this OS: off Windows it finds none.
func DefaultBypass(pids []int) map[int]bool {
	if len(pids) == 0 {
		return nil
	}
	return bypassing(tcpConns(), pids)
}
