package match

import (
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

const (
	install = `C:\Program Files\Zatvor`
	wvDir   = `C:\Users\Тест Пользователь\AppData\Local\dev.zatvor.ui\EBWebView`
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func pr(pid, ppid int, sec int, image, cmd string) ptable.Proc {
	return ptable.Proc{ID: sysapi.ProcID{PID: pid, Created: t0.Add(time.Duration(sec) * time.Second)}, PPID: ppid, Image: image, Cmdline: cmd}
}

func grp(id string, apps ...settings.AppRef) settings.Group {
	return settings.Group{ID: id, Apps: apps}
}

func pids(ts []Tree) (roots, all []int) {
	for _, t := range ts {
		roots = append(roots, t.Root.ID.PID)
		for _, p := range t.All {
			all = append(all, p.ID.PID)
		}
	}
	return
}

func eq(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[int]int{}
	for _, x := range a {
		m[x]++
	}
	for _, x := range b {
		m[x]--
	}
	for _, v := range m {
		if v != 0 {
			return false
		}
	}
	return true
}

func TestOwnWebViewNeverMatched(t *testing.T) {
	wv := `C:\Windows\msedgewebview2.exe`
	procs := []ptable.Proc{
		pr(10, 1, 1, install+`\zatvor-ui.exe`, `"`+install+`\zatvor-ui.exe"`),
		pr(11, 10, 2, wv, `"`+wv+`" --type=gpu --user-data-dir="`+wvDir+`"`),
		pr(12, 10, 3, wv, `"`+wv+`" --user-data-dir="`+wvDir+`\" --x`),
		pr(13, 1, 4, wv, `"`+wv+`" --user-data-dir="C:\Users\Other\AppData\Local\Foreign\EBWebView"`),
	}
	own := Own{InstallDir: install, WebViewDataDir: wvDir}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Exe: "msedgewebview2.exe"})}, nil, own)
	_, all := pids(got["g"])
	if !eq(all, []int{13}) {
		t.Fatalf("got %v, want only 13", all)
	}
	// unquoted and slash-variant forms, different case
	procs[1].Cmdline = wv + ` --user-data-dir=c:/users/тест пользователь/appdata/local/DEV.ZATVOR.UI/ebwebview/`
	procs[2].Cmdline = `"--user-data-dir=` + wvDir + `" --foo`
	got = Match(procs, []settings.Group{grp("g", settings.AppRef{Exe: "msedgewebview2.exe"})}, nil, own)
	if _, all = pids(got["g"]); !eq(all, []int{13}) {
		t.Fatalf("variants: got %v", all)
	}
}

