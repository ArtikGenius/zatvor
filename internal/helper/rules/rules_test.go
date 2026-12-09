package rules

import (
	"strings"
	"testing"
)

const (
	exe = `C:\Apps\Code\Code.exe`
	sid = "S-1-5-21-1-2-3-1001"
)

func count(rs []Rule, f func(Rule) bool) int {
	n := 0
	for _, r := range rs {
		if f(r) {
			n++
		}
	}
	return n
}

func TestCompileProxyOnly(t *testing.T) {
	rs := Compile("o", sid, []GroupBlock{{Group: "g", Paths: []string{exe}, Level: LevelProxyOnly}})
	if len(rs) != 8 {
		t.Fatalf("want 8 rules (2 per layer x 4), got %d", len(rs))
	}
	for _, r := range rs {
		switch {
		case r.Action == ActionPermit && r.Loopback && r.Weight == 20 && r.Port == 0:
		case r.Action == ActionBlock && !r.Loopback && r.Weight == 10 && r.Port == 0:
		default:
			t.Fatalf("unexpected rule %+v", r)
		}
	}
}

func TestCompileCutDeniesOurPorts(t *testing.T) {
	rs := Compile("o", sid, []GroupBlock{{Group: "g", Paths: []string{exe}, Level: LevelCut, DenyLoopbackPorts: []uint16{1080, 8080}}})
	// connect: 2 deny + permit + block = 4 each x2; accept: 2 each x2
	if len(rs) != 12 {
		t.Fatalf("want 12, got %d", len(rs))
	}
	deny := count(rs, func(r Rule) bool { return r.Weight == 30 })
	if deny != 4 {
		t.Fatalf("deny rules %d", deny)
	}
	for _, r := range rs {
		if r.Weight == 30 && (r.Action != ActionBlock || !r.Loopback || r.Port == 0 ||
			(r.Layer != LayerConnect4 && r.Layer != LayerConnect6)) {
			t.Fatalf("bad deny rule %+v", r)
		}
	}
}

func TestStrongestLevelWins(t *testing.T) {
	rs := Compile("o", sid, []GroupBlock{
		{Group: "a", Paths: []string{exe}, Level: LevelProxyOnly},
		{Group: "b", Paths: []string{strings.ToUpper(exe)}, Level: LevelCut, DenyLoopbackPorts: []uint16{1}},
		{Group: "c", Paths: []string{exe}, Level: LevelCut, DenyLoopbackPorts: []uint16{2, 1}},
		{Group: "d", Paths: []string{exe}, Level: LevelNone},
	})
	if len(rs) != 12 {
		t.Fatalf("want 12 (one path, cut, ports 1,2), got %d", len(rs))
	}
	if n := count(rs, func(r Rule) bool { return r.Weight == 30 && r.Port == 2 }); n != 2 {
		t.Fatalf("port 2 deny %d", n)
	}
	// a proxy-only group must not add ports from a weaker level
	rs = Compile("o", sid, []GroupBlock{
		{Group: "a", Paths: []string{exe}, Level: LevelProxyOnly, DenyLoopbackPorts: []uint16{9}},
		{Group: "b", Paths: []string{exe}, Level: LevelCut, DenyLoopbackPorts: []uint16{1}},
	})
	if count(rs, func(r Rule) bool { return r.Port == 9 }) != 0 {
		t.Fatal("weaker level ports leaked")
	}
}

func TestKeysStable(t *testing.T) {
	in := []GroupBlock{{Group: "g", Paths: []string{exe, `C:\x\y.exe`}, Level: LevelCut, DenyLoopbackPorts: []uint16{5}}}
	a, b := Compile("o1", sid, in), Compile("o1", sid, in)
	if len(a) != len(b) {
		t.Fatal("len")
	}
	seen := map[string]bool{}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("unstable %d", i)
		}
		if len(a[i].Key) != 64 || seen[a[i].Key] {
			t.Fatalf("bad or duplicate key %q", a[i].Key)
		}
		seen[a[i].Key] = true
	}
	c := Compile("o2", sid, in)
	if c[0].Key == a[0].Key {
		t.Fatal("owner not in key")
	}
	if d := Compile("o1", "S-1-5-21-1-2-3-1002", in); d[0].Key == a[0].Key {
		t.Fatal("sid not in key")
	}
	if a[0].GUIDBytes() == a[1].GUIDBytes() {
		t.Fatal("guid collision")
	}
}

