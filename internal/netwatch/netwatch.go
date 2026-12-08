// Package netwatch reports network changes and sleep/wake transitions, and
// reads the default gateway's MAC address. It is strictly read-only on the
// system: it only registers change notifications and reads tables. It never
// changes routes, adapters, DNS or the proxy.
package netwatch

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// Kind is the type of an Event.
type Kind string

const (
	// KindNet means the network configuration changed (coalesced).
	KindNet Kind = "net"
	// KindSleep means the machine is about to suspend.
	KindSleep Kind = "sleep"
	// KindWake means the machine resumed from suspend.
	KindWake Kind = "wake"
)

// Event is one network or power event.
type Event struct {
	Kind Kind
	At   time.Time
}

var (
	// ErrUnsupported is returned on systems without netwatch support.
	ErrUnsupported = errors.New("netwatch: not supported on this OS")
	// ErrNoGateway means there is no default IPv4 route, or no neighbour
	// entry (MAC) for its next hop.
	ErrNoGateway = errors.New("netwatch: no default gateway MAC")
)

// NetCoalesceWindow is how long raw network notifications are merged into
// one "net" event.
const NetCoalesceWindow = 500 * time.Millisecond

// eventBuffer is the capacity of the channel returned by Start.
const eventBuffer = 8

// Interface types (IANA ifType) used by the adapter filter.
const (
	ifTypeSoftwareLoopback = 24
)

// IgnoreAdapter reports whether network changes on the adapter should be
// ignored. It takes the interface type, alias (friendly name) and
// description, as read from GetIfEntry2 / GetIpInterfaceEntry.
//
// Ignored: loopback, Hyper-V vEthernet, WSL, Docker, other local
// virtualisation switches and the Teredo/ISATAP/6to4 pseudo-tunnels. Not
// ignored, on purpose: the adapter of another VPN (Wintun, WireGuard, TAP,
// OpenVPN and the like), Wi-Fi, Ethernet and anything unknown - a missed
// change is worse than a spurious one.
func IgnoreAdapter(ifType uint32, alias, description string) bool {
	if ifType == ifTypeSoftwareLoopback {
		return true
	}
	text := strings.ToLower(alias + "\n" + description)
	for _, vpn := range keepMarkers {
		if strings.Contains(text, vpn) {
			return false
		}
	}
	for _, v := range ignoreMarkers {
		if strings.Contains(text, v) {
			return true
		}
	}
	return false
}

// Markers of adapters that stay watched even if they also look virtual.
var keepMarkers = []string{"wintun", "wireguard", "tap-windows", "tap-win", "openvpn", "tailscale", "zerotier", "nordlynx", "proton", "mullvad"}

// Markers of virtual and container adapters that are ignored.
var ignoreMarkers = []string{
	"loopback", "vethernet", "hyper-v", "wsl", "docker", "vmware", "virtualbox",
	"vmnet", "teredo", "isatap", "6to4", "wi-fi direct", "bluetooth device",
}

// hub delivers events to the channel without ever blocking its producers.
//
// Guarantee: the channel is buffered (eventBuffer). When the consumer is slow
// and the buffer is full, the pending events are merged: all pending "net"
// events collapse into the latest one, and only if the buffer is still full
// the oldest sleep/wake events are dropped. A new event is therefore never
// lost, and sleep/wake are never dropped in favour of "net".
type hub struct {
	mu     sync.Mutex
	out    chan Event
	closed bool
}

func newHub() *hub { return &hub{out: make(chan Event, eventBuffer)} }

func (h *hub) deliver(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	select {
	case h.out <- ev:
		return
	default:
	}
	// Full. Producers are serialised by mu, so after draining the buffer
	// refilling it with at most cap events cannot block.
	var q []Event
drain:
	for {
		select {
		case e := <-h.out:
			q = append(q, e)
		default:
			break drain
		}
	}
	q = merge(append(q, ev), cap(h.out))
	for _, e := range q {
		h.out <- e
	}
}

// merge keeps only the latest "net" event and, if the queue is still longer
// than limit, drops the oldest non-net events.
func merge(q []Event, limit int) []Event {
	last := -1
	for i, e := range q {
		if e.Kind == KindNet {
			last = i
		}
	}
	out := q[:0:0]
	for i, e := range q {
		if e.Kind == KindNet && i != last {
			continue
		}
		out = append(out, e)
	}
	for len(out) > limit {
		for i, e := range out {
			if e.Kind != KindNet {
				out = append(out[:i], out[i+1:]...)
				break
			}
		}
	}
	return out
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.out)
	}
}

// coalesce turns raw notifications into one "net" event per window: the
// first raw notification opens the window, the rest inside it are absorbed,
// and one event is emitted when it ends. It returns when ctx is done.
func coalesce(done <-chan struct{}, raw <-chan struct{}, window time.Duration, emit func()) {
	for {
		select {
		case <-done:
			return
		case <-raw:
		}
		t := time.NewTimer(window)
	wait:
		for {
			select {
			case <-done:
				t.Stop()
				return
			case <-raw:
			case <-t.C:
				break wait
			}
		}
		emit()
	}
}

// formatMAC renders a hardware address as lower-case "aa:bb:cc:dd:ee:ff".
func formatMAC(b []byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, len(b)*3)
	for i, v := range b {
		if i > 0 {
			out = append(out, ':')
		}
		out = append(out, hex[v>>4], hex[v&15])
	}
	return string(out)
}

// Fanout copies every event of in to n new channels, each buffered like the
// channel of Start (8) and never blocking the producer: a full channel
// merges its pending events as hub.deliver does, so the latest event is
// never lost and a slow consumer never delays the others. The channels are
// closed when in is closed.
func Fanout(in <-chan Event, n int) []<-chan Event {
	hubs := make([]*hub, n)
	outs := make([]<-chan Event, n)
	for i := range hubs {
		hubs[i] = newHub()
		outs[i] = hubs[i].out
	}
	go func() {
		for ev := range in {
			for _, h := range hubs {
				h.deliver(ev)
			}
		}
		for _, h := range hubs {
			h.close()
		}
	}()
	return outs
}
