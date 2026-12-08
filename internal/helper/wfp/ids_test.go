package wfp

import (
	"strings"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

const sid = "S-1-5-21-1004336348-1177238915-682003330-1001"

func compile(t *testing.T, owner string, bs ...rules.GroupBlock) []rules.Rule {
	t.Helper()
	if err := rules.Validate(bs); err != nil {
		t.Fatal(err)
	}
	return rules.Compile(owner, sid, bs)
}

func TestFixedIDs(t *testing.T) {
	for name, g := range map[string]GUID{"provider": ProviderID, "sublayer": SublayerID} {
		if !strings.HasPrefix(strings.ToLower(g.String()), "{5a7a7f0e-") {
			t.Errorf("%s GUID %s lacks the Zatvor prefix", name, g)
		}
	}
	if ProviderID == SublayerID {
		t.Fatal("provider and sublayer share a GUID")
	}
	if SublayerWeight != 0xFFFF {
		t.Fatalf("sublayer weight %#x", SublayerWeight)
	}
}

func TestFilterIDIsKeyPrefix(t *testing.T) {
	rs := compile(t, "o", rules.GroupBlock{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelProxyOnly})
	id := FilterID(rs[0])
	want := "{" + rs[0].Key[0:8] + "-" + rs[0].Key[8:12] + "-" + rs[0].Key[12:16] + "-" + rs[0].Key[16:20] + "-" + rs[0].Key[20:32] + "}"
	if strings.ToLower(id.String()) != want {
		t.Fatalf("FilterID %s, want %s", id, want)
	}
	if FilterID(rs[0]) != id || FilterID(rs[1]) == id {
		t.Fatal("filter IDs not deterministic or not distinct")
	}
}

func TestUserSDDL(t *testing.T) {
	got, err := UserSDDL(sid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "O:SYG:SYD:(A;;CCRC;;;"+sid+")") {
		t.Fatalf("SDDL %q", got)
	}
	for _, bad := range []string{"", "S-1", "S-1-5", "s-1-5-21", "S-1-5-21-1)(A;;CC;;;WD", "S-1-5-21-1 ", "WD", "S-1-5-21-x", "S-1-5--21",
		"S-1-5-21-" + strings.Repeat("1", 200)} {
		if _, err := UserSDDL(bad); err == nil {
			t.Errorf("UserSDDL(%q) accepted", bad)
		}
	}
}

func TestPlan(t *testing.T) {
	a := compile(t, "o", rules.GroupBlock{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelProxyOnly})
	b := compile(t, "o", rules.GroupBlock{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelCut, DenyLoopbackPorts: []uint16{9}})

	add, del := plan(nil, a)
	if len(add) != len(a) || len(del) != 0 {
		t.Fatalf("from empty: add %d del %d", len(add), len(del))
	}
	var have []GUID
	for _, r := range a {
		have = append(have, FilterID(r))
	}
	if add, del := plan(have, a); len(add) != 0 || len(del) != 0 {
		t.Fatalf("same set: add %d del %d", len(add), len(del))
	}
	add, del = plan(have, b)
	// proxy-only -> cut: permit/block rules keep their keys; only the
	// deny-port rules are new.
	if len(add) != 2 || len(del) != 0 {
		t.Fatalf("proxy-only -> cut: add %d del %d", len(add), len(del))
	}
	if add, del := plan(have, nil); len(add) != 0 || len(del) != len(have) {
		t.Fatalf("to empty: add %d del %d", len(add), len(del))
	}
	// duplicates in the wanted set are added once
	if add, _ := plan(nil, append(append([]rules.Rule{}, a...), a...)); len(add) != len(a) {
		t.Fatalf("duplicates: add %d", len(add))
	}
	// duplicates in the existing set are deleted once
	if _, del := plan(append(append([]GUID{}, have...), have...), nil); len(del) != len(have) {
		t.Fatalf("duplicate existing: del %d", len(del))
	}
}