func TestOwnByInstallDirNotName(t *testing.T) {
	procs := []ptable.Proc{
		pr(10, 1, 1, install+`\zatvor-ui.exe`, ""),
		pr(11, 1, 2, `D:\Tools\zatvor-ui.exe`, ""),
		pr(12, 1, 3, `C:\Program Files\Happ\xray.exe`, ""),
		pr(13, 1, 4, install+`\xray.exe`, ""),
		pr(14, 1, 5, `C:\Program Files\Zatvor Evil\zatvor-ui.exe`, ""),
	}
	g := []settings.Group{grp("g", settings.AppRef{Exe: "zatvor-ui.exe"}, settings.AppRef{Exe: "xray.exe"})}
	got := Match(procs, g, nil, Own{InstallDir: `c:\program files\zatvor\`})
	if _, all := pids(got["g"]); !eq(all, []int{11, 12, 14}) {
		t.Fatalf("got %v", all)
	}
}

func TestOwnByPID(t *testing.T) {
	procs := []ptable.Proc{pr(20, 1, 1, `C:\x\xray.exe`, ""), pr(21, 1, 2, `C:\x\xray.exe`, "")}
	g := []settings.Group{grp("g", settings.AppRef{Exe: "xray.exe"})}
	// same PID but a different creation time is not ours
	own := Own{PIDs: []sysapi.ProcID{procs[0].ID, {PID: 21, Created: t0}}}
	got := Match(procs, g, nil, own)
	if _, all := pids(got["g"]); !eq(all, []int{21}) {
		t.Fatalf("got %v", all)
	}
}

func TestArgsMatch(t *testing.T) {
	cat := []catalog.App{{ID: "claude-code", Args: []string{"@anthropic-ai/claude-code"}}}
	procs := []ptable.Proc{
		pr(10, 1, 1, `C:\node\node.exe`, `node.exe C:\Users\a\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`),
		pr(11, 1, 2, `C:\node\node.exe`, `node.exe server.js`),
	}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Catalog: "claude-code"})}, cat, Own{})
	if _, all := pids(got["g"]); !eq(all, []int{10}) {
		t.Fatalf("catalog args: %v", all)
	}
	got = Match(procs, []settings.Group{grp("g", settings.AppRef{Args: "@anthropic-ai/claude-code"})}, nil, Own{})
	if _, all := pids(got["g"]); !eq(all, []int{10}) {
		t.Fatalf("user args: %v", all)
	}
}

func TestCatalogExeAndPath(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\a\AppData\Local`)
	t.Setenv("USERPROFILE", `C:\Users\a`)
	cat := catalog.Load()
	procs := []ptable.Proc{
		pr(10, 1, 1, `C:\elsewhere\CLAUDE.EXE`, ""),
		pr(11, 1, 2, `C:\Users\a\.local\bin\claude.exe`, ""),
		pr(12, 1, 3, `C:\Users\a\AppData\Local\AnthropicClaude\app-1\claude.exe`, ""),
		pr(13, 1, 4, `C:\Users\a\AppData\Local\AnthropicClaude2\claude.exe`, ""),
	}
	got := Match(procs, []settings.Group{grp("a", settings.AppRef{Catalog: "claude"}), grp("b", settings.AppRef{Catalog: "claude-code"})}, cat, Own{})
	if _, all := pids(got["a"]); !eq(all, []int{12}) {
		t.Fatalf("a: %v", all)
	}
	if _, all := pids(got["b"]); !eq(all, []int{11}) {
		t.Fatalf("b: %v", all)
	}
}

func TestOwnKeyAfterLengthChangingLetters(t *testing.T) {
	wv := `C:\Users\İsmail ẞ Ⱥ\rt\msedgewebview2.exe`
	dir := `C:\Users\İsmail\AppData\Local\dev.zatvor.ui\EBWebView`
	p := pr(10, 1, 1, wv, `"`+wv+`" --User-Data-Dir="`+dir+`"`)
	if !(Own{WebViewDataDir: dir}).IsOwn(p) {
		t.Fatal("own WebView2 not recognised")
	}
	p.Cmdline = wv + ` --user-data-dir=` + dir
	if !(Own{WebViewDataDir: dir}).IsOwn(p) {
		t.Fatal("unquoted: own WebView2 not recognised")
	}
}

func TestUnknownParentCreationDoesNotLink(t *testing.T) {
	parent := pr(10, 1, 0, `C:\a\app.exe`, ``)
	parent.ID.Created = time.Time{}
	procs := []ptable.Proc{parent, pr(11, 10, 5, `C:\a\child.exe`, ``)}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Exe: "app.exe"})}, nil, Own{})
	if _, all := pids(got["g"]); !eq(all, []int{10}) {
		t.Fatalf("got %v", all)
	}
}

func TestTreeIncludesDescendants(t *testing.T) {
	procs := []ptable.Proc{
		pr(1, 0, 0, `C:\Windows\explorer.exe`, ""),
		pr(10, 1, 1, `C:\node\node.exe`, `node @anthropic-ai/claude-code`),
		pr(11, 10, 2, `C:\node\node.exe`, `node mcp.js`),
		pr(12, 11, 3, `C:\Git\git.exe`, ``),
		pr(13, 10, 4, `C:\Windows\curl.exe`, ``),
		pr(14, 1, 5, `C:\Windows\notepad.exe`, ``),
	}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Args: "@anthropic-ai/claude-code"})}, nil, Own{})
	roots, all := pids(got["g"])
	if !eq(roots, []int{10}) || !eq(all, []int{10, 11, 12, 13}) {
		t.Fatalf("roots %v all %v", roots, all)
	}
}

