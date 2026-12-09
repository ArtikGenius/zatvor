//go:build systemtest && windows

package server_test

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/ArtikGenius/zatvor/internal/helper/pipe"
	"github.com/ArtikGenius/zatvor/internal/helper/proto"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/helper/server"
	"github.com/ArtikGenius/zatvor/internal/proc/testguard"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

// clientEnv makes the test binary a pipe client (see clientMain) instead of
// a test run. TestPipeCallerCheck starts copies of the test binary with it.
const clientEnv = "ZATVOR_HELPER_TEST_CLIENT_PIPE"

// clientWaitEnv=1 makes the client wait for a line on stdin before dialing.
const clientWaitEnv = "ZATVOR_HELPER_TEST_CLIENT_WAIT"

func TestMain(m *testing.M) {
	if name := os.Getenv(clientEnv); name != "" {
		os.Exit(clientMain(name))
	}
	systest.Main(m)
}

// testPath is a path that no real program has.
const testPath = `C:\zatvor-helper-systemtest\does-not-exist.exe`

// clientMain connects to the pipe, sends hello and then blocks.set, and
// prints one line per reply: "hello=<ok|code>" and "set=<ok|code>".
func clientMain(name string) int {
	if os.Getenv(clientWaitEnv) == "1" {
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
	f, err := pipe.Dial(name, 10*time.Second)
	if err != nil {
		fmt.Printf("dial=%v\n", err)
		return 3
	}
	defer f.Close()
	call := func(label string, id uint64, op string, args any) bool {
		b, _ := json.Marshal(args)
		// A write error is not final: a refused client gets "forbidden"
		// before the helper closes, which may beat this write.
		werr := proto.WriteMessage(f, proto.Request{ID: id, Op: op, Args: b})
		var r proto.Response
		if err := proto.ReadMessage(f, &r); err != nil {
			fmt.Printf("%s=read:%v (write:%v)\n", label, err, werr)
			return false
		}
		if r.OK {
			fmt.Printf("%s=ok\n", label)
			return true
		}
		fmt.Printf("%s=%s\n", label, r.Error.Code)
		return false
	}
	if !call("hello", 1, proto.OpHello, proto.HelloArgs{Proto: proto.Version}) {
		return 0
	}
	call("set", 2, proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{
		{Group: "systemtest", Paths: []string{testPath}, Level: rules.LevelCut},
	}})
	return 0
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

type recorder struct {
	mu      sync.Mutex
	applied [][]rules.Rule
	clients []server.Client
}

// startServer runs the real core with the real caller check (trusting
// trustDir) on a fresh pipe; Apply and Reset only record.
func startServer(t *testing.T, trustDir string) (string, *recorder) {
	t.Helper()
	rec := &recorder{}
	check := server.CallerCheck{Dir: trustDir}
	name := startServerWith(t, pipe.SDDL, rec, check.Admit, func(c server.Conn) (server.Client, error) {
		cl, err := check.Verify(c)
		if err != nil {
			t.Logf("verify refused: %v", err)
			return cl, err
		}
		rec.mu.Lock()
		rec.clients = append(rec.clients, cl)
		rec.mu.Unlock()
		return cl, nil
	})
	return name, rec
}

// startServerWith runs the real core on a fresh pipe with the given DACL
// and client checks.
func startServerWith(t *testing.T, sddl string, rec *recorder, admit func(server.Conn) error, verify func(server.Conn) (server.Client, error)) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := `\\.\pipe\zatvor-helper-test-` + hex.EncodeToString(b)
	srv := server.New(server.Deps{
		Admit:  admit,
		Verify: verify,
		Apply: func(rs []rules.Rule) error {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.applied = append(rec.applied, rs)
			return nil
		},
		Reset:    func([]int) ([]int, error) { return nil, nil },
		Proc:     server.WinProcOps{},
		State:    server.FileStore{Path: filepath.Join(t.TempDir(), "state.json")},
		Sessions: server.LogonSessions,
		Clock:    testBoot{},
		Version:  "systemtest",
		Logf:     t.Logf,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	ln, err := pipe.Listen(name, sddl)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.Serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return name
}

func runClient(t *testing.T, exe, pipeName string) string {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), clientEnv+"="+pipeName)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("client %s: %v (output %q)", exe, err, out)
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n")
}

