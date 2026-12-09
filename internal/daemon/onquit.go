package daemon

import (
	"slices"

	"github.com/ArtikGenius/zatvor/internal/protect/freezer"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// settleFrozenOnQuit applies Protection.OnQuit to the apps that are still
// frozen when the user quits Zatvor (POST /v1/quit, the tray's Quit). It
// runs after protect's QuitBlocks, which already settled the cut groups:
// with "close", a group whose cut covers all of its processes was closed
// politely there (D6: resumed, asked through its windows, never
// terminated), and what that left running stays cut. It acts only on what
// the freeze journal holds, through the freezer, which acts on a verified
// handle (PID plus creation time) and never on anything else:
//
//   - close (the default, also for an unknown value): like a give-up, the
//     verified frozen apps are terminated while frozen, except an entry
//     marked pending (a polite close asked it to close, D6), which is never
//     terminated and stays frozen and journaled for the next Adopt; with
//     KeepFrozen on nothing is touched and everything stays for the next
//     Adopt;
//   - keep: nothing is touched, the journal stays for the next Adopt;
//   - resume: each is resumed once; the resumed entries leave the journal.
//
// A process frozen through the privileged helper (an elevated app) is
// resumed or closed through the helper when it is not nil and ok (R3.8).
//
// A crash, a supervisor give-up or an uninstall never come here.
func settleFrozenOnQuit(pc sysapi.ProcessControl, helper sysapi.NetBlocker, journalPath string, p settings.Protection, logf func(string, ...any)) {
	policy := settings.NormalizeOnQuit(p.OnQuit)
	if policy == settings.OnQuitKeep || (policy != settings.OnQuitResume && p.KeepFrozen) {
		return
	}
	fz, err := freezer.New(pc, journalPath)
	if err != nil {
		logf("quit: the freeze journal cannot be read, the frozen apps stay as they are")
		return
	}
	if helper != nil {
		fz.SetHelper(helper)
	}
	groups := fz.Frozen()
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	slices.Sort(names)
	var done int
	for _, g := range names {
		var n int
		switch policy {
		case settings.OnQuitResume:
			n = len(groups[g])
			err = fz.Resume(g)
		default:
			n, err = fz.Close(g)
		}
		done += n
		if err != nil {
			logf("quit: frozen apps of a group: %v", err)
		}
	}
	if done > 0 {
		logf("quit: %d frozen apps settled (%s)", done, policy)
	}
}
