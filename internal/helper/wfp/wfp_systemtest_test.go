//go:build systemtest && windows

package wfp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/nettest"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/helper/server"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

func TestMain(m *testing.M) { systest.Main(m) }

var netipLoopback = netip.MustParseAddr("127.0.0.1")

// rig is one test's engine, blocked executable and listeners. Its cleanup
// removes our provider and checks that nothing of it is left.
type rig struct {
	e    *Engine
	sid  string
	copy string          // the only executable blocked: a fresh curl.exe copy
	ids  []string        // its app IDs (each rule has one filter per app ID)
	lan  *nettest.Server // on the runner's primary IPv4
	lo   *nettest.Server // on 127.0.0.1
}

func newRig(t *testing.T) *rig {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	e, err := Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	e.Logf = t.Logf
	if err := e.Cleanup(); err != nil { // leftovers of an earlier failed test
		t.Fatalf("Cleanup before: %v", err)
	}
	t.Cleanup(func() {
		if err := e.Cleanup(); err != nil {
			t.Errorf("Cleanup: %v", err)
		}
		if n, err := e.Count(); err != nil || n != 0 {
			t.Errorf("after Cleanup: %d filters of our provider (%v)", n, err)
		}
		e.Close()
	})
	r := &rig{
		e:    e,
		sid:  u.User.Sid.String(),
		copy: nettest.CopyCurl(t),
		lan:  nettest.Serve(t, nettest.PrimaryIPv4(t)),
		lo:   nettest.Serve(t, netipLoopback),
	}
	r.ids, err = appIDs(r.copy)
	if err != nil {
		t.Fatalf("app IDs of %s: %v", r.copy, err)
	}
	t.Logf("copy %s: app IDs %q", r.copy, r.ids)
	// Before any block, the copy reaches both listeners.
	for _, s := range []*nettest.Server{r.lan, r.lo} {
		if c := nettest.Curl(t, r.copy, s.URL); c != 0 {
			t.Fatalf("before any block, the copy cannot reach %s (curl exit %d)", s.URL, c)
		}
	}
	return r
}

func (r *rig) compile(level rules.Level, group string, ports ...uint16) []rules.Rule {
	return rules.Compile("systemtest", r.sid, []rules.GroupBlock{{Group: group, Paths: []string{r.copy}, Level: level, DenyLoopbackPorts: ports}})
}