func TestPidReuseBreaksParentLink(t *testing.T) {
	procs := []ptable.Proc{
		pr(10, 1, 5, `C:\node\node.exe`, `node @anthropic-ai/claude-code`),
		pr(11, 10, 6, `C:\a\child.exe`, ``),
		pr(12, 10, 2, `C:\a\older-than-parent.exe`, ``), // PPID names a process created after it
		pr(13, 10, 5, `C:\a\same-time.exe`, ``),         // same tick: a child (I5)
	}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Args: "@anthropic-ai/claude-code"})}, nil, Own{})
	if _, all := pids(got["g"]); !eq(all, []int{10, 11, 13}) {
		t.Fatalf("got %v", all)
	}
}

func TestPidCycleTerminates(t *testing.T) {
	procs := []ptable.Proc{
		pr(10, 11, 1, `C:\a\a.exe`, `marker`),
		pr(11, 10, 1, `C:\a\b.exe`, ``),
	}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Args: "marker"})}, nil, Own{})
	if roots, all := pids(got["g"]); !eq(roots, []int{10}) || !eq(all, []int{10, 11}) {
		t.Fatalf("roots %v all %v", roots, all)
	}
	// Both matched: the cycle still has one root, not none.
	procs[1].Cmdline = `marker`
	got = Match(procs, []settings.Group{grp("g", settings.AppRef{Args: "marker"})}, nil, Own{})
	if roots, all := pids(got["g"]); len(roots) != 1 || !eq(all, []int{10, 11}) {
		t.Fatalf("both matched: roots %v all %v", roots, all)
	}
}

// Final review I5: Windows creation times are coarse, so a child started
// at once (cmd /c curl, an npm .cmd shim) can carry its parent's creation
// time. It is still the parent's child: in the tree, in a run's tree and
// in a run's held processes.
func TestSameTickChildLinked(t *testing.T) {
	procs := []ptable.Proc{
		pr(10, 1, 5, `C:\Windows\System32\cmd.exe`, `cmd /c codex.cmd`),
		pr(11, 10, 5, `C:\node\node.exe`, `node @openai/codex`),
		pr(12, 11, 5, `C:\Windows\curl.exe`, ``),
	}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Exe: "cmd.exe"})}, nil, Own{})
	if _, all := pids(got["g"]); !eq(all, []int{10, 11, 12}) {
		t.Fatalf("Match: %v", all)
	}
	var d []int
	for _, p := range Descendants(procs, []sysapi.ProcID{procs[0].ID}, Own{}) {
		d = append(d, p.ID.PID)
	}
	if !eq(d, []int{10, 11, 12}) {
		t.Fatalf("Descendants: %v", d)
	}
	// A launcher that exited in the same tick its child started.
	exited := []Exit{{ID: sysapi.ProcID{PID: 9, Created: t0.Add(5 * time.Second)}, At: t0.Add(5 * time.Second)}}
	kids := []ptable.Proc{pr(20, 9, 5, `C:\node\node.exe`, ``)}
	if h := Held(kids, nil, exited, Own{}); len(h) != 1 {
		t.Fatalf("Held: %v", h)
	}
}

func TestZatvorRunExcluded(t *testing.T) {
	procs := []ptable.Proc{
		pr(10, 1, 1, `C:\Windows\System32\cmd.exe`, `cmd`),
		pr(11, 10, 2, install+`\zatvor.exe`, `zatvor.exe run -- curl x`),
		pr(12, 11, 3, `C:\Windows\curl.exe`, `curl x`),
	}
	got := Match(procs, []settings.Group{grp("g", settings.AppRef{Exe: "cmd.exe"})}, nil, Own{InstallDir: install})
	roots, all := pids(got["g"])
	if !eq(roots, []int{10}) || !eq(all, []int{10, 12}) {
		t.Fatalf("roots %v all %v", roots, all)
	}
}

