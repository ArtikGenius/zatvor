package connreset

import (
	"net/netip"
	"testing"
)

func TestSelect(t *testing.T) {
	pids := pidSet([]int{10, 20})
	a := netip.MustParseAddr
	rows := []Row{
		{PID: 10, State: StateEstablished, Remote: a("192.168.1.5")},      // yes
		{PID: 20, State: StateEstablished, Remote: a("2001:db8::1")},      // yes (v6)
		{PID: 10, State: StateEstablished, Remote: a("127.0.0.1")},        // loopback
		{PID: 10, State: StateEstablished, Remote: a("127.9.9.9")},        // loopback
		{PID: 10, State: StateEstablished, Remote: a("::1")},              // loopback
		{PID: 10, State: StateEstablished, Remote: a("::ffff:127.0.0.1")}, // mapped loopback
		{PID: 10, State: 2, Remote: a("192.168.1.5")},                     // listen
		{PID: 30, State: StateEstablished, Remote: a("192.168.1.5")},      // other pid
		{PID: 10, State: StateEstablished, Remote: a("0.0.0.0")},          // unspecified
	}
	got := Select(rows, pids)
	if len(got) != 2 || got[0] != rows[0] || got[1] != rows[1] {
		t.Fatalf("Select = %+v", got)
	}
	if len(Select(rows, pidSet(nil))) != 0 {
		t.Fatal("empty pid set selected rows")
	}
}
