package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The protection words the popup shows besides API error codes: an app
// status, the reason a group is frozen, a view warning, a notice kind. The
// lists are read from the Go constants, so a new one cannot ship without a
// ru and an en text (the page never shows a raw code).
var (
	statusConst  = regexp.MustCompile(`\bStatus[A-Za-z]*\s*=\s*"([a-z0-9_]+)"`)
	reasonConst  = regexp.MustCompile(`\b[Rr]eason[A-Za-z]*\s*=\s*"([a-z0-9_]+)"`)
	warningConst = regexp.MustCompile(`\bwarning[A-Za-z]*\s*=\s*"([a-z0-9_]+)"`)
	noticeConst  = regexp.MustCompile(`\bNotice[A-Za-z]*\s*=\s*"([a-z0-9_]+)"`)
)

func constants(t *testing.T, rel string, re *regexp.Regexp) []string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range re.FindAllSubmatch(src, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

// TestUICatalogHasProtectionWords: every app status, freeze reason, warning
// and notice kind has a text (and, for a reason, a hint) in both languages.
func TestUICatalogHasProtectionWords(t *testing.T) {
	type group struct {
		file    string
		re      *regexp.Regexp
		keys    func(code string) []string
		atLeast int
	}
	one := func(prefix string) func(string) []string {
		return func(c string) []string { return []string{prefix + c} }
	}
	groups := map[string]group{
		"app statuses": {"internal/protect/view.go", statusConst, one("protect.app."), 7},
		"freeze reasons": {"internal/protect/fsm/fsm.go", reasonConst, func(c string) []string {
			return []string{"protect.reason." + c, "protect.reason." + c + ".hint"}
		}, 12},
		"view warnings":  {"internal/protect/view.go", warningConst, one("protect.warning."), 5},
		"notice kinds":   {"internal/history/notify.go", noticeConst, one("notice."), 6},
		"helper states":  {"internal/sysapi/netblocker.go", statusConst, one("helper.state."), 5},
		"helper reasons": {"internal/sysapi/netblocker.go", reasonConst, one("helper.reason."), 5},
	}
	cats := map[string]map[string]string{}
	for _, lang := range []string{"ru", "en"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "ui", "src", "i18n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var cat map[string]string
		if err := json.Unmarshal(raw, &cat); err != nil {
			t.Fatalf("%s.json: %v", lang, err)
		}
		cats[lang] = cat
	}
	for name, g := range groups {
		codes := constants(t, g.file, g.re)
		if len(codes) < g.atLeast {
			t.Fatalf("%s: found %d codes in %s, want at least %d; the scan is broken", name, len(codes), g.file, g.atLeast)
		}
		for _, code := range codes {
			for lang, cat := range cats {
				for _, key := range g.keys(code) {
					if strings.TrimSpace(cat[key]) == "" {
						t.Errorf("%s: %s.json lacks %q (%s %q)", name, lang, key, name, code)
					}
				}
			}
		}
	}
	// The reason the daemon exports for the DNS-config freeze is scanned by
	// the same pattern; the app statuses the UI words also include the one
	// the page derives from AppView.Bypass.
	for lang, cat := range cats {
		if strings.TrimSpace(cat["protect.reason.dns_config"]) == "" {
			t.Errorf("%s.json lacks protect.reason.dns_config", lang)
		}
	}
}
