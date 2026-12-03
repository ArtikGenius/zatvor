package devtools

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/ArtikGenius/zatvor/internal/journal"
	"github.com/tailscale/hujson"
)

var update = flag.Bool("update", false, "rewrite golden files")

const (
	fixtures  = "../../testdata/devtools/"
	testPort  = 35201
	testProxy = "http://127.0.0.1:35201"
)

type env struct {
	t     *testing.T
	roots Roots
	j     *journal.Journal
	fs    *osFS
	m     *Manager
}

// newEnv builds temp roots; dirs are created relative to the temp base
// ("home/.claude", "docs/PowerShell", ...).
func newEnv(t *testing.T, dirs ...string) *env {
	t.Helper()
	base := t.TempDir()
	r := Roots{
		Home:      filepath.Join(base, "home"),
		Documents: filepath.Join(base, "docs"),
		AppData:   filepath.Join(base, "appdata"),
		StateFile: filepath.Join(base, "zatvor", "run", "devtools.proxy"),
		BinDir:    filepath.Join(base, "zatvor", "bin"),
	}
	for _, d := range append([]string{"home", "docs", "appdata", "zatvor/run"}, dirs...) {
		if err := os.MkdirAll(filepath.Join(base, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	j, err := journal.Open(filepath.Join(base, "zatvor", "journal"))
	if err != nil {
		t.Fatal(err)
	}
	fs := &osFS{}
	return &env{t: t, roots: r, j: j, fs: fs, m: testManager(r, j, fs)}
}

// testManager is New with an execution policy that lets Windows
// PowerShell 5.1 load profiles, so pwsh5 behaves the same on every OS.
func testManager(r Roots, j *journal.Journal, fs FS) *Manager {
	m := New(r, j, fs)
	m.policy = func() string { return "RemoteSigned" }
	return m
}

func (e *env) target(name string) Target {
	e.t.Helper()
	for _, tg := range e.m.Status() {
		if tg.Name == name {
			return tg
		}
	}
	e.t.Fatalf("no target %q in Status", name)
	return Target{}
}

func (e *env) path(name string) string { return e.target(name).Path }

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func put(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustEnable(t *testing.T, m *Manager) {
	t.Helper()
	if err := m.Enable(testPort); err != nil {
		t.Fatalf("Enable: %v", err)
	}
}

func mustDisable(t *testing.T, m *Manager) {
	t.Helper()
	if err := m.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
}

func decodeUTF16LE(t *testing.T, b []byte) string {
	t.Helper()
	if len(b) < 2 || b[0] != 0xff || b[1] != 0xfe || len(b)%2 != 0 {
		t.Fatalf("not UTF-16LE with BOM: % x", b[:min(len(b), 4)])
	}
	u := make([]uint16, 0, len(b)/2-1)
	for i := 2; i < len(b); i += 2 {
		u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
	}
	return string(utf16.Decode(u))
}

// onlyCRLF reports whether every LF in s is part of a CRLF.
func onlyCRLF(s string) bool { return strings.Count(s, "\n") == strings.Count(s, "\r\n") }

func TestBlockInsertedOnceAndRemovedExactly(t *testing.T) {
	e := newEnv(t, "docs/WindowsPowerShell", "docs/PowerShell")
	ps5, ps7, bash := e.path("pwsh5"), e.path("pwsh7"), e.path("bash")
	origPS5 := fixture(t, "profile_crlf_bom.ps1")
	origPS7 := fixture(t, "profile_utf16le.ps1")
	origBash := fixture(t, "bashrc")
	put(t, ps5, origPS5)
	put(t, ps7, origPS7)
	put(t, bash, origBash)

	mustEnable(t, e.m)
	mustEnable(t, e.m)

	got5 := string(read(t, ps5))
	if strings.Count(got5, beginMarker) != 1 || strings.Count(got5, endMarker) != 1 {
		t.Fatalf("pwsh5: want one block after two Enables, got:\n%s", got5)
	}
	if !strings.HasPrefix(got5, string(origPS5)) {
		t.Errorf("pwsh5: user content (BOM included) not kept as the prefix")
	}
	if !onlyCRLF(got5) {
		t.Errorf("pwsh5: block does not use the file's CRLF newlines")
	}
	got7 := decodeUTF16LE(t, read(t, ps7))
	if strings.Count(got7, beginMarker) != 1 || !onlyCRLF(got7) {
		t.Errorf("pwsh7 (UTF-16LE): want one CRLF block, got:\n%s", got7)
	}
	gotBash := string(read(t, bash))
	if strings.Count(gotBash, beginMarker) != 1 || strings.Contains(gotBash, "\r") {
		t.Errorf("bash: want one LF block, got:\n%q", gotBash)
	}
	for _, n := range []string{"pwsh5", "pwsh7", "bash"} {
		if s := e.target(n).State; s != On {
			t.Errorf("%s: state %q, want on", n, s)
		}
	}

	mustDisable(t, e.m)
	for _, c := range []struct {
		path string
		want []byte
	}{{ps5, origPS5}, {ps7, origPS7}, {bash, origBash}} {
		if got := read(t, c.path); !bytes.Equal(got, c.want) {
			t.Errorf("%s not restored byte-equal:\n got %q\nwant %q", filepath.Base(c.path), got, c.want)
		}
	}
	if s := e.target("pwsh5").State; s != Off {
		t.Errorf("pwsh5 after Disable: %q, want off", s)
	}
	if p, _ := e.j.Pending(); len(p) != 0 {
		t.Errorf("journal still has %d pending entries", len(p))
	}
	if _, err := os.Stat(ps5 + ".zatvor.bak"); err != nil {
		t.Errorf("no one-time backup: %v", err)
	} else if b := read(t, ps5+".zatvor.bak"); !bytes.Equal(b, origPS5) {
		t.Errorf("backup is not the original file")
	}
}

func TestMissingAndNewFiles(t *testing.T) {
	// Documents\PowerShell exists only with pwsh 7 installed: never created.
	e := newEnv(t, "docs/WindowsPowerShell")
	mustEnable(t, e.m)

	if tg := e.target("pwsh7"); tg.State != Missing {
		t.Errorf("pwsh7 without its directory: %q, want missing", tg.State)
	}
	if _, err := os.Stat(filepath.Join(e.roots.Documents, "PowerShell")); !os.IsNotExist(err) {
		t.Errorf("pwsh7 parent directory was created: %v", err)
	}
	for _, n := range []string{"claude", "vscode"} {
		if tg := e.target(n); tg.State != Missing {
			t.Errorf("%s without its directory: %q, want missing", n, tg.State)
		}
	}
	ps5 := read(t, e.path("pwsh5"))
	if bytes.HasPrefix(ps5, []byte{0xef, 0xbb, 0xbf}) || !onlyCRLF(string(ps5)) || !bytes.HasPrefix(ps5, []byte(beginMarker+"\r\n")) {
		t.Errorf("new .ps1 profile: want CRLF, no BOM, block first; got %q", ps5)
	}
	bashrc := read(t, e.path("bash"))
	if bytes.Contains(bashrc, []byte("\r")) || !bytes.HasPrefix(bashrc, []byte(beginMarker+"\n")) {
		t.Errorf("new .bashrc: want LF; got %q", bashrc)
	}
	mustDisable(t, e.m)
	for _, n := range []string{"pwsh5", "bash"} {
		if _, err := os.Stat(e.path(n)); !os.IsNotExist(err) {
			t.Errorf("%s: the file we created was not deleted on Disable (%v)", n, err)
		}
	}
}

// R30: a file we created goes on Disable only if it holds nothing else.
func TestCreatedFileDeletedOnlyWhenUntouched(t *testing.T) {
	e := newEnv(t, "home/.claude")
	mustEnable(t, e.m)
	claude := e.path("claude")
	if !json.Valid(read(t, claude)) {
		t.Fatalf("new settings.json is not JSON: %s", read(t, claude))
	}
	bashrc := e.path("bash")
	put(t, bashrc, append(read(t, bashrc), []byte("alias g=git\n")...))
	mustDisable(t, e.m)
	if _, err := os.Stat(claude); !os.IsNotExist(err) {
		t.Errorf("created settings.json not deleted: %v", err)
	}
	if got := string(read(t, bashrc)); got != "alias g=git\n" {
		t.Errorf("created .bashrc with a user line: %q, want only the user's line", got)
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && isPrivilegeError(err) {
			t.Skip("creating a symlink on this Windows runner needs the SeCreateSymbolicLink privilege (Developer Mode off)")
		}
		t.Fatal(err)
	}
}

func TestWritesThroughSymlink(t *testing.T) {
	e := newEnv(t, "home/.claude", "dotfiles")
	dot := filepath.Join(filepath.Dir(e.roots.Home), "dotfiles")
	realBash := filepath.Join(dot, "bashrc")
	realClaude := filepath.Join(dot, "claude.json")
	origBash, origClaude := fixture(t, "bashrc"), fixture(t, "claude_settings.json")
	if err := os.WriteFile(realBash, origBash, 0o640); err != nil {
		t.Fatal(err)
	}
	put(t, realClaude, origClaude)
	symlinkOrSkip(t, realBash, e.path("bash"))
	symlinkOrSkip(t, realClaude, e.path("claude"))

	mustEnable(t, e.m)
	for _, c := range []struct{ link, target string }{{e.path("bash"), realBash}, {e.path("claude"), realClaude}} {
		fi, err := os.Lstat(c.link)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s is no longer a symlink (%v)", c.link, err)
		}
		if dst, _ := os.Readlink(c.link); dst != c.target {
			t.Errorf("link now points at %q, want %q", dst, c.target)
		}
		if _, err := os.Stat(c.target + ".zatvor.bak"); err != nil {
			t.Errorf("backup not next to the link target: %v", err)
		}
	}
	if !strings.Contains(string(read(t, realBash)), beginMarker) {
		t.Errorf("link target did not get the block")
	}
	if !strings.Contains(string(read(t, realClaude)), testProxy) {
		t.Errorf("link target did not get the key")
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(realBash); fi.Mode().Perm() != 0o640 {
			t.Errorf("mode changed to %v, want 0640", fi.Mode().Perm())
		}
	}

	mustDisable(t, e.m)
	if fi, err := os.Lstat(e.path("bash")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced on Disable (%v)", err)
	}
	if got := read(t, realBash); !bytes.Equal(got, origBash) {
		t.Errorf("bashrc target not restored:\n%q", got)
	}
	if got := read(t, realClaude); !bytes.Equal(got, origClaude) {
		t.Errorf("claude target not restored:\n%s", got)
	}
}

func TestJSONCCommentsKept(t *testing.T) {
	e := newEnv(t, "appdata/Code/User")
	path := e.path("vscode")
	orig := fixture(t, "vscode_settings.jsonc")
	put(t, path, orig)

	mustEnable(t, e.m)
	got := read(t, path)
	for _, keep := range []string{"// VS Code user settings", "// Editor", "// big enough", "/* Files */",
		`"files.eol": "\r\n",`, `"workbench.colorTheme": "Default Dark+",`, `"editor.fontSize": 14,`} {
		if !bytes.Contains(got, []byte(keep)) {
			t.Errorf("lost %q:\n%s", keep, got)
		}
	}
	if !onlyCRLF(string(got)) {
		t.Errorf("inserted members do not use CRLF:\n%q", got)
	}
	v, err := hujson.Parse(got)
	if err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, got)
	}
	for ptr, want := range map[string]string{"/http.proxy": `"` + testProxy + `"`, "/http.proxySupport": `"override"`} {
		if f := v.Find(ptr); f == nil || string(f.Value.(hujson.Literal)) != want {
			t.Errorf("%s = %v, want %s", ptr, f, want)
		}
	}
	mustDisable(t, e.m)
	if got := read(t, path); !bytes.Equal(got, orig) {
		t.Errorf("not restored byte-equal:\n got %q\nwant %q", got, orig)
	}

	// A user proxy is recorded, replaced in place and put back on Disable.
	user := fixture(t, "vscode_settings_userproxy.jsonc")
	put(t, path, user)
	mustEnable(t, e.m)
	got = read(t, path)
	if !bytes.HasPrefix(got, []byte{0xef, 0xbb, 0xbf}) {
		t.Errorf("BOM lost")
	}
	for _, keep := range []string{"// Corporate proxy, set by IT", "/* was fallback */", `"telemetry.telemetryLevel": "off"`, `"http.proxy": "` + testProxy + `"`, `"http.proxySupport": "override" /* was fallback */,`} {
		if !bytes.Contains(got, []byte(keep)) {
			t.Errorf("want %q in:\n%s", keep, got)
		}
	}
	mustDisable(t, e.m)
	if got := read(t, path); !bytes.Equal(got, user) {
		t.Errorf("user proxy not restored byte-equal:\n got %q\nwant %q", got, user)
	}
}

func TestRaceRetryNeverClobbers(t *testing.T) {
	t.Run("retry merges", func(t *testing.T) {
		e := newEnv(t, "home/.claude")
		path := e.path("claude")
		put(t, path, fixture(t, "claude_settings.json"))
		raced := false
		e.fs.beforeRename = func(p string) {
			if raced || !strings.HasSuffix(p, "settings.json") {
				return
			}
			raced = true // the owning app saves a new model between our read and rename
			put(t, path, bytes.Replace(read(t, path), []byte(`"opus"`), []byte(`"sonnet"`), 1))
		}
		mustEnable(t, e.m)
		got := string(read(t, path))
		if !strings.Contains(got, `"model": "sonnet"`) || !strings.Contains(got, testProxy) {
			t.Fatalf("retry did not merge the other writer's change with ours:\n%s", got)
		}
		if p := pendingFor(t, e.j, path); len(p) != 1 {
			t.Errorf("want 1 pending entry for the file (the lost attempt closed), got %d", len(p))
		}
	})

	t.Run("three losses is a conflict", func(t *testing.T) {
		e := newEnv(t, "docs/WindowsPowerShell")
		path := e.path("pwsh5")
		put(t, path, fixture(t, "profile_crlf_bom.ps1"))
		var last []byte
		n := 0
		e.fs.beforeRename = func(p string) {
			if p != path {
				return
			}
			n++
			last = append(fixture(t, "profile_crlf_bom.ps1"), []byte("# edit "+string(rune('0'+n))+"\r\n")...)
			put(t, path, last)
		}
		err := e.m.Enable(testPort)
		var de *Error
		if !errors.As(err, &de) || de.Code != CodeConflict || de.Target != "pwsh5" {
			t.Fatalf("Enable = %v, want a %s error for pwsh5", err, CodeConflict)
		}
		if n != maxAttempts {
			t.Errorf("attempts = %d, want %d", n, maxAttempts)
		}
		if got := read(t, path); !bytes.Equal(got, last) {
			t.Errorf("the other writer's bytes were not kept:\n got %q\nwant %q", got, last)
		}
		if tg := e.target("pwsh5"); tg.State != Conflict {
			t.Errorf("state %q, want conflict", tg.State)
		}
		if p := pendingFor(t, e.j, path); len(p) != 0 {
			t.Errorf("unwritten attempts left %d pending entries", len(p))
		}
		ents, _ := os.ReadDir(filepath.Dir(path))
		for _, de := range ents {
			if strings.Contains(de.Name(), ".tmp") {
				t.Errorf("temp file left behind: %s", de.Name())
			}
		}
	})
}

// The macOS case (/var is a link to /private/var) and a redirected
// Documents folder: the race is seen through a symlinked parent too.
func TestRaceSeenThroughSymlinkedParent(t *testing.T) {
	e := newEnv(t)
	realDocs := filepath.Join(t.TempDir(), "real-docs")
	if err := os.MkdirAll(filepath.Join(realDocs, "WindowsPowerShell"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "Documents")
	symlinkOrSkip(t, realDocs, link)
	r := e.roots
	r.Documents = link
	m := testManager(r, e.j, e.fs)
	path := filepath.Join(link, "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")
	orig := fixture(t, "profile_crlf_bom.ps1")
	put(t, path, orig)
	n := 0
	e.fs.beforeRename = func(p string) {
		if p != path {
			return
		}
		n++
		put(t, path, append(append([]byte(nil), orig...), []byte(strings.Repeat("#", n)+"\r\n")...))
	}
	if err := m.Enable(testPort); !hasCode(err, "pwsh5", CodeConflict) {
		t.Fatalf("Enable = %v, want %s for pwsh5 (hook ran %d times)", err, CodeConflict, n)
	}
	if got := read(t, path); !bytes.HasSuffix(got, []byte("###\r\n")) || bytes.Contains(got, []byte(beginMarker)) {
		t.Errorf("the other writer's last bytes were not kept: %q", got)
	}
}

func pendingFor(t *testing.T, j *journal.Journal, path string) []journal.Entry {
	t.Helper()
	p, err := j.Pending()
	if err != nil {
		t.Fatal(err)
	}
	var out []journal.Entry
	for _, e := range p {
		if e.Kind == Kind && strings.HasSuffix(e.Target, ":"+path) {
			out = append(out, e)
		}
	}
	return out
}

func TestOnlyOurKeysReverted(t *testing.T) {
	e := newEnv(t, "home/.claude")
	path := e.path("claude")
	orig := fixture(t, "claude_settings.json")
	put(t, path, orig)
	mustEnable(t, e.m)

	// The user (or Claude Code) edits other keys while we are enabled.
	b := read(t, path)
	b = bytes.Replace(b, []byte(`"opus"`), []byte(`"sonnet"`), 1)
	b = bytes.Replace(b, []byte(`"FOO": "1"`), []byte(`"FOO": "2"`), 1)
	put(t, path, b)
	mustDisable(t, e.m)

	want := bytes.Replace(bytes.Replace(orig, []byte(`"opus"`), []byte(`"sonnet"`), 1), []byte(`"FOO": "1"`), []byte(`"FOO": "2"`), 1)
	if got := read(t, path); !bytes.Equal(got, want) {
		t.Errorf("Disable did not keep the user's edits and drop only ours:\n got %s\nwant %s", got, want)
	}
	if !json.Valid(read(t, path)) {
		t.Errorf("result is not strict JSON")
	}

	// A user's own HTTPS_PROXY is replaced on Enable and comes back on Disable.
	userProxy := []byte("{\n  \"env\": {\n    \"HTTPS_PROXY\": \"http://user.example:8080\"\n  }\n}\n")
	put(t, path, userProxy)
	mustEnable(t, e.m)
	if got := read(t, path); !bytes.Contains(got, []byte(testProxy)) {
		t.Fatalf("our proxy not set:\n%s", got)
	}
	mustDisable(t, e.m)
	if got := read(t, path); !bytes.Equal(got, userProxy) {
		t.Errorf("user's HTTPS_PROXY not restored:\n%s", got)
	}

	// Someone changes our key while we are enabled: theirs is kept.
	put(t, path, orig)
	mustEnable(t, e.m)
	theirs := bytes.Replace(read(t, path), []byte(testProxy), []byte("http://other.example:1"), 1)
	put(t, path, theirs)
	if tg := e.target("claude"); tg.State != Conflict {
		t.Errorf("state after a foreign change of our key: %q, want conflict", tg.State)
	}
	mustDisable(t, e.m)
	if got := read(t, path); !bytes.Equal(got, theirs) {
		t.Errorf("a value changed by someone else was reverted:\n%s", got)
	}
	var skipped bool
	for _, r := range e.m.LastRevert() {
		skipped = skipped || r.Outcome == journal.SkippedChangedByOther
	}
	if !skipped {
		t.Errorf("LastRevert does not report the skipped entry: %+v", e.m.LastRevert())
	}
}

func TestStateFileSwitch(t *testing.T) {
	ps := pwshBlock(`C:\Users\test\AppData\Local\Zatvor\Run\devtools.proxy`)
	sh := bashBlock(`C:\Users\test\AppData\Local\Zatvor\Run\devtools.proxy`)
	golden(t, "pwsh_block.ps1", ps)
	golden(t, "bash_block.sh", sh)
	for _, want := range []string{"GetLastWriteTimeUtc", "__zatvorPrompt", "localhost,127.0.0.1,::1"} {
		if !strings.Contains(ps, want) {
			t.Errorf("PowerShell block lacks %q", want)
		}
	}
	if !strings.Contains(sh, "/c/Users/test/AppData/Local/Zatvor/Run/devtools.proxy") {
		t.Errorf("bash block does not use the Git Bash form of a drive path")
	}
	if q := pwshBlock(`C:\it's\state`); !strings.Contains(q, `'C:\it''s\state'`) {
		t.Errorf("PowerShell quote not doubled")
	}
	if q := bashBlock(`/tmp/it's/state`); !strings.Contains(q, `'/tmp/it'\''s/state'`) {
		t.Errorf("bash quote not escaped")
	}

	t.Run("bash switches at the next prompt", func(t *testing.T) {
		bashPath, err := exec.LookPath("bash")
		if err != nil || runtime.GOOS == "windows" {
			t.Skip("needs a POSIX bash")
		}
		state := filepath.Join(t.TempDir(), "state")
		put(t, state, []byte(testProxy))
		script := "PROMPT_COMMAND='echo user'\n" + bashBlock(state) + `
echo "1:$HTTPS_PROXY|$HTTP_PROXY|$NO_PROXY"
printf '' > "$1"; __zatvor_sync
echo "2:${HTTPS_PROXY-unset}|${NO_PROXY-unset}"
export HTTPS_PROXY=http://mine.example:1; printf 'http://127.0.0.1:1' > "$1"; __zatvor_sync; printf '' > "$1"; __zatvor_sync
echo "3:${HTTPS_PROXY-unset}"
echo "4:$PROMPT_COMMAND"
`
		out, err := exec.Command(bashPath, "--norc", "--noprofile", "-c", script, "bash", state).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		want := "1:" + testProxy + "|" + testProxy + "|localhost,127.0.0.1,::1\n2:unset|unset\n3:unset\n4:echo user\n__zatvor_sync\n"
		if string(out) != want {
			t.Errorf("bash block output:\n%s\nwant:\n%s", out, want)
		}
	})

	t.Run("PowerShell switches at the next prompt", func(t *testing.T) {
		shell := ""
		for _, n := range []string{"pwsh", "powershell"} {
			if p, err := exec.LookPath(n); err == nil {
				shell = p
				break
			}
		}
		if shell == "" {
			t.Skip("no PowerShell on this machine")
		}
		dir := t.TempDir()
		state := filepath.Join(dir, "state")
		put(t, state, []byte(testProxy))
		script := filepath.Join(dir, "t.ps1")
		body := "function prompt { $global:seen = $?; 'user> ' }\r\n" + strings.ReplaceAll(pwshBlock(state), "\n", "\r\n") +
			"$p = prompt\r\n\"1:$p|$env:HTTPS_PROXY|$env:NO_PROXY\"\r\n" +
			"Set-Content -LiteralPath '" + state + "' -Value 'http://evil.example:1' -NoNewline\r\n" +
			"[IO.File]::SetLastWriteTimeUtc('" + state + "', [DateTime]::UtcNow.AddMinutes(1))\r\n" +
			"$null = prompt\r\n\"2:$([string]::IsNullOrEmpty($env:HTTPS_PROXY))\"\r\n" +
			"Get-Item -LiteralPath 'zatvor-no-such-item' -ErrorAction SilentlyContinue\r\n" +
			"$null = prompt\r\n\"3:$global:seen\"\r\n"
		put(t, script, []byte(body))
		out, err := exec.Command(shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		want := "1:user> |" + testProxy + "|localhost,127.0.0.1,::1\n2:True\n3:False\n"
		if got := strings.ReplaceAll(string(out), "\r\n", "\n"); got != want {
			t.Errorf("PowerShell block output:\n%s\nwant:\n%s", got, want)
		}
	})
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := fixtures + "golden/" + name
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from golden:\n%s", name, got)
	}
}

func TestCodexRespectSystemProxyNote(t *testing.T) {
	e := newEnv(t, "home/.codex")
	cfg := filepath.Join(e.roots.Home, ".codex", "config.toml")
	for _, c := range []struct {
		body string
		note bool
	}{
		{"model = \"o3\"\nrespect_system_proxy = true # use the OS proxy\n", true},
		{"respect_system_proxy=true\n", true},
		{"respect_system_proxy = false\n", false},
		{"# respect_system_proxy = true\n", false},
		{"", false},
	} {
		put(t, cfg, []byte(c.body))
		note := e.target("codex").Note
		if got := strings.Contains(note, "respect_system_proxy"); got != c.note {
			t.Errorf("config %q: note %q, want note=%v", c.body, note, c.note)
		}
		if e.target("gemini").Note != "" && strings.Contains(e.target("gemini").Note, "respect_system_proxy") {
			t.Errorf("gemini got the codex note")
		}
	}
	put(t, cfg, []byte("respect_system_proxy = true\n"))
	mustEnable(t, e.m)
	mustDisable(t, e.m)
	if got := read(t, cfg); string(got) != "respect_system_proxy = true\n" {
		t.Errorf("config.toml was edited: %q", got)
	}
}

// cleanEnv is the test process environment without the variables the
// wrappers and blocks set, plus PATH and extra.
func cleanEnv(path string, extra ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "PATH", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "ZATVOR_WRAPPED":
			continue
		}
		out = append(out, kv)
	}
	return append(append(out, "PATH="+path), extra...)
}

