package protect

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

func row4(state uint32, remote string, pid uint32) []byte {
	b := make([]byte, 24)
	binary.LittleEndian.PutUint32(b[0:], state)
	a := netip.MustParseAddr(remote).As4()
	copy(b[12:16], a[:])
	binary.LittleEndian.PutUint32(b[20:], pid)
	return b
}

func row6(state uint32, remote string, pid uint32) []byte {
	b := make([]byte, 56)
	a := netip.MustParseAddr(remote).As16()
	copy(b[24:40], a[:])
	binary.LittleEndian.PutUint32(b[48:], state)
	binary.LittleEndian.PutUint32(b[52:], pid)
	return b
}

func table(rows ...[]byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		b = append(b, r...)
	}
	return b
}

func TestBypassFromTCPTable(t *testing.T) {
	conns := parseTCP4(table(
		row4(tcpEstablished, "127.0.0.1", 10), // to the proxy: fine
		row4(tcpEstablished, "93.184.216.34", 11),
		row4(2, "93.184.216.34", 12),              // listening/other state: ignored
		row4(tcpEstablished, "93.184.216.34", 99), // not protected
	))
	conns = append(conns, parseTCP6(table(row6(tcpEstablished, "::1", 13), row6(tcpEstablished, "2001:db8::1", 14)))...)
	got := bypassing(conns, []int{10, 11, 12, 13, 14})
	if len(got) != 2 || !got[11] || !got[14] {
		t.Fatalf("bypass %v, want 11 and 14", got)
	}
	if parseTCP4([]byte{5, 0, 0, 0, 1}) != nil {
		t.Fatal("a short table must give no rows")
	}
}
