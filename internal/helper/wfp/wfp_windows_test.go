//go:build windows

package wfp

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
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
		"FWPM_FILTER0.providerKey":              {unsafe.Offsetof(h.ProviderKey), 40},
		"FWPM_FILTER0.layerKey":                 {unsafe.Offsetof(h.LayerKey), 64},
		"FWPM_FILTER0.subLayerKey":              {unsafe.Offsetof(h.SublayerKey), 80},
		"FWPM_FILTER0.numFilterConditions":      {unsafe.Offsetof(h.NumFilterConditions), 112},
		"FWPM_FILTER0.filterCondition":          {unsafe.Offsetof(h.FilterConditions), 120},
		"FWPM_FILTER0.providerData.size":        {unsafe.Offsetof(h.ProviderDataSize), 48},
		"FWPM_FILTER0.providerData.data":        {unsafe.Offsetof(h.ProviderData), 56},
		"sizeof FWPM_FILTER_CONDITION0":         {unsafe.Sizeof(c), 40},
		"FWPM_FILTER_CONDITION0.matchType":      {unsafe.Offsetof(c.MatchType), 16},
		"FWPM_FILTER_CONDITION0.conditionValue": {unsafe.Offsetof(c.Value), 24},
		"FWP_CONDITION_VALUE0.type":             {unsafe.Offsetof(c.Value) + unsafe.Offsetof(c.Value.Type), 24},
		"FWP_CONDITION_VALUE0.union":            {unsafe.Offsetof(c.Value) + unsafe.Offsetof(c.Value.Ptr), 32},
		"FWPM_FILTER_ENUM_TEMPLATE0.enumType":   {unsafe.Offsetof(tm.EnumType), 24},
		"FWPM_FILTER_ENUM_TEMPLATE0.actionMask": {unsafe.Offsetof(tm.ActionMask), 56},
		"sizeof FWPM_FILTER_ENUM_TEMPLATE0":     {unsafe.Sizeof(tm), 72},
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
	const app = `\device\x\a.exe`
	user, err := userMatch("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	if loopbackOf(rules.LayerConnect4) != netip.MustParsePrefix("127.0.0.0/8") || loopbackOf(rules.LayerAccept6) != netip.MustParsePrefix("::1/128") {
		t.Fatal("loopback prefixes")
	}
	for _, r := range rs {
		w := toWF(wantFilter{ID: FilterID(r, app), Rule: r, App: app}, user)
		if w.Provider != wf.ProviderID(ProviderID) || w.Sublayer != wf.SublayerID(SublayerID) || w.Persistent {
			t.Fatalf("filter not ours or persistent: %+v", w)
		}
		if windows.GUID(w.ID) != windows.GUID(FilterID(r, app)) || w.Layer != layerOf[r.Layer] || w.Weight != r.Weight || string(w.ProviderData) != r.Key {
			t.Fatalf("identity: %+v for %+v", w, r)
		}
		var hasApp, hasUser, hasLoop, hasPort bool
		for _, m := range w.Conditions {
			switch m.Field {
			case wf.FieldALEAppID:
				hasApp = m.Value == app && m.Op == wf.MatchTypeEqual
			case wf.FieldALEUserID:
				hasUser = true
			case wf.FieldIPRemoteAddress:
				hasLoop = m.Value == loopbackOf(r.Layer) && m.Op == wf.MatchTypeEqual
			case wf.FieldIPRemotePort:
				hasPort = m.Value == r.Port
			}
		}
		if !hasApp || !hasUser || hasLoop != r.Loopback || hasPort != (r.Port != 0) {
			t.Fatalf("conditions of %+v: app %v user %v loop %v port %v", r, hasApp, hasUser, hasLoop, hasPort)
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

// TestAppIDs resolves the app IDs of a temp file (no WFP state is touched:
// FwpmGetAppIdFromFileName0 needs no engine) and of a missing one.
func TestAppIDs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.exe")
	if err := os.WriteFile(p, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	ids, err := appIDs(p)
	if err != nil || len(ids) == 0 {
		t.Fatalf("appIDs(%s) = %q, %v", p, ids, err)
	}
	t.Logf("appIDs(%s) = %q", p, ids)
	seen := map[string]bool{}
	for _, id := range ids {
		if !strings.HasPrefix(strings.ToLower(id), `\device\`) || !strings.HasSuffix(strings.ToLower(id), `\a.exe`) || seen[id] {
			t.Errorf("app ID %q", id)
		}
		seen[id] = true
	}
	for _, missing := range []string{filepath.Join(filepath.Dir(p), "missing.exe"), filepath.Join(filepath.Dir(p), "nodir", "a.exe")} {
		if _, err := appIDs(missing); !errors.Is(err, errNoFile) {
			t.Errorf("appIDs(%s): %v, want errNoFile", missing, err)
		}
	}
}
