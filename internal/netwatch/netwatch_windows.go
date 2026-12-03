package netwatch

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Everything here is read-only: change-notification registrations and table
// reads. No route, adapter, DNS or proxy is ever changed.

const (
	afUnspec = 0
	afInet   = 2

	deviceNotifyCallback   = 2    // DEVICE_NOTIFY_CALLBACK
	pbtAPMSuspend          = 0x04 // PBT_APMSUSPEND
	pbtAPMResumeAutomatic  = 0x12 // PBT_APMRESUMEAUTOMATIC
	errorSuccess           = 0
	nlnsIncomplete         = 1 // NL_NEIGHBOR_STATE: Unreachable 0, Incomplete 1, Probe 2, ...
	ifTableWithoutStats    = windows.MibIfTableNormalWithoutStatistics
	macLen                 = 6
	maxPhysicalAddressSize = 32
)

var (
	iphlpapi = windows.NewLazySystemDLL("iphlpapi.dll")
	powrprof = windows.NewLazySystemDLL("powrprof.dll")

	procGetBestRoute2   = iphlpapi.NewProc("GetBestRoute2")
	procGetIpNetTable2  = iphlpapi.NewProc("GetIpNetTable2")
	procPowerRegister   = powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	procPowerUnregister = powrprof.NewProc("PowerUnregisterSuspendResumeNotification")
)

// subscribers are the live Start calls. The OS callbacks are created once
// (they can never be freed) and fan out to every subscriber.
var (
	subMu       sync.Mutex
	subscribers = map[*subscriber]struct{}{}

	cbOnce                                  sync.Once
	cbIfChange, cbRouteChange, cbPowerEvent uintptr
)

type subscriber struct {
	h   *hub
	raw chan struct{} // cap 1: a pending raw notification is enough
}

func (s *subscriber) notify() {
	select {
	case s.raw <- struct{}{}:
	default:
	}
}

func forEachSubscriber(f func(*subscriber)) {
	subMu.Lock()
	defer subMu.Unlock()
	for s := range subscribers {
		f(s)
	}
}

func initCallbacks() {
	cbOnce.Do(func() {
		cbIfChange = windows.NewCallback(func(_ uintptr, row unsafe.Pointer, _ uintptr) uintptr {
			if row != nil {
				idx := (*windows.MibIpInterfaceRow)(row).InterfaceIndex
				if ignoreIndex(idx) {
					return 0
				}
			}
			forEachSubscriber((*subscriber).notify)
			return 0
		})
		cbRouteChange = windows.NewCallback(func(_ uintptr, row unsafe.Pointer, _ uintptr) uintptr {
			if row != nil {
				idx := (*windows.MibIpForwardRow2)(row).InterfaceIndex
				if ignoreIndex(idx) {
					return 0
				}
			}
			forEachSubscriber((*subscriber).notify)
			return 0
		})
		cbPowerEvent = windows.NewCallback(func(_ uintptr, typ uintptr, _ uintptr) uintptr {
			var k Kind
			switch typ {
			case pbtAPMSuspend:
				k = KindSleep
			case pbtAPMResumeAutomatic:
				k = KindWake
			default:
				return 0
			}
			ev := Event{Kind: k, At: time.Now()}
			forEachSubscriber(func(s *subscriber) { s.h.deliver(ev) })
			return 0
		})
	})
}

// ignoreIndex reports whether changes on the interface with this index are
// to be ignored. If the interface cannot be read (for example it was just
// removed) the change is kept.
func ignoreIndex(index uint32) bool {
	var row windows.MibIfRow2
	row.InterfaceIndex = index
	if err := windows.GetIfEntry2Ex(ifTableWithoutStats, &row); err != nil {
		return false
	}
	return IgnoreAdapter(row.Type, windows.UTF16ToString(row.Alias[:]), windows.UTF16ToString(row.Description[:]))
}

type deviceNotifySubscribeParameters struct {
	Callback uintptr
	Context  uintptr
}

// Registration entry points, replaced in tests.
var (
	notifyIfChange    = windows.NotifyIpInterfaceChange
	notifyRouteChange = windows.NotifyRouteChange2
)