func (r *rig) apply(t *testing.T, rs []rules.Rule) {
	t.Helper()
	if err := r.e.Apply(rs); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

func wantBlocked(t *testing.T, exe, url string) {
	t.Helper()
	if c := nettest.Curl(t, exe, url); !nettest.Blocked(c) {
		t.Fatalf("%s -> %s: curl exit %d, want a blocked connect (7 or 28)", filepath.Base(exe), url, c)
	}
}

func wantReach(t *testing.T, exe, url string) {
	t.Helper()
	if c := nettest.Curl(t, exe, url); c != 0 {
		t.Fatalf("%s -> %s: curl exit %d, want 0", filepath.Base(exe), url, c)
	}
}

func TestProxyOnlyBlocksRemoteAllowsLoopback(t *testing.T) {
	systest.Require(t)
	r := newRig(t)
	// A path that does not exist is skipped; it does not fail the set.
	missing := filepath.Join(filepath.Dir(r.copy), "missing.exe")
	rs := rules.Compile("systemtest", r.sid, []rules.GroupBlock{{Group: "g", Paths: []string{r.copy, missing}, Level: rules.LevelProxyOnly}})
	r.apply(t, rs)

	wantBlocked(t, r.copy, r.lan.URL)
	wantReach(t, r.copy, r.lo.URL)
	wantReach(t, nettest.SystemCurl(t), r.lan.URL) // another path: not blocked

	want := len(r.compile(rules.LevelProxyOnly, "g")) * len(r.ids)
	if n, err := r.e.Count(); err != nil || n != want {
		t.Fatalf("Count = %d, %v; want %d (the missing path skipped)", n, err, want)
	}
	// Applying the same set again changes nothing.
	r.apply(t, rs)
	if n, _ := r.e.Count(); n != want {
		t.Fatalf("after a second Apply: %d filters, want %d", n, want)
	}
}

// TestEveryFilterIsOurUsers: every filter of our provider is in our
// sublayer and carries the app ID and a user condition for our SID only
// (ruling R3-1).
func TestEveryFilterIsOurUsers(t *testing.T) {
	systest.Require(t)
	r := newRig(t)
	rs := r.compile(rules.LevelCut, "g", r.lo.Port)
	r.apply(t, rs)
	r.e.mu.Lock()
	fs, err := r.e.ourFilters(true)
	r.e.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != len(rs)*len(r.ids) {
		t.Fatalf("%d filters, want %d (%d rules x %d app IDs)", len(fs), len(rs)*len(r.ids), len(rs), len(r.ids))
	}
	wantSDDL, err := UserSDDL(r.sid)
	if err != nil {
		t.Fatal(err)
	}
	want := daclACEs(t, wantSDDL)
	for _, f := range fs {
		if f.Sublayer != windows.GUID(SublayerID) {
			t.Errorf("filter %s is in sublayer %s", f.ID, f.Sublayer)
		}
		var app, user int
		for _, c := range f.Conds {
			switch c.Field {
			case windows.GUID(wf.FieldALEAppID):
				app++
				if !slices.Contains(r.ids, c.App) {
					t.Errorf("filter %s: app ID %q is not one of the copy's %q", f.ID, c.App, r.ids)
				}
			case windows.GUID(wf.FieldALEUserID):
				user++
				// Compared by SID value and mask: Windows renders some SIDs
				// as aliases (the built-in Administrator as LA).
				if got := daclACEs(t, c.SDDL); !slices.Equal(got, want) {
					t.Errorf("filter %s: user condition %q has ACEs %v, want %v (%q)", f.ID, c.SDDL, got, want, wantSDDL)
				}
			}
		}
		if app != 1 || user != 1 {
			t.Errorf("filter %s: %d app ID and %d user conditions, want 1 and 1", f.ID, app, user)
		}
	}
}

// daclACEs returns the ACEs of the DACL of the security descriptor sddl as
// "type:flags:mask:SID" strings, in order, the SID in its S-1-... form
// (windows.SID.String), whatever alias the SDDL used for it.
func daclACEs(t *testing.T, sddl string) []string {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatalf("parse SDDL %q: %v", sddl, err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		t.Fatalf("DACL of %q: %v", sddl, err)
	}
	var out []string
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			t.Fatalf("GetAce %d of %q: %v", i, sddl, err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		out = append(out, fmt.Sprintf("%d:%d:%#x:%s", ace.Header.AceType, ace.Header.AceFlags, ace.Mask, sid.String()))
	}
	return out
}

// TestOtherUserNotBlocked runs the blocked copy as SYSTEM (a scheduled
// task): our runner user's block must not apply to it.
func TestOtherUserNotBlocked(t *testing.T) {
	systest.Require(t)
	r := newRig(t)
	r.apply(t, r.compile(rules.LevelProxyOnly, "g"))
	wantBlocked(t, r.copy, r.lan.URL)

	dir := filepath.Dir(r.copy)
	if strings.ContainsAny(dir, " &^%\"") {
		t.Fatalf("temp directory %q has characters the task command line cannot carry", dir)
	}
	out := filepath.Join(dir, "system-exit.txt")
	script := filepath.Join(dir, "run.cmd")
	body := fmt.Sprintf("@echo off\r\n\"%s\" -s -o NUL --noproxy * --max-time 3 %s\r\necho %%ERRORLEVEL%% > \"%s.tmp\"\r\nmove /y \"%s.tmp\" \"%s\" >NUL\r\n",
		r.copy, r.lan.URL, out, out, out)
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	task := "zatvor-wfp-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if b, err := exec.Command("schtasks", "/Create", "/TN", task, "/SC", "ONCE", "/ST", "00:00",
		"/RU", "SYSTEM", "/TR", script, "/F").CombinedOutput(); err != nil {
		t.Fatalf("schtasks /Create: %v\n%s", err, b)
	}
	t.Cleanup(func() { _ = exec.Command("schtasks", "/Delete", "/TN", task, "/F").Run() })
	before := r.lan.Accepted.Load()
	if b, err := exec.Command("schtasks", "/Run", "/TN", task).CombinedOutput(); err != nil {
		t.Fatalf("schtasks /Run: %v\n%s", err, b)
	}
	var code string
	if !nettest.WaitFor(60*time.Second, func() bool {
		b, err := os.ReadFile(out)
		code = strings.TrimSpace(string(b))
		return err == nil && code != ""
	}) {
		t.Fatal("the SYSTEM task did not report")
	}
	if code != "0" || r.lan.Accepted.Load() == before {
		t.Fatalf("the copy running as SYSTEM: curl exit %s, accepted %d new connections; want 0 and >0 (a block for our user must not apply to another user)",
			code, r.lan.Accepted.Load()-before)
	}
	// And still blocked for us.
	wantBlocked(t, r.copy, r.lan.URL)
}

