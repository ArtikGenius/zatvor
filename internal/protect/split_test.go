package protect

import (
	"slices"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/probe"
	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

const claudeStore = `C:\Program Files\WindowsApps\Claude_1.0.0.0_x64__pzs8sxrjxfjjc\app\Claude.exe`

func claudeGroup() settings.Group {
	return settings.Group{ID: "claude", Name: "Claude", Apps: []settings.AppRef{{Catalog: "claude"}}, Rule: nlRule()}
}

// Protection only, one IP service routed around the VPN (it sees the home
// address), the protected services' own traces see the allowed exit: the
// group stays ok and the view warns (Artur's machine: api.ipify.org direct).
func TestSplitServiceIsWarningOnly(t *testing.T) {
	t.Setenv("ProgramFiles", `C:\Program Files`)
	h := newHarness(t, protOnly(claudeGroup()))
	h.pr.odd = homeIP
	h.tbl.set(proc(100, claudeStore))
	h.start()
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.run(30 * time.Second)
	if st := h.m.View().Groups[0].State; st != fsm.StateOK {
		t.Fatalf("state %s, want ok", st)
	}
	if h.ctl.get(h.ctl.suspends, 100) != 0 {
		t.Fatal("frozen for one IP service routed around the VPN")
	}
	if w := h.m.View().Warnings; !slices.Contains(w, warningIPSplit) {
		t.Fatalf("warnings %v, want %s", w, warningIPSplit)
	}
}

// The same split, but a protected service sees the home address: bad.
func TestSplitWithBadTraceFreezes(t *testing.T) {
	t.Setenv("ProgramFiles", `C:\Program Files`)
	h := newHarness(t, protOnly(claudeGroup()))
	h.pr.odd = homeIP
	h.pr.setTrace("claude.ai", &probe.TraceResult{IP: homeIP, Loc: "RU", Status: probe.StatusOK})
	h.tbl.set(proc(100, claudeStore))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
}

// The VPN drops: every service sees the home address, the traces too.
func TestVPNDropStillFreezesWithSplitRule(t *testing.T) {
	t.Setenv("ProgramFiles", `C:\Program Files`)
	h := newHarness(t, protOnly(claudeGroup()))
	h.pr.odd = homeIP
	h.tbl.set(proc(100, claudeStore))
	h.start()
	// The traces keep their last good answer (they run every 2 min):
	// the IP answers alone must catch the drop.
	for _, host := range []string{"claude.ai", "api.anthropic.com"} {
		h.pr.setTrace(host, &probe.TraceResult{IP: nlIP, Loc: "NL", Status: probe.StatusOK})
	}
	h.waitState("claude", fsm.StateOK, 15*time.Second)
	h.pr.setIP(PathSystem, homeIP)
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
}

// An app without services of its own has no trace to vouch for it: one
// service outside the rule stays bad, as before.
func TestSplitWithoutTracesStaysBad(t *testing.T) {
	h := newHarness(t, protOnly(pathGroup("claude", claudeExe)))
	h.pr.odd = homeIP
	h.tbl.set(proc(100, claudeExe))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
}

// Our tunnel mode keeps the strict rule.
func TestSplitRuleOnlyInProtectionOnly(t *testing.T) {
	t.Setenv("ProgramFiles", `C:\Program Files`)
	p := protOnly(claudeGroup())
	p.Mode = settings.ModeTunnel
	h := newHarness(t, p)
	h.pr.odd = homeIP
	h.tbl.set(proc(100, claudeStore))
	h.start()
	h.waitState("claude", fsm.StateSuspect, 15*time.Second)
}
