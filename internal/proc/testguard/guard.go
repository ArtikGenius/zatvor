// Package testguard lets tests act only on processes they spawned.
//
// Spawn starts the helper program testguard/child with a fresh random token
// in env ZATVOR_TEST_TOKEN and a fresh private directory (t.TempDir) in env
// ZATVOR_GUARD_DIR. The child writes the token to <dir>/handshake (temp file
// + rename). Check accepts a ProcID only if all hold:
//
//   - this test process spawned it (in-process registry),
//   - the process is running (not exited, not a zombie),
//   - its OS creation time equals id.Created exactly (guards PID reuse),
//   - its parent is this test process,
//   - the handshake file in the directory Spawn recorded for it holds the
//     token Spawn generated.
//
// It also accepts the grandchild such a child starts with -spawn: a running
// direct child of a child that passes all of the above, younger than it,
// with its own creation time, that wrote the same token to the
// GrandchildDir subdirectory (the child gives it that directory); once
// accepted so, it stays accepted by its PID and creation time after that
// child is gone. And it accepts the helper child a wrapper of this test
// started (StartWrapper).
//
// Any failure, including failure to read OS data, is a refusal. Another
// process's environment is never read; the handshake file is used on every OS.
//
// The child is built with "go build" into the test's temp dir (the go build
// cache makes repeat builds cheap). Re-executing the test binary was rejected:
// a package that forgot to wire a TestMain hook would recursively run its
// whole test suite in the "child".
package testguard

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ProcID is sysapi.ProcID.
type ProcID = sysapi.ProcID

// TokenEnv is the env var that carries the per-child token.
const TokenEnv = "ZATVOR_TEST_TOKEN"

// DirEnv is the env var that names the child's private handshake directory.
const DirEnv = "ZATVOR_GUARD_DIR"

const childPkg = "github.com/ArtikGenius/zatvor/internal/proc/testguard/child"

// handshakeTimeout bounds how long Spawn waits for the child's handshake.
const handshakeTimeout = 30 * time.Second

// osInfo is what the OS reports about a running process.
type osInfo struct {
	ppid    int
	created time.Time
}

type child struct {
	token    string
	dir      string    // private handshake directory
	created  time.Time // its creation time (zero for a wrapper's)
	cmd      *exec.Cmd
	stdin    io.Closer
	done     chan struct{} // closed after cmd.Wait returns
	stderr   *bytes.Buffer // read only after done
	stopOnce sync.Once
}

var (
	mu       sync.Mutex
	registry = map[int]*child{}
)

// handshakeFile is the file in dir where the child writes its token.
// testguard/child builds the same path.
func handshakeFile(dir string) string { return filepath.Join(dir, "handshake") }

// Spawn starts the helper named name (only "child", the program in
// testguard/child, exists) with args, waits for its handshake and returns its
// identity. The child is killed and its handshake file removed in t.Cleanup.
// testguard/child flags: -counter <path> writes an incrementing counter to
// path every 50 ms; -spawn starts a grandchild (see Check) whose counter is
// -grandchild-counter; -dial <host:port> keeps a TCP connection there open;
// -life bounds its life (default 10 minutes); -window opens a visible
// top-level window (Windows) and exits when it gets WM_CLOSE (its -counter
// starts once the window is up), and -window-ignore-close opens one that
// ignores WM_CLOSE.
func Spawn(t *testing.T, name string, args ...string) ProcID {
	t.Helper()
	if name != "child" {
		t.Fatalf("testguard.Spawn: unknown helper %q (only \"child\")", name)
	}
	return SpawnBinary(t, buildChild(t), args...)
}

// SpawnBinary is Spawn with the helper binary ChildBinary built, so that
// several children of one test share one image path (a rule that matches
// the path matches them all, and nothing else).
func SpawnBinary(t *testing.T, bin string, args ...string) ProcID {
	t.Helper()

	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		t.Fatalf("testguard.Spawn: token: %v", err)
	}
	token := hex.EncodeToString(tok)

	dir := t.TempDir() // private, removed after the cleanup below has run

	cmd := exec.Command(bin, args...)
	cmd.Env = append(envWithout(envWithout(os.Environ(), TokenEnv), DirEnv),
		TokenEnv+"="+token, DirEnv+"="+dir)
	stdin, err := cmd.StdinPipe() // child exits on EOF, i.e. when we die
	if err != nil {
		t.Fatalf("testguard.Spawn: %v", err)
	}
	c := &child{token: token, dir: dir, cmd: cmd, stdin: stdin, done: make(chan struct{}), stderr: new(bytes.Buffer)}
	cmd.Stderr = c.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("testguard.Spawn: start: %v", err)
	}
	go func() { _ = cmd.Wait(); close(c.done) }()
	pid := cmd.Process.Pid

	mu.Lock()
	registry[pid] = c
	mu.Unlock()
	t.Cleanup(func() {
		c.stop()
		mu.Lock()
		if registry[pid] == c {
			delete(registry, pid)
		}
		mu.Unlock()
	})

	info, err := procInfo(pid)
	if err != nil {
		t.Fatalf("testguard.Spawn: read own child %d: %v", pid, err)
	}
	mu.Lock()
	c.created = info.created
	mu.Unlock()
	if err := waitHandshake(c); err != nil {
		t.Fatalf("testguard.Spawn: %v", err)
	}
	return ProcID{PID: pid, Created: info.created}
}