func TestOwnRootNeverRootAndFirstGroupWins(t *testing.T) {
	procs := []ptable.Proc{
		pr(10, 1, 1, `C:\a\app.exe`, ``),
		pr(11, 10, 2, `C:\a\sub.exe`, ``),
		pr(12, 1, 3, `C:\a\other.exe`, ``),
	}
	gs := []settings.Group{
		grp("g1", settings.AppRef{Exe: "app.exe"}),
		grp("g2", settings.AppRef{Exe: "sub.exe"}, settings.AppRef{Exe: "other.exe"}),
	}
	got := Match(procs, gs, nil, Own{})
	if _, all := pids(got["g1"]); !eq(all, []int{10, 11}) {
		t.Fatalf("g1 %v", all)
	}
	if _, all := pids(got["g2"]); !eq(all, []int{12}) {
		t.Fatalf("g2 %v", all)
	}
}

func TestDescendantsFollowsRootsAndSkipsOwn(t *testing.T) {
	mk := func(pid, ppid int, sec int64) ptable.Proc {
		return ptable.Proc{ID: sysapi.ProcID{PID: pid, Created: time.Unix(1000+sec, 0)}, PPID: ppid, Image: `C:\x\p.exe`}
	}
	procs := []ptable.Proc{mk(1, 0, 0), mk(2, 1, 1), mk(3, 2, 2), mk(4, 1, 3), mk(5, 3, 4)}
	own := Own{PIDs: []sysapi.ProcID{procs[4].ID}}
	got := Descendants(procs, []sysapi.ProcID{procs[1].ID}, own)
	if len(got) != 2 || got[0].ID.PID != 2 || got[1].ID.PID != 3 {
		t.Fatalf("got %+v, want pids 2 and 3 (4 is a sibling, 5 is own)", got)
	}
	// A reused PID (other creation time) is no root.
	stale := sysapi.ProcID{PID: 2, Created: time.Unix(5000, 0)}
	if got := Descendants(procs, []sysapi.ProcID{stale}, Own{}); len(got) != 0 {
		t.Fatalf("stale root matched: %+v", got)
	}
}