func ownIdentity(t *testing.T) (sid string, session uint32) {
	t.Helper()
	tok := windows.GetCurrentProcessToken()
	u, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		t.Fatal(err)
	}
	return u.User.Sid.String(), session
}

func TestPipeCallerCheck(t *testing.T) {
	systest.Require(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	trust := filepath.Join(dir, "trust")
	daemon := filepath.Join(trust, server.DaemonExe)
	cli := filepath.Join(trust, server.CLIExe)
	elsewhere := filepath.Join(dir, "other", server.DaemonExe)
	for _, p := range []string{daemon, cli, elsewhere} {
		copyFile(t, self, p)
	}
	name, rec := startServer(t, trust)
	// The two sides of the comparison: the client's image path is the path
	// it was started with (often with 8.3 names on the runner), expanded by
	// GetLongPathName; the trusted side is GetFinalPathNameByHandle.
	long, lerr := server.LongPath(daemon)
	final, ferr := server.FinalPath(daemon)
	t.Logf("daemon started as %s; long %q (%v); trusted final %q (%v)", daemon, long, lerr, final, ferr)

	// The daemon copy in the trusted directory is served in full.
	if out := runClient(t, daemon, name); out != "hello=ok\nset=ok\n" {
		t.Fatalf("trusted zatvord.exe: %q", out)
	}
	rec.mu.Lock()
	if len(rec.clients) != 1 {
		t.Fatalf("clients %+v", rec.clients)
	}
	cl := rec.clients[0]
	last := rec.applied[len(rec.applied)-1]
	rec.mu.Unlock()
	sid, session := ownIdentity(t)
	if !cl.Full || !strings.EqualFold(cl.SID, sid) || cl.Session != session ||
		!regexp.MustCompile(`^`+regexp.QuoteMeta(cl.SID)+`:[0-9a-f]{16}$`).MatchString(cl.Owner) {
		t.Fatalf("client %+v, want full, SID %s, session %d", cl, sid, session)
	}
	if logons := server.LogonSessions(); logons == nil || !logons[cl.Owner[len(cl.SID)+1:]] {
		t.Fatalf("the client's logon session %q is not among the live ones", cl.Owner)
	}
	if len(last) == 0 || last[0].Path != testPath {
		t.Fatalf("Apply got %+v", last)
	}

	// The CLI copy gets hello only.
	if out := runClient(t, cli, name); out != "hello=ok\nset=forbidden\n" {
		t.Fatalf("trusted zatvor.exe: %q", out)
	}
	// The same binary from another directory, and the test binary itself,
	// are refused.
	for _, exe := range []string{elsewhere, self} {
		if out := runClient(t, exe, name); out != "hello=forbidden\n" {
			t.Fatalf("%s: %q", exe, out)
		}
	}
}

// TestPipeCallerCheckJunctionSwap: a client started from an untrusted
// x\zatvord.exe, whose exe is then moved out and whose directory x is
// replaced by a junction to the trusted directory, is refused: its image
// path is not resolved through the file system it controls.
//
// On the Windows Server runner (CI run 48182082834) QueryFullProcessImageName
// already reports the image's current name after the rename (...\moved.exe),
// so this refusal does not depend on the caller check alone there. The test
// stays as a guard for Windows versions that report the name the process
// was started with (...\x\zatvord.exe, which now leads through the junction
// to the trusted file): GetLongPathName keeps x as named, and
// GetFinalPathNameByHandle is never applied to a client's path.
func TestPipeCallerCheckJunctionSwap(t *testing.T) {
	systest.Require(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	trust := filepath.Join(dir, "trust")
	x := filepath.Join(dir, "x")
	copyFile(t, self, filepath.Join(trust, server.DaemonExe))
	copyFile(t, self, filepath.Join(x, server.DaemonExe))
	name, rec := startServer(t, trust)

	cmd := exec.Command(filepath.Join(x, server.DaemonExe))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), clientEnv+"="+name, clientWaitEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	// Move the running exe out, then swap x for a junction to trust.
	if err := os.Rename(filepath.Join(x, server.DaemonExe), filepath.Join(dir, "moved.exe")); err != nil {
		t.Fatalf("moving the running exe out: %v", err)
	}
	if err := os.Remove(x); err != nil {
		t.Fatalf("removing x: %v", err)
	}
	if o, err := exec.Command("cmd", "/c", "mklink", "/J", x, trust).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, o)
	}
	a, err1 := os.Stat(filepath.Join(x, server.DaemonExe))
	b, err2 := os.Stat(filepath.Join(trust, server.DaemonExe))
	if err1 != nil || err2 != nil || !os.SameFile(a, b) {
		t.Fatalf("the junction does not lead to the trusted exe: %v %v", err1, err2)
	}
	if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid)); err == nil {
		buf := make([]uint16, windows.MAX_LONG_PATH)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
			raw := windows.UTF16ToString(buf[:n])
			long, err := server.LongPath(raw)
			t.Logf("client image path after the swap: %s; long %q (%v)", raw, long, err)
		}
		windows.CloseHandle(h)
	}

	stdin.Write([]byte("go\n"))
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("client: %v (output %q)", err, out.String())
	}
	if got := strings.ReplaceAll(out.String(), "\r\n", "\n"); got != "hello=forbidden\n" {
		t.Fatalf("swapped client: %q, want hello=forbidden", got)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.clients) != 0 || len(rec.applied) > 1 {
		t.Fatalf("the swapped client was served: clients %+v", rec.clients)
	}
}

