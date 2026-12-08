package main

import (
	"strings"
	"testing"
)

func TestDirSecurityTrusted(t *testing.T) {
	sy := aceInfo{allow: true, sid: sidSystem, mask: 0x1f01ff}
	ba := aceInfo{allow: true, sid: sidAdmins, mask: 0x1f01ff}
	buRead := aceInfo{allow: true, sid: sidUsers, mask: usersReadMask}
	good := dirSecurity{owner: sidSystem, hasDACL: true, protected: true, aces: []aceInfo{sy, ba}}
	if err := good.trusted(false); err != nil {
		t.Fatalf("our own helper dir refused: %v", err)
	}
	withRead := good
	withRead.aces = []aceInfo{sy, ba, buRead}
	if err := withRead.trusted(true); err != nil {
		t.Fatalf("our own Zatvor dir refused: %v", err)
	}
	ownerBA := good
	ownerBA.owner = sidAdmins
	if err := ownerBA.trusted(false); err != nil {
		t.Fatalf("owner Administrators refused: %v", err)
	}
	denyAll := good
	denyAll.aces = []aceInfo{{allow: false, sid: sidOther, mask: 0x1f01ff}, sy, ba}
	if err := denyAll.trusted(false); err != nil {
		t.Fatalf("a deny ACE refused: %v", err)
	}

	for name, d := range map[string]struct {
		sec       dirSecurity
		usersRead bool
	}{
		"user owner":           {dirSecurity{owner: sidOther, hasDACL: true, protected: true, aces: []aceInfo{sy, ba}}, false},
		"Users owner":          {dirSecurity{owner: sidUsers, hasDACL: true, protected: true, aces: []aceInfo{sy, ba}}, false},
		"no DACL":              {dirSecurity{owner: sidSystem}, false},
		"inherited DACL":       {dirSecurity{owner: sidSystem, hasDACL: true, aces: []aceInfo{sy, ba}}, false},
		"user ACE":             {dirSecurity{owner: sidSystem, hasDACL: true, protected: true, aces: []aceInfo{sy, ba, {allow: true, sid: sidOther, mask: 1}}}, false},
		"Users read in helper": {dirSecurity{owner: sidSystem, hasDACL: true, protected: true, aces: []aceInfo{sy, ba, buRead}}, false},
		"Users write":          {dirSecurity{owner: sidSystem, hasDACL: true, protected: true, aces: []aceInfo{sy, ba, {allow: true, sid: sidUsers, mask: usersReadMask | 0x2}}}, true},
		"Users add subdir":     {dirSecurity{owner: sidSystem, hasDACL: true, protected: true, aces: []aceInfo{sy, ba, {allow: true, sid: sidUsers, mask: 0x4}}}, true},
		"unknown ACE type":     {dirSecurity{owner: sidSystem, hasDACL: true, protected: true, aces: []aceInfo{sy, ba, {other: true, sid: sidSystem}}}, false},
	} {
		if err := d.sec.trusted(d.usersRead); err == nil {
			t.Errorf("%s: trusted", name)
		}
	}
}

func TestAsideName(t *testing.T) {
	a := asideName(`C:\ProgramData\Zatvor`)
	b := asideName(`C:\ProgramData\Zatvor`)
	if a == b || !strings.HasPrefix(a, `C:\ProgramData\Zatvor.untrusted-`) || len(a) != len(`C:\ProgramData\Zatvor.untrusted-`)+16 {
		t.Fatalf("aside names %q %q", a, b)
	}
}

func TestDirSDDL(t *testing.T) {
	if got := dirSDDL("SY", false); got != "O:SYD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" {
		t.Fatalf("helper dir SDDL %q", got)
	}
	if got := dirSDDL("BA", true); got != "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)" {
		t.Fatalf("Zatvor dir SDDL %q", got)
	}
}
