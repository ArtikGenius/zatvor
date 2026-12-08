package catalog

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadShape(t *testing.T) {
	apps := Load()
	byID := map[string]App{}
	for _, a := range apps {
		if a.ID == "" || a.Name == "" || a.NameEN == "" || a.Category == "" {
			t.Errorf("incomplete entry %+v", a)
		}
		if a.Proxy != "system" && a.Proxy != "env" {
			t.Errorf("%s: proxy %q", a.ID, a.Proxy)
		}
		if _, dup := byID[a.ID]; dup {
			t.Errorf("duplicate id %s", a.ID)
		}
		byID[a.ID] = a
	}
	if len(apps) != 17 {
		t.Errorf("%d apps, want 17", len(apps))
	}
	if cc := byID["claude-code"]; len(cc.Args) != 1 || cc.Args[0] != "@anthropic-ai/claude-code" || cc.Proxy != "env" {
		t.Errorf("claude-code: %+v", cc)
	}
}

func TestInstalledReadOnly(t *testing.T) {
	local := t.TempDir()
	dir := filepath.Join(local, "AnthropicClaude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var claude App
	for _, a := range Load() {
		if a.ID == "claude" {
			claude = a
		}
	}
	env := func(k string) string {
		if k == "LOCALAPPDATA" {
			return local
		}
		return ""
	}
	if !Installed(claude, env) {
		t.Fatal("claude should be installed")
	}
	if Installed(claude, func(string) string { return t.TempDir() }) {
		t.Fatal("empty dir must not count")
	}
	if Installed(claude, func(string) string { return "" }) {
		t.Fatal("unset variables must not count")
	}
	ents, _ := os.ReadDir(local)
	if len(ents) != 1 {
		t.Fatalf("Installed created files: %v", ents)
	}
}

func TestInstalledStorePackage(t *testing.T) {
	local := t.TempDir()
	if err := os.MkdirAll(filepath.Join(local, "Packages", "Claude_pzs8sxrjxfjjc"), 0o755); err != nil {
		t.Fatal(err)
	}
	var claude App
	for _, a := range Load() {
		if a.ID == "claude" {
			claude = a
		}
	}
	env := func(k string) string {
		switch k {
		case "LOCALAPPDATA":
			return local
		case "ProgramFiles":
			return filepath.Join(local, "no-such")
		}
		return ""
	}
	if !Installed(claude, env) {
		t.Fatal("a Store Claude (its package data folder) should count as installed")
	}
}