// wrapperCmds are the wrapper invocations runnable on this OS: the sh
// wrapper on Linux/macOS; codex.cmd and, when present, codex.ps1 on Windows.
func wrapperCmds(t *testing.T, binDir string) map[string][]string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return map[string][]string{"sh": {filepath.Join(binDir, "codex")}}
	}
	cmds := map[string][]string{"cmd": {"cmd.exe", "/d", "/c", filepath.Join(binDir, "codex.cmd")}}
	if ps, err := exec.LookPath("powershell"); err == nil {
		cmds["ps1"] = []string{ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(binDir, "codex.ps1")}
	}
	return cmds
}

// fakeCodex puts a "real" codex in a new directory that prints what it got.
func fakeCodex(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		put(t, filepath.Join(dir, "codex.cmd"), []byte("@echo off\r\necho real:%HTTPS_PROXY%:%NO_PROXY%:%ZATVOR_WRAPPED%:%*\r\n"))
	} else if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\necho \"real:$HTTPS_PROXY:$NO_PROXY:$ZATVOR_WRAPPED:$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWrapperFindsRealToolNotItself(t *testing.T) {
	e := newEnv(t)
	put(t, e.roots.StateFile, []byte(testProxy))
	mustEnable(t, e.m)
	tg := e.target("codex")
	if tg.Path != e.roots.BinDir || tg.State != On {
		t.Fatalf("codex target = %+v, want On at BinDir", tg)
	}
	for _, n := range []string{"codex.cmd", "codex.ps1", "codex", "gemini.cmd", "gemini.ps1", "gemini"} {
		if _, err := os.Stat(filepath.Join(e.roots.BinDir, n)); err != nil {
			t.Errorf("wrapper %s: %v", n, err)
		}
	}
	realDir := fakeCodex(t)
	sep := string(os.PathListSeparator)
	// BinDir first, as the user would put it, once more with a trailing separator.
	path := e.roots.BinDir + sep + e.roots.BinDir + string(filepath.Separator) + sep + realDir + sep + os.Getenv("PATH")
	for kind, args := range wrapperCmds(t, e.roots.BinDir) {
		cmd := exec.Command(args[0], append(args[1:], "exec", "hi")...)
		cmd.Env = cleanEnv(path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", kind, err, out)
		}
		want := "real:" + testProxy + ":localhost,127.0.0.1,::1:1:exec hi"
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s wrapper ran %q, want %q", kind, got, want)
		}
		if strings.Contains(string(out), "PATH") {
			t.Errorf("%s: unexpected output %q", kind, out)
		}

		// Only the wrapper on PATH: it fails instead of calling itself.
		self := exec.Command(args[0], args[1:]...)
		self.Env = cleanEnv(e.roots.BinDir + sep + filepath.Dir(self.Path))
		if out, err := self.CombinedOutput(); err == nil || !strings.Contains(string(out), "not found") {
			t.Errorf("%s without a real tool: err=%v out=%s", kind, err, out)
		}

		// R32: ZATVOR_WRAPPED is a depth counter. A tool running itself
		// again through PATH works; depth 8 is refused as self-recursion.
		for _, c := range []struct {
			in, child string // "" child: refused
		}{{"7", "8"}, {"007", "8"}, {"abc", "1"}, {"", "1"}, {"8", ""}, {"12", ""}, {"123456789012", ""}} {
			nested := exec.Command(args[0], append(args[1:], "x")...)
			nested.Env = cleanEnv(path, "ZATVOR_WRAPPED="+c.in)
			out, err := nested.CombinedOutput()
			if c.child != "" {
				want := "real:" + testProxy + ":localhost,127.0.0.1,::1:" + c.child + ":x"
				if err != nil || strings.TrimSpace(string(out)) != want {
					t.Errorf("%s at depth %q: err=%v out=%q, want %q", kind, c.in, err, out, want)
				}
				continue
			}
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 1 || !strings.Contains(string(out), "starting itself") || strings.Contains(string(out), "real:") {
				t.Errorf("%s at depth %q: err=%v out=%s, want a refusal", kind, c.in, err, out)
			}
		}
	}

	mustDisable(t, e.m)
	if ents, _ := os.ReadDir(e.roots.BinDir); len(ents) != 0 {
		t.Errorf("Disable left wrappers: %v", ents)
	}
	if tg := e.target("codex"); tg.State != Off {
		t.Errorf("codex after Disable: %q", tg.State)
	}
}

