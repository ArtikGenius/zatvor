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

// TestUnresetPIDs: the pids that keep a connection Reset cannot end (an
// IPv6 row that Select picks), each once, sorted.
func TestUnresetPIDs(t *testing.T) {
	a := netip.MustParseAddr
	rows6 := []Row{
		{PID: 20, State: StateEstablished, Remote: a("2001:db8::1")},
		{PID: 10, State: StateEstablished, Remote: a("2001:db8::2")},
		{PID: 20, State: StateEstablished, Remote: a("2001:db8::3")},
		{PID: 30, State: StateEstablished, Remote: a("::1")},         // loopback
		{PID: 40, State: StateEstablished, Remote: a("2001:db8::1")}, // not asked
	}
	got := UnresetPIDs(rows6, pidSet([]int{10, 20, 30}))
	if len(got) != 2 || got[0] != 10 || got[1] != 20 {
		t.Fatalf("UnresetPIDs = %v, want [10 20]", got)
	}
	if got := UnresetPIDs(nil, pidSet([]int{10})); len(got) != 0 {
		t.Fatalf("no rows: %v", got)
	}
}
