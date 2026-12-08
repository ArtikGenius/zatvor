//go:build windows

package wfp

import (
	"net/netip"
	"testing"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

// TestLayouts pins the 64-bit C layouts this package reads WFP memory with.
func TestLayouts(t *testing.T) {
	var h fwpmFilter0Head
	var c fwpmFilterCondition0
	var tm fwpmFilterEnumTemplate0
	for name, got := range map[string][2]uintptr{
		"FWPM_FILTER0.providerKey":                  {unsafe.Offsetof(h.ProviderKey), 40},
		"FWPM_FILTER0.layerKey":                     {unsafe.Offsetof(h.LayerKey), 64},
		"FWPM_FILTER0.subLayerKey":                  {unsafe.Offsetof(h.SublayerKey), 80},
		"FWPM_FILTER0.numFilterConditions":          {unsafe.Offsetof(h.NumFilterConditions), 112},
		"FWPM_FILTER0.filterCondition":              {unsafe.Offsetof(h.FilterConditions), 120},
		"sizeof FWPM_FILTER_CONDITION0":             {unsafe.Sizeof(c), 32},
		"FWPM_FILTER_CONDITION0.conditionValue.val": {unsafe.Offsetof(c.Value), 24},
		"FWPM_FILTER_ENUM_TEMPLATE0.enumType":       {unsafe.Offsetof(tm.EnumType), 24},
		"FWPM_FILTER_ENUM_TEMPLATE0.actionMask":     {unsafe.Offsetof(tm.ActionMask), 56},
		"sizeof FWPM_FILTER_ENUM_TEMPLATE0":         {unsafe.Sizeof(tm), 72},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %d, want %d", name, got[0], got[1])
		}
	}
	if _, err := sessionHandle(&wf.Session{}); err == nil {
		t.Fatal("sessionHandle of a zero session must fail")
	}
}

func TestToWF(t *testing.T) {
	rs := rules.Compile("o", "S-1-5-21-1-2-3-1001", []rules.GroupBlock{{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelCut, DenyLoopbackPorts: []uint16{9}}})
	app := &wf.Match{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: `\device\x\a.exe`}
	user, err := userMatch("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	if loopbackOf(rules.LayerConnect4) != netip.MustParsePrefix("127.0.0.0/8") || loopbackOf(rules.LayerAccept6) != netip.MustParsePrefix("::1/128") {
		t.Fatal("loopback prefixes")
	}
	for _, r := range rs {
		w := toWF(r, []*wf.Match{app, user})
		if w.Provider != wf.ProviderID(ProviderID) || w.Sublayer != wf.SublayerID(SublayerID) || w.Persistent {
			t.Fatalf("filter not ours or persistent: %+v", w)
		}
		if windows.GUID(w.ID) != windows.GUID(FilterID(r)) || w.Layer != layerOf[r.Layer] || w.Weight != r.Weight {
			t.Fatalf("identity: %+v for %+v", w, r)
		}
		var hasUser, hasLoop, hasPort bool
		for _, m := range w.Conditions {
			switch m.Field {
			case wf.FieldALEUserID:
				hasUser = true
			case wf.FieldIPRemoteAddress:
				hasLoop = m.Value == loopbackOf(r.Layer) && m.Op == wf.MatchTypeEqual
			case wf.FieldIPRemotePort:
				hasPort = m.Value == r.Port
			}
		}
		if !hasUser || hasLoop != r.Loopback || hasPort != (r.Port != 0) {
			t.Fatalf("conditions of %+v: user %v loop %v port %v", r, hasUser, hasLoop, hasPort)
		}
		switch r.Action {
		case rules.ActionPermit:
			if w.Action != wf.ActionPermit || w.HardAction {
				t.Fatalf("permit must be soft: %+v", w)
			}
		case rules.ActionBlock:
			if w.Action != wf.ActionBlock || !w.HardAction {
				t.Fatalf("block must be hard: %+v", w)
			}
		}
	}
}