// A state file that is not exactly http://127.0.0.1:<port> is treated as
// empty by every wrapper and block, and is never executed.
var hostileStates = []string{
	"x\" & echo PWNED & rem \"",
	"http://127.0.0.1:1\" & echo PWNED & rem \"",
	"http://127.0.0.1:1 & echo PWNED",
	"$(echo PWNED)",
	"http://evil.example:8080",
	"http://127.0.0.1:",
	"http://127.0.0.1:123456",
	"http://127.0.0.1:80/x",
}

func TestHostileStateFileIgnored(t *testing.T) {
	e := newEnv(t)
	mustEnable(t, e.m)
	realDir := fakeCodex(t)
	path := e.roots.BinDir + string(os.PathListSeparator) + realDir + string(os.PathListSeparator) + os.Getenv("PATH")
	for _, st := range hostileStates {
		put(t, e.roots.StateFile, []byte(st))
		for kind, args := range wrapperCmds(t, e.roots.BinDir) {
			cmd := exec.Command(args[0], append(args[1:], "x")...)
			cmd.Env = cleanEnv(path)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s state %q: %v: %s", kind, st, err, out)
			}
			if got := strings.TrimSpace(string(out)); got != "real:::1:x" {
				t.Errorf("%s with state %q ran %q, want no proxy", kind, st, got)
			}
		}
	}

	bashPath, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		return
	}
	for _, st := range hostileStates {
		put(t, e.roots.StateFile, []byte(st))
		script := bashBlock(e.roots.StateFile) + "echo \"${HTTPS_PROXY-unset}|${NO_PROXY-unset}\"\n"
		cmd := exec.Command(bashPath, "--norc", "--noprofile", "-c", script)
		cmd.Env = cleanEnv(os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != "unset|unset\n" {
			t.Errorf("bash block with state %q: %v %q", st, err, out)
		}
	}
}