// Check returns nil only if id is a running child spawned by this test
// process with Spawn; see the package doc for the exact conditions.
func Check(id ProcID) error {
	if id.PID <= 0 {
		return fmt.Errorf("testguard: refusing pid %d: not a valid pid", id.PID)
	}
	if id.PID == os.Getpid() {
		return fmt.Errorf("testguard: refusing pid %d: it is the test process itself", id.PID)
	}
	mu.Lock()
	c := registry[id.PID]
	mu.Unlock()
	if c == nil {
		mu.Lock()
		g, known := grandkids[id.PID]
		mu.Unlock()
		if known && g.created.Equal(id.Created) {
			return checkKnownGrandchild(id, g)
		}
		if info, err := procInfo(id.PID); err == nil {
			mu.Lock()
			parent := registry[info.ppid]
			mu.Unlock()
			if parent != nil {
				return checkGrandchild(id, info, parent)
			}
		}
		return checkWrapped(id)
	}
	return verify(id, c.token, c.dir)
}

// grandkid is a grandchild Check accepted while its parent was verified:
// its identity (PID and creation time) is then known to be ours, so it
// stays accepted after that parent is gone (a frozen grandchild is closed
// after its parent), as long as it runs with that creation time and its
// handshake holds.
type grandkid struct {
	created    time.Time
	token, dir string
}

var grandkids = map[int]grandkid{}

func checkKnownGrandchild(id ProcID, g grandkid) error {
	info, err := procInfo(id.PID)
	if err != nil {
		return fmt.Errorf("testguard: refusing pid %d: %w", id.PID, err)
	}
	if !info.created.Equal(g.created) {
		return fmt.Errorf("testguard: refusing pid %d: creation time differs (pid reused?)", id.PID)
	}
	return verifyHandshake(g.token, g.dir, id.PID)
}

// GrandchildDir is the subdirectory of a child's handshake directory where
// the grandchild it starts with -spawn writes its own handshake
// (testguard/child uses the same name).
const GrandchildDir = "grandchild"

// checkGrandchild accepts id when it is a running direct child of a child
// this test spawned (that child itself passing every check of Spawn), with
// its creation time, created after that child, and it wrote the child's
// token to the grandchild handshake directory.
func checkGrandchild(id ProcID, info osInfo, parent *child) error {
	if !info.created.Equal(id.Created) {
		return fmt.Errorf("testguard: refusing pid %d: creation time differs (pid reused?)", id.PID)
	}
	mu.Lock()
	pid, created := parent.cmd.Process.Pid, parent.created
	mu.Unlock()
	if created.IsZero() || info.created.Before(created) {
		return fmt.Errorf("testguard: refusing pid %d: not younger than its parent %d", id.PID, pid)
	}
	if err := verify(ProcID{PID: pid, Created: created}, parent.token, parent.dir); err != nil {
		return fmt.Errorf("testguard: refusing pid %d: its parent is not this test's child: %w", id.PID, err)
	}
	dir := filepath.Join(parent.dir, GrandchildDir)
	if err := verifyHandshake(parent.token, dir, id.PID); err != nil {
		return err
	}
	mu.Lock()
	grandkids[id.PID] = grandkid{created: id.Created, token: parent.token, dir: dir}
	mu.Unlock()
	return nil
}

// verify checks id against the OS and the handshake file in dir.
func verify(id ProcID, token, dir string) error {
	info, err := procInfo(id.PID)
	if err != nil {
		return fmt.Errorf("testguard: refusing pid %d: %w", id.PID, err)
	}
	if !info.created.Equal(id.Created) {
		return fmt.Errorf("testguard: refusing pid %d: creation time %s differs from expected %s (pid reused?)",
			id.PID, info.created.Format(time.RFC3339Nano), id.Created.Format(time.RFC3339Nano))
	}
	if self := os.Getpid(); info.ppid != self {
		return fmt.Errorf("testguard: refusing pid %d: parent is %d, not this test process %d", id.PID, info.ppid, self)
	}
	return verifyHandshake(token, dir, id.PID)
}

// verifyHandshake checks the token the child wrote in dir.
func verifyHandshake(token, dir string, pid int) error {
	b, err := os.ReadFile(handshakeFile(dir))
	if err != nil {
		return fmt.Errorf("testguard: refusing pid %d: handshake: %w", pid, err)
	}
	got := strings.TrimSpace(string(b))
	if token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
		return fmt.Errorf("testguard: refusing pid %d: handshake token does not match", pid)
	}
	return nil
}

// stop kills the child of id and waits for it to exit. The registry entry
// stays until cleanup, so a later Check exercises the OS checks.
func stop(t *testing.T, id ProcID) {
	t.Helper()
	mu.Lock()
	c := registry[id.PID]
	mu.Unlock()
	if c == nil {
		t.Fatalf("testguard: stop: pid %d not spawned here", id.PID)
	}
	c.stop()
}

func (c *child) stop() {
	c.stopOnce.Do(func() {
		_ = c.stdin.Close()
		_ = c.cmd.Process.Kill()
		<-c.done
	})
}

func waitHandshake(c *child) error {
	pid := c.cmd.Process.Pid
	deadline := time.After(handshakeTimeout)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if b, err := os.ReadFile(handshakeFile(c.dir)); err == nil && strings.TrimSpace(string(b)) == c.token {
			return nil
		}
		select {
		case <-c.done:
			return fmt.Errorf("child %d exited before handshake: %s", pid, strings.TrimSpace(c.stderr.String()))
		case <-deadline:
			return fmt.Errorf("child %d: no handshake in %s", pid, handshakeTimeout)
		case <-tick.C:
		}
	}
}

func buildChild(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("testguard: go tool not found: %v", err)
	}
	out := filepath.Join(t.TempDir(), "zatvor-guard-child")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goBin, "build", "-o", out, childPkg)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("testguard: build child: %v\n%s", err, b)
	}
	return out
}

func envWithout(env []string, key string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, key+"=") {
			out = append(out, kv)
		}
	}
	return out
}

var errExited = errors.New("process has exited")