func TestValidateRejects(t *testing.T) {
	ok := GroupBlock{Group: "g", Paths: []string{exe}, Level: LevelCut, DenyLoopbackPorts: []uint16{1}}
	if err := Validate([]GroupBlock{ok}); err != nil {
		t.Fatal(err)
	}
	if err := Validate([]GroupBlock{{Group: "g", Paths: []string{`\\srv\share\a.exe`}, Level: LevelNone}}); err != nil {
		t.Fatal(err)
	}
	mk := func(f func(g *GroupBlock)) []GroupBlock { g := ok; f(&g); return []GroupBlock{g} }
	many := make([]string, 257)
	for i := range many {
		many[i] = `C:\a\` + string(rune('a'+i%26)) + strings.Repeat("x", i) + ".exe"
	}
	ports := make([]uint16, 33)
	for i := range ports {
		ports[i] = uint16(i + 1)
	}
	groups := make([]GroupBlock, 65)
	for i := range groups {
		groups[i] = GroupBlock{Group: strings.Repeat("g", i+1), Level: LevelNone}
	}
	cases := map[string][]GroupBlock{
		"relative":   mk(func(g *GroupBlock) { g.Paths = []string{`a\b.exe`} }),
		"drive-rel":  mk(func(g *GroupBlock) { g.Paths = []string{`C:b.exe`} }),
		"dotdot":     mk(func(g *GroupBlock) { g.Paths = []string{`C:\a\..\b.exe`} }),
		"empty path": mk(func(g *GroupBlock) { g.Paths = []string{""} }),
		"too many p": mk(func(g *GroupBlock) { g.Paths = many }),
		"empty id":   mk(func(g *GroupBlock) { g.Group = "" }),
		"bad level":  mk(func(g *GroupBlock) { g.Level = "x" }),
		"ports>32":   mk(func(g *GroupBlock) { g.DenyLoopbackPorts = ports }),
		"dup port":   mk(func(g *GroupBlock) { g.DenyLoopbackPorts = []uint16{1, 1} }),
		"zero port":  mk(func(g *GroupBlock) { g.DenyLoopbackPorts = []uint16{0} }),
		"dup path":   mk(func(g *GroupBlock) { g.Paths = []string{exe, strings.ToLower(exe)} }),
		"dup group":  {ok, ok},
		"groups>64":  groups,
	}
	for name, c := range cases {
		if Validate(c) == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestNoneEmitsNothing(t *testing.T) {
	if rs := Compile("o", sid, []GroupBlock{{Group: "g", Paths: []string{exe}, Level: LevelNone}}); len(rs) != 0 {
		t.Fatalf("got %d", len(rs))
	}
}

func TestCompileCarriesSID(t *testing.T) {
	rs := Compile("o", sid, []GroupBlock{{Group: "g", Paths: []string{exe}, Level: LevelCut, DenyLoopbackPorts: []uint16{1}}})
	if len(rs) == 0 {
		t.Fatal("no rules")
	}
	for _, r := range rs {
		if r.SID != sid {
			t.Fatalf("rule without the owner SID: %+v", r)
		}
	}
}

// TestInDir: a path is in dir when, after the forms Windows treats as the
// same file are undone, it lies in dir or below it.
func TestInDir(t *testing.T) {
	const dir = `C:\Program Files\Zatvor`
	for p, want := range map[string]bool{
		`C:\Program Files\Zatvor\zatvord.exe`: true,
		`c:\program files\zatvor\XRAY.EXE`:    true,
		`C:\Program Files\Zatvor\bin\x.exe`:   true,
		`C:\Program Files\Zatvor/bin/x.exe`:   true,
		`C:\Program Files\\Zatvor\x.exe`:      true,
		`C:\Program Files\.\Zatvor\x.exe`:     true,
		`C:\Program Files\Zatvor.\x.exe`:      true,
		`C:\Program Files\Zatvor \x.exe`:      true,
		`\\?\C:\Program Files\Zatvor\x.exe`:   true,
		`\\.\C:\Program Files\Zatvor\x.exe`:   true,
		`\\?\UNC\srv\share\x.exe`:             false,
		`C:\Program Files\Zatvor2\x.exe`:      false,
		`C:\Program Files\Zatvo\x.exe`:        false,
		`C:\Program Files\Claude\claude.exe`:  false,
		`D:\Program Files\Zatvor\x.exe`:       false,
		`C:\Program Files\Zatvor`:             false, // the directory itself is no app
	} {
		if got := InDir(p, dir); got != want {
			t.Errorf("InDir(%q) = %v, want %v", p, got, want)
		}
	}
	if InDir(`C:\a.exe`, "") {
		t.Error("an empty dir contains nothing")
	}
	if !InDir(`C:\Program Files\Zatvor\x.exe`, `C:\Program Files\Zatvor\`) {
		t.Error("a trailing separator on dir")
	}
	if !InDir(`\\srv\share\zatvor\x.exe`, `\\?\UNC\srv\share\Zatvor`) {
		t.Error("UNC forms")
	}
}

// TestValidateOutside: a block naming a path in our install dir is refused.
func TestValidateOutside(t *testing.T) {
	const dir = `C:\Program Files\Zatvor`
	ok := []GroupBlock{{Group: "g", Paths: []string{exe}, Level: LevelCut}}
	if err := ValidateOutside(ok, dir); err != nil {
		t.Fatalf("ok: %v", err)
	}
	bad := []GroupBlock{{Group: "g", Paths: []string{exe, `C:\Program Files\Zatvor\xray.exe`}, Level: LevelNone}}
	if ValidateOutside(bad, dir) == nil {
		t.Fatal("a path in our install dir was accepted")
	}
	if ValidateOutside(bad, "") != nil {
		t.Fatal("no dir: nothing to refuse")
	}
}