func TestWrapperGolden(t *testing.T) {
	base := filepath.Join(string(filepath.Separator)+"zatvor", "data")
	bin, state := filepath.Join(base, "bin"), filepath.Join(base, "run", "devtools.proxy")
	golden(t, "codex.cmd", cmdWrapper("codex", bin, state))
	golden(t, "codex.ps1", ps1Wrapper("codex", bin, state))
	cmd := cmdWrapper("codex", bin, state)
	for _, want := range []string{"EnableDelayedExpansion", `"!ZATVOR_PROXY:~0,17!"=="http://127.0.0.1:"`, "ZATVOR_WRAPPED"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("cmd wrapper lacks %q", want)
		}
	}
	if strings.Contains(cmd, "%ZATVOR_PROXY%") {
		t.Errorf("cmd wrapper expands the raw state line at parse time")
	}
}

// journalCheckFS asserts that a write of a user file is preceded by a pending
// journal entry whose Applied is the projection of the bytes being written.
type journalCheckFS struct {
	FS
	t       *testing.T
	j       *journal.Journal
	checked int
}

func (f *journalCheckFS) WriteFile(path string, data []byte, w WriteOpts) error {
	if w.Backup { // user files only; wrappers are ours
		f.checked++
		p := pendingFor(f.t, f.j, path)
		if len(p) == 0 {
			f.t.Errorf("write of %s without a pending journal entry", path)
		} else {
			last := p[len(p)-1]
			tg, _, _ := strings.Cut(last.Target, ":")
			proj, err := projectionOf(tg, data)
			if err != nil || !bytes.Equal(canonJSON(proj), canonJSON(last.Applied)) {
				f.t.Errorf("journaled Applied %s does not match the written bytes (%s, %v)", last.Applied, proj, err)
			}
		}
	}
	return f.FS.WriteFile(path, data, w)
}

