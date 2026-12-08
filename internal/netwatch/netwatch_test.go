package netwatch

import (
	"context"
	"testing"
	"time"
)

func TestCoalesce(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	raw := make(chan struct{}, 1)
	got := make(chan struct{}, 8)
	go coalesce(done, raw, NetCoalesceWindow, func() { got <- struct{}{} })

	for i := 0; i < 5; i++ { // five raw notifications within 200 ms
		raw <- struct{}{}
		time.Sleep(40 * time.Millisecond)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
	select {
	case <-got:
		t.Fatal("more than one event for one burst")
	case <-time.After(NetCoalesceWindow + 200*time.Millisecond):
	}
	raw <- struct{}{} // a later burst gives a new event
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("no second event")
	}
}

func TestIgnoreVirtualAdapters(t *testing.T) {
	cases := []struct {
		name        string
		ifType      uint32
		alias, desc string
		ignore      bool
	}{
		{"hyper-v switch", 6, "vEthernet (Default Switch)", "Hyper-V Virtual Ethernet Adapter", true},
		{"wsl", 6, "vEthernet (WSL (Hyper-V firewall))", "Hyper-V Virtual Ethernet Adapter #2", true},
		{"docker", 6, "vEthernet (DockerNAT)", "Hyper-V Virtual Ethernet Adapter #3", true},
		{"docker desktop", 6, "Docker", "Docker Network Adapter", true},
		{"vmware", 6, "VMware Network Adapter VMnet1", "VMware Virtual Ethernet Adapter for VMnet1", true},
		{"loopback", 24, "Loopback Pseudo-Interface 1", "Software Loopback Interface 1", true},
		{"teredo", 131, "Teredo Tunneling Pseudo-Interface", "Teredo Tunneling Pseudo-Interface", true},
		{"wintun other vpn", 6, "MyVPN", "Wintun Userspace Tunnel", false},
		{"wireguard", 53, "wg0", "WireGuard Tunnel", false},
		{"tap other vpn", 6, "Ethernet 3", "TAP-Windows Adapter V9", false},
		{"openvpn dco", 6, "OpenVPN Data Channel Offload", "OpenVPN Data Channel Offload", false},
		{"wifi", 71, "Wi-Fi", "Intel(R) Wi-Fi 6 AX201 160MHz", false},
		{"ethernet", 6, "Ethernet", "Realtek PCIe GbE Family Controller", false},
		{"unknown", 53, "Foo", "Bar", false},
	}
	for _, c := range cases {
		if got := IgnoreAdapter(c.ifType, c.alias, c.desc); got != c.ignore {
			t.Errorf("%s: IgnoreAdapter = %v, want %v", c.name, got, c.ignore)
		}
	}
}

func TestHubNeverBlocksAndKeepsLatest(t *testing.T) {
	h := newHub()
	now := time.Now()
	for i := 0; i < 100; i++ { // slow consumer: nobody reads
		h.deliver(Event{Kind: KindNet, At: now.Add(time.Duration(i))})
	}
	h.deliver(Event{Kind: KindSleep, At: now})
	for i := 0; i < 50; i++ {
		h.deliver(Event{Kind: KindNet, At: now.Add(time.Duration(1000 + i))})
	}
	h.deliver(Event{Kind: KindWake, At: now})
	h.close()
	var kinds []Kind
	var lastNet time.Time
	for e := range h.out {
		kinds = append(kinds, e.Kind)
		if e.Kind == KindNet {
			lastNet = e.At
		}
	}
	nets, sleeps, wakes := 0, 0, 0
	for _, k := range kinds {
		switch k {
		case KindNet:
			nets++
		case KindSleep:
			sleeps++
		case KindWake:
			wakes++
		}
	}
	if sleeps != 1 || wakes != 1 {
		t.Fatalf("power events lost: %v", kinds)
	}
	if nets != 2 { // net(s) before sleep were merged, then merged again after
		t.Logf("kinds: %v", kinds)
	}
	if !lastNet.Equal(now.Add(1049)) {
		t.Fatalf("latest net lost: %v", lastNet)
	}
	if kinds[len(kinds)-1] != KindWake {
		t.Fatalf("order: %v", kinds)
	}
}

func TestHubPowerNotDroppedForNet(t *testing.T) {
	h := newHub()
	for i := 0; i < 20; i++ {
		h.deliver(Event{Kind: KindSleep})
		h.deliver(Event{Kind: KindWake})
	}
	h.deliver(Event{Kind: KindNet})
	h.close()
	var last Event
	n := 0
	for e := range h.out {
		last = e
		n++
	}
	if n > eventBuffer || last.Kind != KindNet {
		t.Fatalf("n=%d last=%v", n, last.Kind)
	}
}

func TestStartClosesOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, ok := <-ch:
		for ok { // drain any real event, then expect close
			_, ok = <-ch
		}
	case <-time.After(3 * time.Second):
		t.Fatal("channel not closed after cancel")
	}
}

func TestFanoutDeliversToAll(t *testing.T) {
	in := make(chan Event, 8)
	outs := Fanout(in, 2)
	if len(outs) != 2 {
		t.Fatalf("%d channels", len(outs))
	}
	in <- Event{Kind: KindWake}
	in <- Event{Kind: KindNet}
	for i, o := range outs {
		for _, want := range []Kind{KindWake, KindNet} {
			select {
			case ev := <-o:
				if ev.Kind != want {
					t.Fatalf("out %d: %s, want %s", i, ev.Kind, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("out %d: no %s", i, want)
			}
		}
	}
	close(in)
	for i, o := range outs {
		select {
		case _, ok := <-o:
			if ok {
				t.Fatalf("out %d: event after close", i)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("out %d not closed", i)
		}
	}
}

// A consumer that never reads must not block the producer or the other
// consumer, and its channel keeps the latest event.
func TestFanoutSlowConsumerKeepsLatest(t *testing.T) {
	in := make(chan Event)
	outs := Fanout(in, 2)
	const n = 100
	for i := 0; i < n; i++ {
		k := KindNet
		if i == n-1 {
			k = KindSleep
		}
		select {
		case in <- Event{Kind: k, At: time.Unix(int64(i), 0)}:
		case <-time.After(2 * time.Second):
			t.Fatal("the producer blocked")
		}
		select { // the second consumer keeps up
		case <-outs[1]:
		case <-time.After(2 * time.Second):
			t.Fatal("no event on the fast consumer")
		}
	}
	var last Event
	for len(outs[0]) > 0 {
		last = <-outs[0]
	}
	if last.Kind != KindSleep || !last.At.Equal(time.Unix(n-1, 0)) {
		t.Fatalf("slow consumer's last event = %+v, want the latest", last)
	}
	close(in)
}