func TestWinProcOpsOwnChild(t *testing.T) {
	systest.Require(t)
	id := testguard.Spawn(t, "child")
	if err := testguard.Check(id); err != nil {
		t.Fatal(err)
	}
	sid, session := ownIdentity(t)
	ops := server.WinProcOps{}
	me := server.Client{SID: sid, Session: session, Full: true}

	if err := ops.Owned(me, id.PID); err != nil {
		t.Fatalf("Owned(own child) = %v", err)
	}
	if err := ops.Suspend(me, id); err != nil {
		t.Fatalf("Suspend(own child) = %v", err)
	}
	if err := ops.Resume(me, id); err != nil {
		t.Fatalf("Resume(own child) = %v", err)
	}
	for name, c := range map[string]server.Client{
		"other user":    {SID: "S-1-5-21-1-2-3-1001", Session: session, Full: true},
		"other session": {SID: sid, Session: session + 1, Full: true},
	} {
		if err := ops.Suspend(c, id); !errors.Is(err, server.ErrNotOwned) {
			t.Errorf("%s: Suspend = %v, want ErrNotOwned", name, err)
		}
		if err := ops.Owned(c, id.PID); !errors.Is(err, server.ErrNotOwned) {
			t.Errorf("%s: Owned = %v, want ErrNotOwned", name, err)
		}
	}
	// A stale creation time is refused before any token check.
	stale := sysapi.ProcID{PID: id.PID, Created: id.Created.Add(-time.Second)}
	if err := ops.Suspend(me, stale); !errors.Is(err, sysapi.ErrGone) {
		t.Errorf("stale ProcID: %v, want ErrGone", err)
	}
	// A SYSTEM process in session 0 (the service manager's services.exe
	// parent, wininit) is never acted on.
	if pid := findProcess(t, "services.exe"); pid != 0 {
		if err := ops.Owned(me, pid); err == nil {
			t.Errorf("services.exe (pid %d) counted as the caller's", pid)
		}
	}
	// Integrity: the elevated runner's child is High and is acted on
	// (Suspend above); winlogon.exe runs at System integrity.
	ti, err := server.TargetInfoOf(id.PID)
	if err != nil || ti.Integrity < server.IntegrityMedium || ti.Integrity > server.IntegrityHigh {
		t.Errorf("own child: %+v, %v; want Medium..High integrity", ti, err)
	}
	if pid := findProcess(t, "winlogon.exe"); pid != 0 {
		if ti, err := server.TargetInfoOf(pid); err != nil {
			t.Logf("winlogon.exe (pid %d): %v", pid, err)
		} else if ti.Integrity != server.IntegritySystem {
			t.Errorf("winlogon.exe integrity %#x, want System", ti.Integrity)
		} else if err := server.CheckTarget(server.Client{SID: ti.SID, Session: ti.Session}, ti); !errors.Is(err, sysapi.ErrAccessDenied) && !errors.Is(err, server.ErrNotOwned) {
			t.Errorf("winlogon.exe accepted: %v", err)
		}
	}
	if err := ops.Terminate(me, id); err != nil {
		t.Fatalf("Terminate(own child) = %v", err)
	}
}

