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

func TestFilterIDPerRuleAndApp(t *testing.T) {
	rs := compile(t, "o", rules.GroupBlock{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelProxyOnly})
	const long, short = `\device\harddiskvolume3\users\runneradmin\a.exe`, `\device\harddiskvolume3\users\runner~1\a.exe`
	id := FilterID(rs[0], long)
	if FilterID(rs[0], long) != id {
		t.Fatal("FilterID not deterministic")
	}
	if FilterID(rs[0], short) == id || FilterID(rs[1], long) == id {
		t.Fatal("FilterID not distinct per app ID and per rule")
	}
	if id.Data3>>12 != 4 || id.Data4[0]>>6 != 2 {
		t.Fatalf("FilterID %s is not a version 4 RFC 4122 GUID", id)
	}
}

func TestUserSDDL(t *testing.T) {
	got, err := UserSDDL(sid)
	if err != nil {
		t.Fatal(err)
	}
	if want := "O:SYG:SYD:(A;;CCRC;;;" + sid + ")(A;;CCRC;;;AC)(A;;CCRC;;;S-1-15-2-2)"; got != want {
		t.Fatalf("SDDL %q, want %q", got, want)
	}
	for _, bad := range []string{"", "S-1", "S-1-5", "s-1-5-21", "S-1-5-21-1)(A;;CC;;;WD", "S-1-5-21-1 ", "WD", "S-1-5-21-x", "S-1-5--21",
		"S-1-5-21-" + strings.Repeat("1", 200)} {
		if _, err := UserSDDL(bad); err == nil {
			t.Errorf("UserSDDL(%q) accepted", bad)
		}
	}
}

func wants(rs []rules.Rule, apps ...string) []wantFilter {
	var ws []wantFilter
	for _, r := range rs {
		for _, a := range apps {
			ws = append(ws, wantFilter{ID: FilterID(r, a), Rule: r, App: a})
		}
	}
	return ws
}

func haves(ws []wantFilter) []haveFilter {
	var hs []haveFilter
	for _, w := range ws {
		hs = append(hs, haveFilter{ID: w.ID, RuleKey: w.Rule.Key})
	}
	return hs
}

func TestPlan(t *testing.T) {
	a := wants(compile(t, "o", rules.GroupBlock{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelProxyOnly}), "long", "short")
	b := wants(compile(t, "o", rules.GroupBlock{Group: "g", Paths: []string{`C:\a.exe`}, Level: rules.LevelCut, DenyLoopbackPorts: []uint16{9}}), "long", "short")

	add, del := plan(nil, a, nil)
	if len(add) != len(a) || len(del) != 0 {
		t.Fatalf("from empty: add %d del %d", len(add), len(del))
	}
	have := haves(a)
	if add, del := plan(have, a, nil); len(add) != 0 || len(del) != 0 {
		t.Fatalf("same set: add %d del %d", len(add), len(del))
	}
	add, del = plan(have, b, nil)
	// proxy-only -> cut: permit/block rules keep their keys; only the
	// deny-port rules (2 layers x 2 app IDs) are new.
	if len(add) != 4 || len(del) != 0 {
		t.Fatalf("proxy-only -> cut: add %d del %d", len(add), len(del))
	}
	if add, del := plan(have, nil, nil); len(add) != 0 || len(del) != len(have) {
		t.Fatalf("to empty: add %d del %d", len(add), len(del))
	}
	// duplicates in the wanted set are added once
	if add, _ := plan(nil, append(append([]wantFilter{}, a...), a...), nil); len(add) != len(a) {
		t.Fatalf("duplicates: add %d", len(add))
	}
	// duplicates in the existing set are deleted once
	if _, del := plan(append(append([]haveFilter{}, have...), have...), nil, nil); len(del) != len(have) {
		t.Fatalf("duplicate existing: del %d", len(del))
	}
	// The filters of a skipped rule (its key in keep) stay, whatever app ID
	// they were added under; filters without a rule key are not kept.
	keep := map[string]bool{a[0].Rule.Key: true}
	_, del = plan(append(have, haveFilter{ID: GUID{Data1: 1}}), nil, keep)
	for _, g := range del {
		if g == a[0].ID || g == a[1].ID {
			t.Fatalf("deleted %s of a kept rule", g)
		}
	}
	if len(del) != len(have)-2+1 {
		t.Fatalf("with keep: del %d, want %d", len(del), len(have)-1)
	}
}

func TestDriveTailAndDevicePrefix(t *testing.T) {
	for p, want := range map[string]string{
		`C:\Users\RUNNER~1\a.exe`: `\Users\RUNNER~1\a.exe`,
		`c:/x/y.exe`:              `\x\y.exe`,
		`\\server\share\a.exe`:    "",
		`C:a.exe`:                 "",
		`1:\a.exe`:                "",
	} {
		got, ok := driveTail(p)
		if got != want || ok != (want != "") {
			t.Errorf("driveTail(%q) = %q, %v; want %q", p, got, ok, want)
		}
	}
	dev, lower := devicePrefix(`C:\Users\runneradmin\a.exe`, `\device\harddiskvolume3\users\runneradmin\a.exe`)
	if dev != `\device\harddiskvolume3` || !lower {
		t.Fatalf("devicePrefix = %q, %v", dev, lower)
	}
	dev, lower = devicePrefix(`C:\Users\a.exe`, `\Device\HarddiskVolume3\Users\a.exe`)
	if dev != `\Device\HarddiskVolume3` || lower {
		t.Fatalf("devicePrefix (mixed case) = %q, %v", dev, lower)
	}
	for _, id := range []string{`\device\harddiskvolume3\other\a.exe`, `a.exe`, `\??\c:\users\a.exe`, ""} {
		if dev, _ := devicePrefix(`C:\Users\a.exe`, id); dev != "" {
			t.Errorf("devicePrefix(%q) = %q, want none", id, dev)
		}
	}
}