// Claude from the Microsoft Store runs from a package folder whose name
// carries the version: WindowsApps\Claude_<version>_x64__<publisher>.
func TestCatalogStorePackage(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\a\AppData\Local`)
	t.Setenv("USERPROFILE", `C:\Users\a`)
	t.Setenv("ProgramFiles", `C:\Program Files`)
	cat := catalog.Load()
	procs := []ptable.Proc{
		pr(20, 1, 1, `C:\Program Files\WindowsApps\Claude_1.0.3218.0_x64__pzs8sxrjxfjjc\app\claude.exe`, ""),
		pr(21, 1, 2, `C:\Program Files\WindowsApps\ClaudeHelper_1.0.0.0_x64__abc\claude.exe`, ""),
		pr(22, 1, 3, `C:\Program Files\WindowsApps\claude.exe`, ""),
		pr(23, 1, 4, `C:\Users\a\.local\bin\claude.exe`, ""),
	}
	got := Match(procs, []settings.Group{grp("a", settings.AppRef{Catalog: "claude"}), grp("b", settings.AppRef{Catalog: "claude-code"})}, cat, Own{})
	if _, all := pids(got["a"]); !eq(all, []int{20}) {
		t.Fatalf("a: %v", all)
	}
	if _, all := pids(got["b"]); !eq(all, []int{23}) {
		t.Fatalf("b: %v", all)
	}
}

func TestUnderGlob(t *testing.T) {
	for _, c := range []struct {
		img, pat string
		want     bool
	}{
		{`c:\a\claude_1_x64__p\app\x.exe`, `c:\a\claude_*`, true},
		{`c:\a\claude_1\x.exe`, `c:\a\claude_*__p`, false},
		{`c:\a\claude_1__p\x.exe`, `c:\a\claude_*__p`, true},
		{`c:\a\claude_`, `c:\a\claude_*`, true},
		{`c:\a\claud\x.exe`, `c:\a\claude_*`, false},
		{`c:\b\claude_1\x.exe`, `c:\a\claude_*`, false},
		{`c:\a`, `c:\a\claude_*`, false},
		{`c:\a\x_y_z`, `c:\a\*_*_*`, true},
	} {
		if got := underGlob(c.img, c.pat); got != c.want {
			t.Errorf("underGlob(%q, %q) = %v", c.img, c.pat, got)
		}
	}
}

// ChatGPT from the Microsoft Store (package OpenAI.Codex) ships its own
// codex.exe: that copy is part of ChatGPT, not the terminal Codex, even
// when the Codex group comes first.
func TestCatalogBundledCodexBelongsToChatGPT(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\a\AppData\Local`)
	t.Setenv("APPDATA", `C:\Users\a\AppData\Roaming`)
	t.Setenv("ProgramFiles", `C:\Program Files`)
	cat := catalog.Load()
	pkg := `C:\Program Files\WindowsApps\OpenAI.Codex_26.1123.13983.0_x64__2p2nqsd0c76g0\app`
	procs := []ptable.Proc{
		pr(30, 1, 1, pkg+`\ChatGPT.exe`, ""),
		pr(31, 30, 2, pkg+`\resources\codex.exe`, ""),
		pr(32, 1, 3, `C:\Users\a\AppData\Roaming\npm\node_modules\@openai\codex\bin\codex.exe`, ""),
	}
	got := Match(procs, []settings.Group{grp("b", settings.AppRef{Catalog: "codex"}), grp("a", settings.AppRef{Catalog: "chatgpt"})}, cat, Own{})
	if _, all := pids(got["b"]); !eq(all, []int{32}) {
		t.Fatalf("codex: %v", all)
	}
	if _, all := pids(got["a"]); !eq(all, []int{30, 31}) {
		t.Fatalf("chatgpt: %v", all)
	}
}

// TestArgsOnlyTree: a tree whose root matched only through its command line
// (an args rule, or an exe rule that also needs args) is ArgsOnly; one
// matched by its path or exe name is not, also when an args rule of the
// same app matches it too (stage 3a D3).
func TestArgsOnlyTree(t *testing.T) {
	cat := []catalog.App{{ID: "cc", Args: []string{"@anthropic-ai/claude-code"}, Paths: []string{`C:\Users\u\.local\bin\claude.exe`}}}
	procs := []ptable.Proc{
		pr(10, 1, 1, `C:\node\node.exe`, `node C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`),
		pr(11, 10, 2, `C:\Git\bin\git.exe`, `git status`),
		pr(20, 1, 1, `C:\Users\u\.local\bin\claude.exe`, `claude @anthropic-ai/claude-code`),
		pr(30, 1, 1, `C:\node\node.exe`, `node serve.js --port 1`),
		pr(40, 1, 1, `C:\x\tool.exe`, `tool --x`),
	}
	got := Match(procs, []settings.Group{
		grp("cat", settings.AppRef{Catalog: "cc"}),
		grp("args", settings.AppRef{Args: "serve.js"}),
		grp("both", settings.AppRef{Exe: "tool.exe", Args: "--x"}),
	}, cat, Own{})
	want := map[string]map[int]bool{"cat": {10: true, 20: false}, "args": {30: true}, "both": {40: true}}
	for g, roots := range want {
		if len(got[g]) != len(roots) {
			t.Fatalf("%s: %d trees, want %d", g, len(got[g]), len(roots))
		}
		for _, tr := range got[g] {
			if w, ok := roots[tr.Root.ID.PID]; !ok || tr.ArgsOnly != w {
				t.Errorf("%s: root %d ArgsOnly=%v, want %v", g, tr.Root.ID.PID, tr.ArgsOnly, w)
			}
		}
	}
}
