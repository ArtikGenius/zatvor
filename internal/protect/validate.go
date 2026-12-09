package protect

import (
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// codeBadRequest is the API's own bad_request code, for malformed fields
// that are neither an app nor a rule.
const codeBadRequest = "bad_request"

// maxCloseAfterSec bounds the close timer setting.
const maxCloseAfterSec = 3600

// minArgsLen is the shortest command-line rule: a shorter substring would
// match nearly every process on the machine.
const minArgsLen = 3

// Validate checks a protection configuration before it is saved:
//   - an app names exactly one of Catalog, Path, Exe, Args; a Catalog id
//     must exist; anything else is bad_app;
//   - every CIDR parses and every country is a two-letter ISO code
//     (bad_rule);
//   - mode, onQuit, onProblem, group ids, close timer and trusted MACs are
//     well formed
//     (bad_request).
func Validate(p settings.Protection) error {
	return validate(p, catalog.Load())
}

func validate(p settings.Protection, cat []catalog.App) error {
	bad := func(code, f string, a ...any) error { return &Error{code, fmt.Sprintf(f, a...)} }
	if p.Mode != settings.ModeTunnel && p.Mode != settings.ModeProtectionOnly {
		return bad(codeBadRequest, "mode must be %q or %q", settings.ModeTunnel, settings.ModeProtectionOnly)
	}
	if p.CloseAfterSec < 0 || p.CloseAfterSec > maxCloseAfterSec {
		return bad(codeBadRequest, "closeAfterSec must be between 0 and %d", maxCloseAfterSec)
	}
	switch settings.NormalizeOnQuit(p.OnQuit) {
	case settings.OnQuitClose, settings.OnQuitKeep, settings.OnQuitResume:
	default:
		return bad(codeBadRequest, "onQuit must be %q, %q or %q", settings.OnQuitClose, settings.OnQuitKeep, settings.OnQuitResume)
	}
	switch settings.NormalizeOnProblem(p.OnProblem) {
	case settings.OnProblemBlock, settings.OnProblemBlockFreeze, settings.OnProblemFreeze:
	default:
		return bad(codeBadRequest, "onProblem must be %q, %q or %q", settings.OnProblemBlock, settings.OnProblemBlockFreeze, settings.OnProblemFreeze)
	}
	ids := map[string]bool{}
	for _, c := range cat {
		ids[c.ID] = true
	}
	seen := map[string]bool{}
	for gi, g := range p.Groups {
		if strings.TrimSpace(g.ID) == "" || seen[g.ID] {
			return bad(codeBadRequest, "group %d: the id is empty or used twice", gi)
		}
		seen[g.ID] = true
		for ai, a := range g.Apps {
			if err := validateApp(a, ids); err != "" {
				return bad(CodeBadApp, "group %d app %d: %s", gi, ai, err)
			}
		}
		for _, c := range g.Rule.CIDRs {
			if _, err := netip.ParsePrefix(strings.TrimSpace(c)); err != nil {
				return bad(CodeBadRule, "group %d: a CIDR is not valid", gi)
			}
		}
		for _, c := range g.Rule.Countries {
			if !isCountry(strings.TrimSpace(c)) {
				return bad(CodeBadRule, "group %d: a country is not a two-letter code", gi)
			}
		}
	}
	for _, t := range p.Trusted {
		if hw, err := net.ParseMAC(t.MAC); err != nil || len(hw) != 6 {
			return bad(codeBadRequest, "a trusted network MAC is not valid")
		}
	}
	return nil
}

func validateApp(a settings.AppRef, ids map[string]bool) string {
	set := 0
	for _, f := range []string{a.Catalog, a.Path, a.Exe, a.Args} {
		if f != "" {
			set++
		}
	}
	switch {
	case set == 0:
		return "nothing to match"
	case set > 1:
		return "set exactly one of catalog, path, exe, args"
	case a.Catalog != "" && !ids[a.Catalog]:
		return "no such catalog app"
	case a.Exe != "" && strings.ContainsAny(a.Exe, `\/`):
		return "exe is a file name without a folder"
	case a.Args != "" && len(strings.TrimSpace(a.Args)) < minArgsLen:
		return "a command-line rule is too short"
	}
	return ""
}

func isCountry(s string) bool {
	if len(s) != 2 {
		return false
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}