func findProcess(t *testing.T, exe string) int {
	t.Helper()
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), exe) {
			return int(e.ProcessID)
		}
	}
	return 0
}

var procCreateRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

// withoutAdmins runs fn on a locked thread impersonating this process's
// token with BUILTIN\Administrators deny-only: a standard user's access to
// the pipe. It reports whether that token has the Interactive SID.
func withoutAdmins(t *testing.T, fn func(interactive bool)) {
	t.Helper()
	var proc windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &proc); err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	ba, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	disable := []windows.SIDAndAttributes{{Sid: ba}}
	var restricted windows.Token
	if r, _, e := procCreateRestrictedToken.Call(uintptr(proc), 0, 1, uintptr(unsafe.Pointer(&disable[0])),
		0, 0, 0, 0, uintptr(unsafe.Pointer(&restricted))); r == 0 {
		t.Fatalf("CreateRestrictedToken: %v", e)
	}
	defer restricted.Close()
	var imp windows.Token
	if err := windows.DuplicateTokenEx(restricted, windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, nil,
		windows.SecurityImpersonation, windows.TokenImpersonation, &imp); err != nil {
		t.Fatal(err)
	}
	defer imp.Close()
	if isAdmin, err := imp.IsMember(ba); err != nil || isAdmin {
		t.Fatalf("restricted token is still an administrator (%v)", err)
	}
	iu, err := windows.CreateWellKnownSid(windows.WinInteractiveSid)
	if err != nil {
		t.Fatal(err)
	}
	interactive, err := imp.IsMember(iu)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread() // not unlocked: the thread dies with the goroutine if revert fails
		if err := windows.SetThreadToken(nil, imp); err != nil {
			t.Errorf("SetThreadToken: %v", err)
			return
		}
		defer func() {
			if err := windows.RevertToSelf(); err != nil {
				t.Errorf("RevertToSelf: %v", err)
				return
			}
			runtime.UnlockOSThread()
		}()
		fn(interactive)
	}()
	<-done
}

// TestDialWithoutAdministrators: what the shipped DACL exists for, checked
// with a standard user's (non-admin) token:
//
//   - such a user reaches the helper with pipe.Dial and gets hello=ok;
//   - such a user cannot create a server instance of the pipe name (pipe
//     squatting: receiving other users' zatvord connections), because the
//     DACL withholds FILE_CREATE_PIPE_INSTANCE; the same CreateNamedPipe as
//     an administrator succeeds, so the refusal is the DACL's.
//
// A client open with GENERIC_WRITE is not refused to such a user: the
// Windows runner granted it (CI run 48182082834), i.e. the pipe file system
// does not demand FILE_CREATE_PIPE_INSTANCE (in FILE_GENERIC_WRITE) from a
// client. The test only logs that open and the access it was granted.
func TestDialWithoutAdministrators(t *testing.T) {
	systest.Require(t)
	sid, session := ownIdentity(t)
	served := server.Client{Owner: server.OwnerKey(sid, "0000000000000001"), SID: sid, Session: session}
	verify := func(server.Conn) (server.Client, error) { return served, nil }

	// The shipped DACL with "interactive users" replaced by this user: the
	// same access mask, whatever kind of logon the runner has.
	perUser := strings.Replace(pipe.SDDL, ";;;IU)", ";;;"+sid+")", 1)
	if perUser == pipe.SDDL {
		t.Fatalf("SDDL %q has no IU ACE", pipe.SDDL)
	}
	sddls := map[string]string{"per-user": perUser}
	withoutAdmins(t, func(interactive bool) {
		if interactive {
			sddls["shipped"] = pipe.SDDL
		} else {
			t.Logf("the runner's token has no Interactive SID: the shipped DACL is checked through the per-user copy only")
		}
	})
	for label, sddl := range sddls {
		name := startServerWith(t, sddl, &recorder{}, nil, verify)

		// Control: an administrator may add a server instance.
		if h, err := createInstance(name); err != nil {
			t.Errorf("%s: CreateNamedPipe as administrator: %v", label, err)
		} else {
			windows.CloseHandle(h)
		}
		withoutAdmins(t, func(bool) {
			if h, err := createInstance(name); err == nil {
				windows.CloseHandle(h)
				t.Errorf("%s: a standard user created a server instance of the helper pipe", label)
			} else if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Errorf("%s: CreateNamedPipe as a standard user: %v, want access denied", label, err)
			} else {
				t.Logf("%s: CreateNamedPipe as a standard user refused: %v", label, err)
			}

			// Diagnostic only: a GENERIC_WRITE client open.
			p, _ := windows.UTF16PtrFromString(name)
			if h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0); err == nil {
				t.Logf("%s: GENERIC_READ|GENERIC_WRITE client open as a standard user: granted %s", label, grantedAccess(h))
				windows.CloseHandle(h)
			} else {
				t.Logf("%s: GENERIC_READ|GENERIC_WRITE client open as a standard user: %v", label, err)
			}

			c, err := pipe.Dial(name, 5*time.Second)
			if err != nil {
				t.Errorf("%s: Dial without Administrators: %v", label, err)
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			if err := proto.WriteMessage(c, proto.Request{ID: 1, Op: proto.OpHello, Args: json.RawMessage(`{"proto":1}`)}); err != nil {
				t.Errorf("%s: write hello: %v", label, err)
				return
			}
			var r proto.Response
			if err := proto.ReadMessage(c, &r); err != nil || !r.OK {
				t.Errorf("%s: hello = %+v, %v", label, r, err)
			}
		})
	}
}

