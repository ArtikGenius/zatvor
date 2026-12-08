//go:build systemtest && windows

package server_test

import (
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
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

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
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 3
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		fmt.Printf("dial=%v\n", err)
		return 3
	}
	f := os.NewFile(uintptr(h), name)
	defer f.Close()
	call := func(label string, id uint64, op string, args any) bool {
		b, _ := json.Marshal(args)
		if err := proto.WriteMessage(f, proto.Request{ID: id, Op: op, Args: b}); err != nil {
			fmt.Printf("%s=write:%v\n", label, err)
			return false
		}
		var r proto.Response
		if err := proto.ReadMessage(f, &r); err != nil {
			fmt.Printf("%s=read:%v\n", label, err)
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
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := `\\.\pipe\zatvor-helper-test-` + hex.EncodeToString(b)
	rec := &recorder{}
	check := server.CallerCheck{Dir: trustDir}
	srv := server.New(server.Deps{
		Verify: func(c server.Conn) (server.Client, error) {
			cl, err := check.Verify(c)
			if err != nil {
				t.Logf("verify refused: %v", err)
				return cl, err
			}
			rec.mu.Lock()
			rec.clients = append(rec.clients, cl)
			rec.mu.Unlock()
			return cl, nil
		},
		Apply: func(rs []rules.Rule) error {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.applied = append(rec.applied, rs)
			return nil
		},
		Reset:    func([]int) error { return nil },
		Proc:     server.WinProcOps{},
		State:    server.FileStore{Path: filepath.Join(t.TempDir(), "state.json")},
		Sessions: server.LogonSessions,
		Clock:    server.BootClock{},
		Version:  "systemtest",
		Logf:     t.Logf,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	ln, err := pipe.Listen(name, pipe.SDDL)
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
	return name, rec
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