func canonJSON(b []byte) []byte {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	c, _ := json.Marshal(v)
	return c
}

func TestJournaledBeforeWrite(t *testing.T) {
	e := newEnv(t, "docs/WindowsPowerShell", "home/.claude", "appdata/Code/User")
	cfs := &journalCheckFS{FS: e.fs, t: t, j: e.j}
	m := testManager(e.roots, e.j, cfs)
	put(t, filepath.Join(e.roots.AppData, "Code", "User", "settings.json"), fixture(t, "vscode_settings.jsonc"))
	mustEnable(t, m)
	if cfs.checked != 4 { // pwsh5, bash, claude, vscode
		t.Errorf("checked %d user-file writes, want 4", cfs.checked)
	}
	p, _ := e.j.Pending()
	for _, en := range p {
		if en.Kind != Kind {
			t.Errorf("entry kind %q", en.Kind)
		}
		name, path, _ := strings.Cut(en.Target, ":")
		if !filepath.IsAbs(path) || name == "" {
			t.Errorf("target %q is not <name>:<absolute path>", en.Target)
		}
	}
	if len(p) != 4 {
		t.Errorf("pending entries = %d, want 4 (one per file)", len(p))
	}
}

func TestRevertAfterCrash(t *testing.T) {
	e := newEnv(t, "docs/WindowsPowerShell", "appdata/Code/User")
	orig := fixture(t, "vscode_settings.jsonc")
	vs := e.path("vscode")
	put(t, vs, orig)
	mustEnable(t, e.m)

	// The daemon dies; the next start reverts from the journal alone.
	m2 := testManager(e.roots, e.j, &osFS{})
	for _, r := range e.j.RevertAll(map[string]journal.Reverter{Kind: m2.Reverter()}) {
		if r.Outcome != journal.Restored {
			t.Errorf("%s: %s %v", r.Target, r.Outcome, r.Err)
		}
	}
	if got := read(t, vs); !bytes.Equal(got, orig) {
		t.Errorf("vscode settings not restored:\n%q", got)
	}
	if _, err := os.Stat(e.path("pwsh5")); !os.IsNotExist(err) {
		t.Errorf("the pwsh5 profile we created is still there: %v", err)
	}
}