// Start registers for network change and sleep/wake notifications and
// returns the event channel, closed after ctx is cancelled and everything is
// unregistered. See hub for the delivery guarantee.
func Start(ctx context.Context) (<-chan Event, error) {
	initCallbacks()
	s := &subscriber{h: newHub(), raw: make(chan struct{}, 1)}
	// The subscriber is live before anything is registered: a callback the
	// OS runs synchronously during registration only sets the pending
	// flag (non-blocking), and Start holds no lock while registering.
	subMu.Lock()
	subscribers[s] = struct{}{}
	subMu.Unlock()
	unsub := func() {
		subMu.Lock()
		delete(subscribers, s)
		subMu.Unlock()
	}

	var hIf, hRoute windows.Handle
	if err := notifyIfChange(afUnspec, cbIfChange, nil, false, &hIf); err != nil {
		unsub()
		return nil, fmt.Errorf("netwatch: NotifyIpInterfaceChange: %w", err)
	}
	if err := notifyRouteChange(afUnspec, cbRouteChange, nil, false, &hRoute); err != nil {
		_ = windows.CancelMibChangeNotify2(hIf)
		unsub()
		return nil, fmt.Errorf("netwatch: NotifyRouteChange2: %w", err)
	}
	params := &deviceNotifySubscribeParameters{Callback: cbPowerEvent}
	var hPower uintptr
	r, _, _ := procPowerRegister.Call(deviceNotifyCallback, uintptr(unsafe.Pointer(params)), uintptr(unsafe.Pointer(&hPower)))
	if r != errorSuccess {
		_ = windows.CancelMibChangeNotify2(hIf)
		_ = windows.CancelMibChangeNotify2(hRoute)
		unsub()
		return nil, fmt.Errorf("netwatch: PowerRegisterSuspendResumeNotification: %w", windows.Errno(r))
	}

	go func() {
		coalesce(ctx.Done(), s.raw, NetCoalesceWindow, func() {
			s.h.deliver(Event{Kind: KindNet, At: time.Now()})
		})
		unsub()
		_ = windows.CancelMibChangeNotify2(hIf)
		_ = windows.CancelMibChangeNotify2(hRoute)
		procPowerUnregister.Call(hPower)
		runtime.KeepAlive(params) // the registration holds this memory
		s.h.close()
	}()
	return s.h.out, nil
}

// mibIPNetRow2 is MIB_IPNET_ROW2.
type mibIPNetRow2 struct {
	Address          windows.RawSockaddrInet
	InterfaceIndex   uint32
	InterfaceLuid    uint64
	PhysicalAddress  [maxPhysicalAddressSize]byte
	PhysicalLength   uint32
	State            uint32
	Flags            uint8
	ReachabilityTime uint32
}

// mibIPNetTable2 is MIB_IPNET_TABLE2.
type mibIPNetTable2 struct {
	NumEntries uint32
	Table      [1]mibIPNetRow2
}

// GatewayMAC returns the MAC address of the next hop of the default IPv4
// route, lower-case "aa:bb:cc:dd:ee:ff". ErrNoGateway if there is no default
// route with a next hop or no neighbour entry for it.
func GatewayMAC() (string, error) {
	var dest windows.RawSockaddrInet // 0.0.0.0
	dest.Family = afInet
	var best windows.MibIpForwardRow2
	var src windows.RawSockaddrInet
	r, _, _ := procGetBestRoute2.Call(0, 0, 0, uintptr(unsafe.Pointer(&dest)), 0,
		uintptr(unsafe.Pointer(&best)), uintptr(unsafe.Pointer(&src)))
	if r == uintptr(windows.ERROR_NOT_FOUND) || r == uintptr(windows.ERROR_NETWORK_UNREACHABLE) {
		return "", ErrNoGateway
	}
	if r != errorSuccess {
		return "", fmt.Errorf("netwatch: GetBestRoute2: %w", windows.Errno(r))
	}
	if best.DestinationPrefix.PrefixLength != 0 || best.NextHop.Family != afInet {
		return "", ErrNoGateway
	}
	hop := (*windows.RawSockaddrInet4)(unsafe.Pointer(&best.NextHop)).Addr
	if hop == [4]byte{} {
		return "", ErrNoGateway // on-link default route (point-to-point): no next hop
	}

	var table *mibIPNetTable2
	r, _, _ = procGetIpNetTable2.Call(afInet, uintptr(unsafe.Pointer(&table)))
	if r != errorSuccess {
		return "", fmt.Errorf("netwatch: GetIpNetTable2: %w", windows.Errno(r))
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	rows := unsafe.Slice(&table.Table[0], table.NumEntries)
	for i := range rows {
		row := &rows[i]
		if row.Address.Family != afInet || row.InterfaceIndex != best.InterfaceIndex {
			continue
		}
		if (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.Address)).Addr != hop {
			continue
		}
		if row.State <= nlnsIncomplete || row.PhysicalLength != macLen {
			continue
		}
		return formatMAC(row.PhysicalAddress[:macLen]), nil
	}
	return "", ErrNoGateway
}
