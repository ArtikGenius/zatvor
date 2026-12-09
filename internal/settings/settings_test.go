package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/gen"
)

func full() Settings {
	return Settings{
		Version:       4,
		Ports:         gen.Ports{Mixed: 10801, Probe: 10802, DevTools: 10803, API: 10804},
		ActiveProfile: "profile-7",
		DevTools:      true,
		LogLevel:      "debug",
		UpdateOnStart: true,
		LocalAPIPort:  10805,
		StartAtLogin:  true,
		UI:            UIPrefs{Lang: "ru", Theme: "dark", HideIP: true},
		Protection: Protection{
			Enabled: true, Mode: ModeProtectionOnly, KeepFrozen: true, OnQuit: OnQuitResume, OnProblem: OnProblemBlockFreeze, CloseAfterSec: 90,
			Groups: []Group{{ID: "g1", Name: "Browsers",
				Apps: []AppRef{{Catalog: "firefox"}, {Path: `C:\x\a.exe`, Args: "-p"}, {Exe: "b.exe"}},
				Rule: Rule{TunnelOnly: true, Countries: []string{"NL"}, CIDRs: []string{"185.12.40.0/24"}}}},
			Trusted:  []TrustedNet{{MAC: "aa:bb:cc:dd:ee:ff", Name: "Home"}},
			Failover: Failover{Enabled: true, Profiles: []string{"p1", "p2"}},
		},
	}
}

func TestRoundTripEveryField(t *testing.T) {
	want := full()
	v := reflect.ValueOf(want)
	for i := 0; i < v.NumField(); i++ { // guards against a new field the test forgets
		if f := v.Field(i); f.Kind() != reflect.Struct && f.IsZero() {
			t.Fatalf("test fixture leaves %s zero", v.Type().Field(i).Name)
		}
	}
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := Save(p, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadWithoutLocalAPIPort(t *testing.T) {
	// A version 1 file written before the field existed.
	p := filepath.Join(t.TempDir(), "settings.json")
	old := `{"version":1,"ports":{"Mixed":10801,"Probe":10802,"DevTools":10803,"API":10804},"activeProfile":"profile-7","devTools":true,"logLevel":"debug","updateOnStart":true}`
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := full()
	want.LocalAPIPort = 0 // none persisted
	want.UI = UIPrefs{Theme: "system"}
	want.Protection = Protection{Mode: "tunnel", CloseAfterSec: 60, OnQuit: "close", OnProblem: "block"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if Defaults().LocalAPIPort != 0 {
		t.Errorf("Defaults persist a local API port")
	}
}

func TestLocalAPIPortJSONName(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := Save(p, full()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["localApiPort"] != 10805.0 {
		t.Errorf("localApiPort = %v in %s, want 10805", m["localApiPort"], raw)
	}
}

func TestLoadAbsentGivesDefaults(t *testing.T) {
	got, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, Defaults()) || got.Version != 4 || got.LogLevel == "" {
		t.Fatalf("got %+v", got)
	}
}

func TestNeverEmptyOverNonEmpty(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := Save(p, full()); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p)
	if err := Save(p, Settings{}); !errors.Is(err, ErrRefuseEmpty) {
		t.Fatalf("err = %v, want ErrRefuseEmpty", err)
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Fatal("file changed")
	}
}

func TestEmptyOverNothingIsAllowed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := Save(p, Settings{}); err != nil {
		t.Fatal(err)
	}
}

func TestSaveKeepsBackup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	a := full()
	if err := Save(p, a); err != nil {
		t.Fatal(err)
	}
	b := full()
	b.ActiveProfile = "profile-8"
	if err := Save(p, b); err != nil {
		t.Fatal(err)
	}
	bak, err := Load(p + ".bak")
	if err != nil || !reflect.DeepEqual(bak, a) {
		t.Fatalf("bak = %+v, %v; want %+v", bak, err, a)
	}
}

func TestCorruptMainKeepsGoodBackup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	a := full()
	if err := Save(p, a); err != nil {
		t.Fatal(err)
	}
	b := full()
	b.LogLevel = "info"
	if err := Save(p, b); err != nil { // .bak = a
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
	if err := Save(p, b); err != nil {
		t.Fatal(err)
	}
	if bak, err := Load(p + ".bak"); err != nil || !reflect.DeepEqual(bak, a) {
		t.Fatalf("good .bak was replaced: %+v, %v", bak, err)
	}
}

func TestCrashBetweenSteps(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	old := full()
	if err := Save(p, old); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("crash")
	afterTemp = func() error { return boom }
	t.Cleanup(func() { afterTemp = nil })
	next := full()
	next.ActiveProfile = "other"
	if err := Save(p, next); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	got, err := Load(p)
	if err != nil || !reflect.DeepEqual(got, old) {
		t.Fatalf("old file: %+v, %v", got, err)
	}
}

func TestNewerVersionRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, []byte(`{"version":999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("err = %v, want ErrNewerVersion", err)
	}
}

func TestEmptyFileIsCorrupt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
}

func TestSaveKeepsNewerFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	const newer = `{"version":999}`
	if err := os.WriteFile(p, []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save(p, full()); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("err = %v, want ErrNewerVersion", err)
	}
	if b, _ := os.ReadFile(p); string(b) != newer {
		t.Fatal("newer file was overwritten")
	}
}

func TestSaveRejectsNewerVersion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	s := full()
	s.Version = CurrentVersion + 1
	if err := Save(p, s); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("err = %v, want ErrNewerVersion", err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("file written")
	}
}

func TestLoadV1Migrates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	old := `{"version":1,"ports":{"Mixed":10801,"Probe":10802,"DevTools":10803,"API":10804},"activeProfile":"profile-7","devTools":true,"logLevel":"debug","updateOnStart":true,"localApiPort":10805}`
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := full()
	want.UI = UIPrefs{Lang: "", Theme: "system"}
	want.Protection = Protection{Mode: "tunnel", CloseAfterSec: 60, OnQuit: "close", OnProblem: "block"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	d := Defaults()
	if d.Version != 4 || !d.StartAtLogin || d.UI.Theme != "system" || d.UI.Lang != "" {
		t.Fatalf("Defaults = %+v", d)
	}
	if err := Save(p, got); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	if !json.Valid(raw) || !contains(raw, `"version": 4`) {
		t.Fatalf("saved file is not version 4: %s", raw)
	}
}

func contains(b []byte, sub string) bool { return strings.Contains(string(b), sub) }

func TestSaveOldVersionWritesCurrent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	in := full()
	in.Version = 1
	in.StartAtLogin = false
	in.UI.Theme = "dark"
	if err := Save(p, in); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 4 || got.StartAtLogin || got.UI.Theme != "dark" {
		t.Fatalf("got %+v", got)
	}
}

func TestMigrateV2ToV3(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	old := `{"version":2,"ports":{"Mixed":10801,"Probe":10802,"DevTools":10803,"API":10804},"activeProfile":"profile-7","devTools":true,"logLevel":"debug","updateOnStart":true,"localApiPort":10805,"startAtLogin":false,"ui":{"lang":"ru","theme":"dark"}}`
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 4 || got.Protection.Enabled || got.Protection.Mode != "tunnel" || got.Protection.OnProblem != OnProblemBlock ||
		got.Protection.CloseAfterSec != 60 || len(got.Protection.Groups) != 0 ||
		got.UI.HideIP || got.UI.Lang != "ru" || got.UI.Theme != "dark" || got.StartAtLogin ||
		got.ActiveProfile != "profile-7" || got.LocalAPIPort != 10805 {
		t.Fatalf("got %+v", got)
	}
	// every protection field round-trips (K31)
	full := full()
	if err := Save(p, full); err != nil {
		t.Fatal(err)
	}
	back, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, full) {
		t.Fatalf("round trip: got %+v, want %+v", back, full)
	}
}

// TestOnQuitMissingReadsClose: a v3 file written before onQuit existed (no
// version bump, the field joined v3 in development) reads "close"; known
// values round-trip.
func TestOnQuitMissingReadsClose(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	old := `{"version":3,"ports":{"Mixed":10801,"Probe":10802,"DevTools":10803,"API":10804},"protection":{"enabled":true,"mode":"tunnel","keepFrozen":true,"closeAfterSec":60}}`
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 4 || got.Protection.OnQuit != OnQuitClose || !got.Protection.KeepFrozen || !got.Protection.Enabled {
		t.Fatalf("got %+v", got)
	}
	for _, v := range []string{OnQuitClose, OnQuitKeep, OnQuitResume} {
		s := got
		s.Protection.OnQuit = v
		if err := Save(p, s); err != nil {
			t.Fatal(err)
		}
		back, err := Load(p)
		if err != nil || back.Protection.OnQuit != v {
			t.Fatalf("%s: %+v %v", v, back.Protection, err)
		}
	}
	if d := Defaults(); d.Protection.OnQuit != OnQuitClose {
		t.Fatalf("default %q", d.Protection.OnQuit)
	}
}

// TestMigrateV3ToV4: a v3 file has no onProblem; it reads "block" (the
// default) and every other protection field stays; known values round-trip.
func TestMigrateV3ToV4(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	old := `{"version":3,"ports":{"Mixed":10801,"Probe":10802,"DevTools":10803,"API":10804},"protection":{"enabled":true,"mode":"protection-only","keepFrozen":true,"onQuit":"keep","closeAfterSec":90}}`
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	pr := got.Protection
	if got.Version != 4 || pr.OnProblem != OnProblemBlock || !pr.Enabled || pr.Mode != ModeProtectionOnly ||
		!pr.KeepFrozen || pr.OnQuit != OnQuitKeep || pr.CloseAfterSec != 90 {
		t.Fatalf("got %+v", got)
	}
	for _, v := range []string{OnProblemBlock, OnProblemBlockFreeze, OnProblemFreeze} {
		s := got
		s.Protection.OnProblem = v
		if err := Save(p, s); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(p)
		if !contains(raw, `"onProblem": "`+v+`"`) {
			t.Fatalf("%s: file %s", v, raw)
		}
		back, err := Load(p)
		if err != nil || back.Protection.OnProblem != v {
			t.Fatalf("%s: %+v %v", v, back.Protection, err)
		}
	}
	if d := Defaults(); d.Protection.OnProblem != OnProblemBlock {
		t.Fatalf("default %q", d.Protection.OnProblem)
	}
}