func TestRecorderChangesNothing(t *testing.T) {
	e := newEnv(t, "home/.claude")
	claude := e.path("claude")
	orig := fixture(t, "claude_settings.json")
	put(t, claude, orig)
	var log bytes.Buffer
	m := testManager(e.roots, e.j, NewRecorder(&log))
	mustEnable(t, m)
	if got := read(t, claude); !bytes.Equal(got, orig) {
		t.Errorf("recorder changed the file")
	}
	if _, err := os.Stat(e.roots.BinDir); !os.IsNotExist(err) {
		t.Errorf("recorder created BinDir: %v", err)
	}
	if _, err := os.Stat(e.path("bash")); !os.IsNotExist(err) {
		t.Errorf("recorder created .bashrc")
	}
	if s := statusOf(m, "claude"); s != On {
		t.Errorf("recorded state %q, want on", s)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	var writes int
	for _, l := range lines {
		var rec struct {
			Op   string `json:"op"`
			Args struct {
				Path string `json:"path"`
			} `json:"args"`
		}
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		if rec.Op == "file.write" {
			writes++
		}
		if strings.Contains(l, `"FOO"`) || strings.Contains(l, "opus") {
			t.Errorf("recorder logged file content: %s", l)
		}
	}
	if writes == 0 {
		t.Errorf("no file.write recorded:\n%s", log.String())
	}
	mustDisable(t, m)
	if got := read(t, claude); !bytes.Equal(got, orig) {
		t.Errorf("recorder changed the file on Disable")
	}
	if s := statusOf(m, "claude"); s != Off {
		t.Errorf("recorded state after Disable %q, want off", s)
	}
}

func statusOf(m *Manager, name string) State {
	for _, tg := range m.Status() {
		if tg.Name == name {
			return tg.State
		}
	}
	return ""
}

// Windows PowerShell 5.1 reads BOM-less scripts as ANSI and cmd.exe reads
// batch files as OEM, so a Cyrillic user name must not appear literally.
func TestNonASCIIPathsStayASCII(t *testing.T) {
	base := filepath.Join(string(filepath.Separator)+"Users", "Артур", "AppData", "Local", "Zatvor")
	state := filepath.Join(base, "run", "devtools.proxy")
	bin := filepath.Join(base, "bin")
	if b := pwshBlock(state); !isASCII(b) || !strings.Contains(b, "FromBase64String") {
		t.Errorf("PowerShell block is not ASCII or does not decode the path:\n%s", b)
	}
	for _, f := range wrapperFiles("codex", bin, state) {
		if f.name == "codex" {
			continue // POSIX shells read UTF-8
		}
		if !isASCII(f.body) {
			t.Errorf("%s is not ASCII", f.name)
		}
	}
	if !strings.Contains(cmdWrapper("codex", bin, state), `%~dp0..\run\devtools.proxy`) {
		t.Errorf("cmd wrapper does not find the state file relative to itself")
	}
}

func TestUnsetRootIsMissing(t *testing.T) {
	e := newEnv(t)
	r := e.roots
	r.Documents, r.AppData, r.Home = "", "", ""
	m := testManager(r, e.j, e.fs)
	mustEnable(t, m)
	for _, n := range []string{"pwsh5", "pwsh7", "vscode", "bash", "claude"} {
		if s := statusOf(m, n); s != Missing {
			t.Errorf("%s with an unset root: %q, want missing", n, s)
		}
	}
	if ents, _ := os.ReadDir("."); len(ents) == 0 {
		t.Fatal("cannot list the working directory")
	}
	for _, d := range []string{"WindowsPowerShell", "PowerShell", "Code"} {
		if _, err := os.Stat(d); err == nil {
			t.Errorf("created %s relative to the working directory", d)
		}
	}
}

// The owning app changes one of our keys between RevertAll's check and our
// rename: the revert must not put our Prev over their value.
func TestRevertNeverClobbersARacingChange(t *testing.T) {
	e := newEnv(t, "home/.claude")
	path := e.path("claude")
	put(t, path, fixture(t, "claude_settings.json"))
	mustEnable(t, e.m)
	var theirs []byte
	e.fs.beforeRename = func(p string) {
		if p != path || theirs != nil {
			return
		}
		theirs = bytes.Replace(read(t, path), []byte(testProxy), []byte("http://other.example:1"), 1)
		put(t, path, theirs)
	}
	mustDisable(t, e.m)
	if theirs == nil {
		t.Fatal("the racing write never happened")
	}
	if got := read(t, path); !bytes.Equal(got, theirs) {
		t.Errorf("revert clobbered the racing change:\n got %s\nwant %s", got, theirs)
	}
	var skipped bool
	for _, r := range e.m.LastRevert() {
		skipped = skipped || (r.Outcome == journal.SkippedChangedByOther && strings.HasPrefix(r.Target, "claude:"))
	}
	if !skipped {
		t.Errorf("want SkippedChangedByOther, got %+v", e.m.LastRevert())
	}
	if p := pendingFor(t, e.j, path); len(p) != 0 {
		t.Errorf("%d entries still pending", len(p))
	}
}

// R30: every zatvor block is ours, journaled or not.
func TestStaleBlockIsOurs(t *testing.T) {
	e := newEnv(t)
	bashrc := e.path("bash")
	user := "alias ll='ls -l'\n"
	stale := beginMarker + "\necho old zatvor\n" + endMarker + "\n"
	put(t, bashrc, []byte(user+"\n"+stale))
	if tg := e.target("bash"); tg.State != Conflict || !strings.Contains(tg.Note, "not journaled") {
		t.Errorf("stale block: %+v", tg)
	}
	mustEnable(t, e.m)
	if got := string(read(t, bashrc)); strings.Contains(got, "echo old zatvor") || strings.Count(got, beginMarker) != 1 {
		t.Errorf("stale block not replaced:\n%s", got)
	}
	mustDisable(t, e.m)
	if got := string(read(t, bashrc)); got != user {
		t.Errorf("Disable left %q, want %q", got, user)
	}

	// The current block, left by a lost journal: Enable takes it over.
	put(t, bashrc, []byte(user+"\n"+bashBlock(e.roots.StateFile)))
	mustEnable(t, e.m)
	if tg := e.target("bash"); tg.State != On {
		t.Errorf("adopted block: %+v", tg)
	}
	mustDisable(t, e.m)
	if got := string(read(t, bashrc)); got != user {
		t.Errorf("adopted block not removed: %q", got)
	}
}

// R31: a missing Windows PowerShell 5.1 profile is created only when the
// execution policy lets profiles run.
func TestPwsh5ExecutionPolicy(t *testing.T) {
	for _, c := range []struct {
		policy string
		create bool
	}{{"RemoteSigned", true}, {"unrestricted", true}, {"Bypass", true}, {"Restricted", false}, {"AllSigned", false}, {"", false}} {
		e := newEnv(t, "docs/WindowsPowerShell")
		e.m.policy = func() string { return c.policy }
		mustEnable(t, e.m)
		_, err := os.Stat(e.path("pwsh5"))
		if created := err == nil; created != c.create {
			t.Errorf("policy %q: created=%v, want %v", c.policy, created, c.create)
		}
		tg := e.target("pwsh5")
		if !c.create && (tg.State != Missing || tg.Note == "") {
			t.Errorf("policy %q: %+v, want missing with a note", c.policy, tg)
		}
		if c.policy == "Restricted" && !strings.Contains(tg.Note, "execution policy prevents profiles") {
			t.Errorf("note %q", tg.Note)
		}
	}
	// An existing profile is edited whatever the policy.
	e := newEnv(t, "docs/WindowsPowerShell")
	e.m.policy = func() string { return "Restricted" }
	put(t, e.path("pwsh5"), fixture(t, "profile_crlf_bom.ps1"))
	mustEnable(t, e.m)
	if tg := e.target("pwsh5"); tg.State != On {
		t.Errorf("existing profile under Restricted: %+v", tg)
	}
}

func TestDuplicateOwnKeysRefused(t *testing.T) {
	e := newEnv(t, "home/.claude", "appdata/Code/User")
	claude, vs := e.path("claude"), e.path("vscode")
	dupEnv := []byte("{\n  \"env\": {\"A\": \"1\"},\n  \"env\": {\"B\": \"2\"}\n}\n")
	dupKey := []byte("{\n  \"http.proxy\": \"a\",\n  \"http.proxy\": \"b\"\n}\n")
	put(t, claude, dupEnv)
	put(t, vs, dupKey)
	err := e.m.Enable(testPort)
	for _, n := range []string{"claude", "vscode"} {
		if !hasCode(err, n, CodeUnsupported) {
			t.Errorf("%s: Enable = %v, want %s", n, err, CodeUnsupported)
		}
	}
	if !bytes.Equal(read(t, claude), dupEnv) || !bytes.Equal(read(t, vs), dupKey) {
		t.Errorf("a file with duplicate keys was changed")
	}
}

func hasCode(err error, target, code string) bool {
	var errs []error
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		errs = j.Unwrap()
	} else if err != nil {
		errs = []error{err}
	}
	for _, e := range errs {
		var de *Error
		if errors.As(e, &de) && de.Target == target && de.Code == code {
			return true
		}
	}
	return false
}

