//go:build windows

package connreset

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modiphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modiphlpapi.NewProc("GetExtendedTcpTable")
	procSetTcpEntry         = modiphlpapi.NewProc("SetTcpEntry")
)

const (
	tcpTableOwnerPIDAll = 5 // TCP_TABLE_OWNER_PID_ALL
	maxTableTries       = 8
)

// Reset resets every established IPv4 TCP connection of pids to a
// non-loopback remote and returns how many it reset. IPv6 connections are
// not reset (Windows has no API for it); see ResetWithLog.
func Reset(pids []int) (n int, err error) {
	n, _, err = ResetWithLog(pids, nil)
	return n, err
}

// ResetWithLog is Reset that also returns the pids it could not fully
// reset: those that hold an IPv6 connection to a non-loopback remote, or
// every pid when the IPv6 table cannot be read. It reports them, and the
// rows it failed to reset, to logf (if not nil).
func ResetWithLog(pids []int, logf func(string, ...any)) (n int, unreset []int, err error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	for _, p := range pids {
		if p <= 0 {
			return 0, nil, fmt.Errorf("connreset: invalid pid %d", p)
		}
	}
	set := pidSet(pids)
	rows4, err := table(windows.AF_INET)
	if err != nil {
		return 0, nil, err
	}
	var errs []error
	for _, r := range Select(rows4, set) {
		row := r.raw
		row[0] = stateDeleteTCB
		if err := callErr(procSetTcpEntry, uintptr(unsafe.Pointer(&row[0]))); err != nil {
			if errors.Is(err, windows.ERROR_NOT_FOUND) {
				continue // closed meanwhile
			}
			logf("connreset: pid %d %s -> %s: %v", r.PID, r.Local, r.Remote, err)
			if len(errs) < 4 {
				errs = append(errs, err)
			}
			continue
		}
		n++
	}
	if rows6, err := table(windows.AF_INET6); err != nil {
		logf("connreset: reading the IPv6 table: %v; no pid counts as reset", err)
		unreset = slices.Clone(pids)
		slices.Sort(unreset)
		unreset = slices.Compact(unreset)
	} else if unreset = UnresetPIDs(rows6, set); len(unreset) > 0 {
		logf("connreset: %d processes keep IPv6 connections that cannot be reset", len(unreset))
	}
	if len(errs) > 0 {
		return n, unreset, fmt.Errorf("connreset: %w", errors.Join(errs...))
	}
	return n, unreset, nil
}

// uintptrescapes keeps pointers passed as uintptr alive and unmoved until the call returns.
//
//go:uintptrescapes
func callErr(p *windows.LazyProc, args ...uintptr) error {
	if err := p.Find(); err != nil {
		return err
	}
	r, _, _ := syscall.SyscallN(p.Addr(), args...)
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

// table reads the TCP table of family af with owning PIDs.
func table(af uint32) ([]Row, error) {
	size := uint32(16 << 10)
	for range maxTableTries {
		buf := make([]byte, size)
		err := callErr(procGetExtendedTcpTable, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
			0, uintptr(af), tcpTableOwnerPIDAll, 0)
		if errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			size += 4 << 10 // the table may grow before the next call
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("connreset: GetExtendedTcpTable: %w", err)
		}
		return parseTable(buf[:size], af)
	}
	return nil, errors.New("connreset: TCP table keeps growing")
}

// Row sizes: MIB_TCPROW_OWNER_PID, MIB_TCP6ROW_OWNER_PID.
const (
	row4Size = 24
	row6Size = 56
)

func parseTable(b []byte, af uint32) ([]Row, error) {
	if len(b) < 4 {
		return nil, errors.New("connreset: short TCP table")
	}
	le := binary.LittleEndian
	n := int(le.Uint32(b))
	rs, off := row4Size, 4
	if af == windows.AF_INET6 {
		rs = row6Size
	}
	if n < 0 || n > (len(b)-off)/rs {
		return nil, errors.New("connreset: truncated TCP table")
	}
	out := make([]Row, 0, n)
	for i := range n {
		e := b[off+i*rs : off+(i+1)*rs]
		var r Row
		if af == windows.AF_INET {
			for j := range r.raw {
				r.raw[j] = le.Uint32(e[4*j:])
			}
			r.State = r.raw[0]
			r.Local = netip.AddrPortFrom(netip.AddrFrom4([4]byte(e[4:8])), port(e[8:12]))
			r.Remote = netip.AddrFrom4([4]byte(e[12:16]))
			r.PID = int(le.Uint32(e[20:24]))
		} else {
			r.Local = netip.AddrPortFrom(netip.AddrFrom16([16]byte(e[0:16])), port(e[20:24]))
			r.Remote = netip.AddrFrom16([16]byte(e[24:40]))
			r.State = le.Uint32(e[48:52])
			r.PID = int(le.Uint32(e[52:56]))
		}
		out = append(out, r)
	}
	return out, nil
}

// port reads a port DWORD: network byte order in its first two bytes.
func port(b []byte) uint16 { return binary.BigEndian.Uint16(b[0:2]) }
