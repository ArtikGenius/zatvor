// Package catalog is the embedded list of well-known apps a user can pick
// for a protection group. The data lives in catalog.json.
package catalog

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// App describes one catalog entry.
type App struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`   // Russian
	NameEN   string   `json:"nameEn"` // English
	Category string   `json:"category"`
	Exe      []string `json:"exe,omitempty"`  // image base names
	Args     []string `json:"args,omitempty"` // command-line substrings
	// Paths are files or directories, with %VAR% placeholders; a "*" stands
	// for any part of one path element (a Microsoft Store package folder
	// such as WindowsApps\Claude_1.2.3.0_x64__<publisher>, whose version
	// changes with every update).
	Paths []string `json:"paths,omitempty"`
	// NotUnder are directories, like Paths, where an Exe name does not
	// count: another app ships its own copy there (ChatGPT from the
	// Microsoft Store carries codex.exe), and that copy is part of that
	// app's tree, not this app.
	NotUnder []string `json:"notUnder,omitempty"`
	Services []string `json:"services,omitempty"`
	Proxy    string   `json:"proxy"` // "system" or "env"
}

//go:embed catalog.json
var raw []byte

// Load returns the embedded catalog. A broken embed is a build defect, so
// it panics rather than returning a silently empty list.
func Load() []App {
	var apps []App
	if err := json.Unmarshal(raw, &apps); err != nil {
		panic("catalog: bad catalog.json: " + err.Error())
	}
	return apps
}

// Expand replaces %VAR% placeholders using env. ok is false when a
// variable is unset or empty. Backslashes become the OS separator.
func Expand(path string, env func(string) string) (string, bool) {
	var b strings.Builder
	for {
		i := strings.IndexByte(path, '%')
		if i < 0 {
			b.WriteString(path)
			break
		}
		j := strings.IndexByte(path[i+1:], '%')
		if j < 0 {
			b.WriteString(path)
			break
		}
		v := env(path[i+1 : i+1+j])
		if v == "" {
			return "", false
		}
		b.WriteString(path[:i])
		b.WriteString(v)
		path = path[i+j+2:]
	}
	return strings.ReplaceAll(b.String(), `\`, string(filepath.Separator)), true
}

// Installed reports whether any of the app's Paths exists. It only stats
// (and, for a path with "*", lists the parent directories; WindowsApps
// itself cannot be listed without admin rights, so a Store app also names
// its per-user package data folder).
func Installed(a App, env func(string) string) bool {
	for _, p := range a.Paths {
		full, ok := Expand(p, env)
		if !ok {
			continue
		}
		if strings.Contains(full, "*") {
			if m, _ := filepath.Glob(full); len(m) > 0 {
				return true
			}
			continue
		}
		if _, err := os.Stat(full); err == nil {
			return true
		}
	}
	return false
}