func TestBrokenSymlinkUnsupported(t *testing.T) {
	e := newEnv(t)
	link := e.path("bash")
	symlinkOrSkip(t, filepath.Join(t.TempDir(), "gone"), link)
	if err := e.m.Enable(testPort); !hasCode(err, "bash", CodeUnsupported) {
		t.Fatalf("Enable = %v, want %s for bash", err, CodeUnsupported)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("broken link replaced: %v", err)
	}
	if tg := e.target("bash"); tg.State != Conflict {
		t.Errorf("state %q, want conflict", tg.State)
	}
}

func TestNoteWhenBlockIsNotLast(t *testing.T) {
	e := newEnv(t)
	mustEnable(t, e.m)
	if tg := e.target("bash"); tg.Note != "" {
		t.Errorf("unexpected note %q", tg.Note)
	}
	put(t, e.path("bash"), append(read(t, e.path("bash")), []byte("PROMPT_COMMAND=mine\n")...))
	if tg := e.target("bash"); tg.State != On || !strings.Contains(tg.Note, "not the last") {
		t.Errorf("block not last: %+v", tg)
	}
}

// A second Enable that changes our own journaled block (here: a new state
// file path) chains on the first entry: Disable unwinds both and deletes
// the file we created, with nothing reported as changed by someone else.
func TestSecondEnableChainsOwnBlock(t *testing.T) {
	e := newEnv(t)
	mustEnable(t, e.m)
	r := e.roots
	r.StateFile = filepath.Join(filepath.Dir(r.StateFile), "devtools2.proxy")
	m2 := testManager(r, e.j, e.fs)
	mustEnable(t, m2)
	if got := string(read(t, e.path("bash"))); !strings.Contains(got, "devtools2.proxy") || strings.Count(got, beginMarker) != 1 {
		t.Fatalf("second Enable did not replace the block:\n%s", got)
	}
	mustDisable(t, m2)
	if _, err := os.Stat(e.path("bash")); !os.IsNotExist(err) {
		t.Errorf("the .bashrc we created is still there: %v", err)
	}
	for _, res := range m2.LastRevert() {
		if res.Outcome != journal.Restored {
			t.Errorf("%s: %s %v", res.Target, res.Outcome, res.Err)
		}
	}
}