func TestCutDeniesOurPort(t *testing.T) {
	systest.Require(t)
	r := newRig(t)
	b := nettest.Serve(t, netipLoopback) // another loopback listener: allowed
	r.apply(t, r.compile(rules.LevelCut, "g", r.lo.Port))

	wantBlocked(t, r.copy, r.lo.URL)
	wantReach(t, r.copy, b.URL)
	wantBlocked(t, r.copy, r.lan.URL)
}

// TestApplyReplaceNoGap switches between two sets with no filter key in
// common (another group, another level), 200 times, while the copy keeps
// connecting to the remote listener: not one connection may get through.
func TestApplyReplaceNoGap(t *testing.T) {
	systest.Require(t)
	r := newRig(t)
	a := r.compile(rules.LevelCut, "a", 1)
	b := r.compile(rules.LevelProxyOnly, "b")
	r.apply(t, a)
	wantBlocked(t, r.copy, r.lan.URL)

	before := r.lan.Accepted.Load()
	var stop atomic.Bool
	var tries, ok atomic.Int64
	var failed atomic.Value
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			tries.Add(1)
			if c, err := nettest.TryCurl(r.copy, r.lan.URL); err != nil {
				failed.Store(err.Error())
			} else if c == 0 {
				ok.Add(1)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	start := time.Now()
	for i := range 200 {
		rs := a
		if i%2 == 0 {
			rs = b
		}
		if err := r.e.Apply(rs); err != nil {
			stop.Store(true)
			<-done
			t.Fatalf("Apply %d: %v", i, err)
		}
	}
	// Keep connecting a little after the last switch too.
	time.Sleep(500 * time.Millisecond)
	stop.Store(true)
	<-done
	t.Logf("200 switches in %s; %d connection attempts", time.Since(start), tries.Load())
	if f := failed.Load(); f != nil {
		t.Fatal(f)
	}
	if ok.Load() != 0 || r.lan.Accepted.Load() != before {
		t.Fatalf("%d of %d connections got through (%d accepted) while switching", ok.Load(), tries.Load(), r.lan.Accepted.Load()-before)
	}
	if tries.Load() < 5 {
		t.Fatalf("only %d connection attempts: the test proved nothing", tries.Load())
	}
	if n, _ := r.e.Count(); n != len(a)*len(r.ids) {
		t.Fatalf("after the loop: %d filters, want %d (set a)", n, len(a)*len(r.ids))
	}
}

// TestSurvivesProcessExit applies a block in a zatvor-helper --console
// child (through its state replay), kills the child and checks that the
// block holds; Cleanup then removes every filter of our provider and
// nothing of anyone else.
func TestSurvivesProcessExit(t *testing.T) {
	systest.Require(t)
	r := newRig(t)
	othersBefore := r.otherFilters(t)

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "zatvor-helper.exe")
	if b, err := exec.Command(goBin, "build", "-o", bin, "github.com/ArtikGenius/zatvor/cmd/zatvor-helper").CombinedOutput(); err != nil {
		t.Fatalf("build zatvor-helper: %v\n%s", err, b)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	writeState(t, stateDir, r.sid, rules.GroupBlock{Group: "g", Paths: []string{r.copy}, Level: rules.LevelProxyOnly})

	cmd := exec.Command(bin, "--console", "--state-dir", stateDir,
		"--pipe", `\\.\pipe\zatvor-wfp-test-`+strconv.FormatInt(time.Now().UnixNano(), 36))
	cmd.Env = append(os.Environ(), "ZATVOR_HELPER_CONSOLE_TEST=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr nettest.SyncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	listening := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "listening on") {
				listening <- true
				return
			}
		}
		listening <- false
	}()
	select {
	case ok := <-listening:
		if !ok {
			_ = cmd.Wait()
			t.Fatalf("helper exited before listening:\n%s", stderr.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("helper not listening after 60 s:\n%s", stderr.String())
	}
	if !nettest.WaitFor(5*time.Second, func() bool { return strings.Contains(stderr.String(), "started with 1 owners") }) {
		t.Fatalf("the helper did not apply the replayed state:\n%s", stderr.String())
	}
	wantBlocked(t, r.copy, r.lan.URL)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	killed = true
	time.Sleep(500 * time.Millisecond)
	wantBlocked(t, r.copy, r.lan.URL)
	if n, err := r.e.Count(); err != nil || n == 0 {
		t.Fatalf("after the helper died: %d filters (%v), want the block's", n, err)
	}

	if err := r.e.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if n, err := r.e.Count(); err != nil || n != 0 {
		t.Fatalf("after Cleanup: %d filters of our provider (%v)", n, err)
	}
	r.e.mu.Lock()
	ps, perr := r.e.s.Providers()
	sls, serr := r.e.s.Sublayers()
	r.e.mu.Unlock()
	if perr != nil || serr != nil {
		t.Fatal(perr, serr)
	}
	if hasProvider(ps) {
		t.Fatal("our provider is left after Cleanup")
	}
	for _, sl := range sls {
		if sl.ID == wf.SublayerID(SublayerID) {
			t.Fatal("our sublayer is left after Cleanup")
		}
	}
	othersAfter := r.otherFilters(t)
	for id := range othersBefore {
		if !othersAfter[id] {
			t.Errorf("filter %s of another provider disappeared", id)
		}
	}
	t.Logf("other providers' filters: %d before, %d after", len(othersBefore), len(othersAfter))
	wantReach(t, r.copy, r.lan.URL)
}

// otherFilters is the set of every filter not of our provider.
func (r *rig) otherFilters(t *testing.T) map[GUID]bool {
	t.Helper()
	r.e.mu.Lock()
	all, err := r.e.allFilters()
	r.e.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m := map[GUID]bool{}
	for _, f := range all {
		if f.Provider != ProviderID {
			m[f.ID] = true
		}
	}
	return m
}

// writeState writes the console helper's state.json with one owner (this
// process's logon) whose blocks are bs, in a directory the helper trusts
// (owner Administrators, protected DACL for SYSTEM and Administrators).
func writeState(t *testing.T, dir, sid string, bs ...rules.GroupBlock) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		t.Fatal(err)
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	p16, _ := windows.UTF16PtrFromString(dir)
	if err := windows.CreateDirectory(p16, sa); err != nil {
		t.Fatal(err)
	}
	boot, err := server.RegistryBoot{}.BootID()
	if err != nil {
		t.Fatal(err)
	}
	tok := windows.GetCurrentProcessToken()
	var st struct {
		TokenID, AuthenticationID windows.LUID
		_                         [64]byte
	}
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenStatistics, (*byte)(unsafe.Pointer(&st)), uint32(unsafe.Sizeof(st)), &n); err != nil {
		t.Fatal(err)
	}
	var session uint32
	if err := windows.GetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), 4, &n); err != nil {
		t.Fatal(err)
	}
	owner := server.OwnerKey(sid, server.LogonKey(st.AuthenticationID))
	state := server.State{Boot: boot, Owners: map[string]server.OwnerState{
		owner: {SID: sid, Session: session, Blocks: bs},
	}}
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}