// createInstance creates another server instance of an existing pipe name
// the way the helper's listener does (pipe.Listener.create, not first).
func createInstance(name string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	return windows.CreateNamedPipe(p, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, nil)
}

var procNtQueryObject = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryObject")

// grantedAccess is the handle's granted access mask
// (NtQueryObject ObjectBasicInformation), for the log.
func grantedAccess(h windows.Handle) string {
	// PUBLIC_OBJECT_BASIC_INFORMATION: Attributes, GrantedAccess, ... (56 bytes).
	var info [64]byte
	var n uint32
	st, _, _ := procNtQueryObject.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&info[0])), 56, uintptr(unsafe.Pointer(&n)))
	if st != 0 {
		return fmt.Sprintf("unknown (NTSTATUS %#x)", st)
	}
	return fmt.Sprintf("%#x", *(*uint32)(unsafe.Pointer(&info[4])))
}

// testBoot is the boot identity of the in-process test servers.
type testBoot struct{}

func (testBoot) BootID() (string, error) { return "systemtest", nil }

// TestRegistryBoot: the boot id is stable within a boot, lives in a
// volatile key (no persistent subkey may be created under it), and is new
// once the key is gone; DeleteBootKey removes the key and its empty parent.
func TestRegistryBoot(t *testing.T) {
	systest.Require(t)
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	parent := `SOFTWARE\Zatvor\HelperTest-` + hex.EncodeToString(b)
	rb := server.RegistryBoot{Key: parent + `\Volatile`}
	t.Cleanup(func() { rb.DeleteBootKey() })

	id1, err := rb.BootID()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id1) {
		t.Fatalf("boot id %q", id1)
	}
	if id2, err := rb.BootID(); err != nil || id2 != id1 {
		t.Fatalf("second BootID = %q, %v; want %q", id2, err, id1)
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, rb.Key, registry.CREATE_SUB_KEY)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := registry.CreateKey(k, "persistent", registry.ALL_ACCESS)
	k.Close()
	if err == nil {
		child.Close()
		t.Fatal("a persistent subkey was created: the boot key is not volatile")
	}
	const errorChildMustBeVolatile = windows.Errno(1021)
	if !errors.Is(err, errorChildMustBeVolatile) {
		t.Fatalf("persistent subkey: %v, want ERROR_CHILD_MUST_BE_VOLATILE", err)
	}

	if err := rb.DeleteBootKey(); err != nil {
		t.Fatal(err)
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, parent, registry.QUERY_VALUE); err == nil {
		k.Close()
		t.Fatal("the empty parent key is still there")
	}
	if err := rb.DeleteBootKey(); err != nil {
		t.Fatalf("deleting a missing key: %v", err)
	}
	id3, err := rb.BootID()
	if err != nil || id3 == id1 {
		t.Fatalf("BootID after delete = %q, %v; want a new id", id3, err)
	}
}