// cmd cannot run here. The depth is cleaned in this order: an all-zero
// value becomes 0 while it is defined, leading zeros go (007 → 7, and "0"
// → nothing, so it is re-defined), then the three-digit cap.
func TestCmdDepthStripsZerosBeforeCap(t *testing.T) {
	w := strings.ReplaceAll(cmdWrapper("codex", filepath.FromSlash("/z/bin"), filepath.FromSlash("/z/run/devtools.proxy")), "\r\n", "\n")
	want := `if not defined ZATVOR_D set "ZATVOR_D=0"
if "!ZATVOR_D:0=!"=="" set "ZATVOR_D=0"
for /f "tokens=* delims=0" %%N in ("!ZATVOR_D!") do set "ZATVOR_D=%%N"
if not defined ZATVOR_D set "ZATVOR_D=0"
if not "!ZATVOR_D:~2!"=="" set "ZATVOR_D=99"
`
	if !strings.Contains(w, want) {
		t.Errorf("cmd wrapper lacks the depth sequence:\n%s", want)
	}
}

// cmd expands !X:~n! and %X:a=b% of an undefined X to literal text. Every
// such use must be guarded: "if defined X" earlier on the same line, the
// line right after "if not defined X set", or after "if not defined X goto".
func TestCmdNeverExpandsUndefinedWithModifiers(t *testing.T) {
	use := regexp.MustCompile(`[!%]([A-Za-z_]+):`)
	for _, tool := range wrappedTools {
		lines := strings.Split(cmdWrapper(tool, filepath.FromSlash("/z/bin"), filepath.FromSlash("/z/run/devtools.proxy")), "\r\n")
		for i, l := range lines {
			for _, m := range use.FindAllStringSubmatchIndex(l, -1) {
				v := l[m[2]:m[3]]
				if v == "PATH" || strings.HasPrefix(l, "rem ") {
					continue // PATH is always set; comments are not run
				}
				ok := strings.Contains(l[:m[0]], "if defined "+v+" ") ||
					(i > 0 && strings.HasPrefix(lines[i-1], "if not defined "+v+" set "))
				for _, prev := range lines[:i] {
					ok = ok || strings.HasPrefix(prev, "if not defined "+v+" goto ")
				}
				if !ok {
					t.Errorf("%s.cmd line %d expands %s with a modifier while it may be undefined: %s", tool, i+1, v, l)
				}
			}
		}
	}
}

// writeRecorder counts every mutating call.
type writeRecorder struct {
	FS
	n int
}

func (r *writeRecorder) WriteFile(p string, d []byte, o WriteOpts) error {
	r.n++
	return r.FS.WriteFile(p, d, o)
}
func (r *writeRecorder) Remove(p string) error   { r.n++; return r.FS.Remove(p) }
func (r *writeRecorder) MkdirAll(p string) error { r.n++; return r.FS.MkdirAll(p) }

// Status is what GET /v1/devtools serves: it must never touch a file.
func TestStatusWritesNothing(t *testing.T) {
	e := newEnv(t, "home/.claude", "docs/PowerShell")
	mustEnable(t, e.m)
	rec := &writeRecorder{FS: e.fs}
	m := testManager(e.roots, e.j, rec)
	before := read(t, e.path("claude"))
	if got := m.Status(); len(got) != 7 {
		t.Fatalf("Status has %d targets, want 7", len(got))
	}
	if rec.n != 0 {
		t.Errorf("Status made %d writes, want 0", rec.n)
	}
	if !bytes.Equal(read(t, e.path("claude")), before) {
		t.Errorf("Status changed the claude settings file")
	}
}
