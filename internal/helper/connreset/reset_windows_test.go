//go:build windows

package connreset

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"golang.org/x/sys/windows"
)

func TestParseTable4(t *testing.T) {
	b := make([]byte, 4+row4Size)
	le := binary.LittleEndian
	le.PutUint32(b, 1)
	e := b[4:]
	le.PutUint32(e[0:], StateEstablished)
	copy(e[4:8], []byte{10, 0, 0, 2})
	copy(e[8:10], []byte{0x1f, 0x90}) // 8080, network order
	copy(e[12:16], []byte{192, 168, 1, 5})
	copy(e[16:18], []byte{0x01, 0xbb}) // 443
	le.PutUint32(e[20:], 4242)
	rs, err := parseTable(b, windows.AF_INET)
	if err != nil || len(rs) != 1 {
		t.Fatalf("parseTable = %v, %v", rs, err)
	}
	r := rs[0]
	if r.PID != 4242 || r.State != StateEstablished || r.Local != netip.MustParseAddrPort("10.0.0.2:8080") || r.Remote != netip.MustParseAddr("192.168.1.5") {
		t.Fatalf("row %+v", r)
	}
	if r.raw[0] != StateEstablished || r.raw[4] != le.Uint32(e[16:]) {
		t.Fatalf("raw %v", r.raw)
	}
	le.PutUint32(b, 2)
	if _, err := parseTable(b, windows.AF_INET); err == nil {
		t.Fatal("truncated table accepted")
	}
}

func TestResetRejectsBadPID(t *testing.T) {
	if _, err := Reset([]int{0}); err == nil {
		t.Fatal("pid 0 accepted")
	}
}
