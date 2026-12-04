package testguard

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
)

// ChildBinary builds the helper program of Spawn and returns its path, for
// a test that lets another program of its own (a "wrapper", for example
// "zatvor run") start the helper.
func ChildBinary(t *testing.T) string {
	t.Helper()
	return buildChild(t)
}

// Wrapper is a program this test started (for example "zatvor run -- <the
// helper>") that in turn starts the helper child as ITS child. Check accepts
// the wrapper's direct child that wrote the handshake, so a test can let a
// daemon act on a process the wrapper started, and on nothing else.
type Wrapper struct {
	// ID is the wrapper process.
	ID ProcID

	c      *child
	done   chan struct{}
	stdout *bytes.Buffer
	err    error
}

var (
	wrapMu   sync.Mutex
	wrappers = map[int]*Wrapper{}
)

// StartWrapper starts exe with args as a child of this test. The token and
// the handshake directory are in its environment, which it passes on to the
// helper child it starts; WaitChild waits for that child's handshake. The
// wrapper is killed in t.Cleanup.
func StartWrapper(t *testing.T, exe string, args ...string) *Wrapper {
	t.Helper()
	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		t.Fatalf("testguard.StartWrapper: token: %v", err)
	}
	token := hex.EncodeToString(tok)
	dir := t.TempDir()
	cmd := exec.Command(exe, args...)
	cmd.Env = append(envWithout(envWithout(os.Environ(), TokenEnv), DirEnv), TokenEnv+"="+token, DirEnv+"="+dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("testguard.StartWrapper: %v", err)
	}
	out := new(bytes.Buffer)
	c := &child{token: token, dir: dir, cmd: cmd, stdin: stdin, done: make(chan struct{}), stderr: new(bytes.Buffer)}
	cmd.Stdout, cmd.Stderr = &lockedBuf{b: out}, &lockedBuf{b: c.stderr}
	if err := cmd.Start(); err != nil {
		t.Fatalf("testguard.StartWrapper: start: %v", err)
	}
	w := &Wrapper{c: c, done: make(chan struct{}), stdout: out}
	pid := cmd.Process.Pid
	go func() { w.err = cmd.Wait(); close(c.done); close(w.done) }()
	info, err := procInfo(pid)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("testguard.StartWrapper: read own child %d: %v", pid, err)
	}
	w.ID = ProcID{PID: pid, Created: info.created}
	wrapMu.Lock()
	wrappers[pid] = w
	wrapMu.Unlock()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		<-w.done
		wrapMu.Lock()
		delete(wrappers, pid)
		wrapMu.Unlock()
	})
	return w
}

// WaitChild waits until the helper child wrote its handshake.
func (w *Wrapper) WaitChild(t *testing.T) {
	t.Helper()
	if err := waitHandshake(w.c); err != nil {
		t.Fatalf("testguard: %v", err)
	}
}

// Done is closed when the wrapper has exited.
func (w *Wrapper) Done() <-chan struct{} { return w.done }

// ExitCode is the wrapper's exit code after Done is closed.
func (w *Wrapper) ExitCode() int {
	var ee *exec.ExitError
	switch {
	case w.err == nil:
		return 0
	case errors.As(w.err, &ee):
		return ee.ExitCode()
	}
	return -1
}

// Stderr is what the wrapper wrote to its standard error (read after Done).
func (w *Wrapper) Stderr() string { return w.c.stderr.String() }

// checkWrapped accepts id when it is a running direct child of a wrapper of
// this test, with its creation time, and its handshake token matches the one
// the wrapper's environment carried.
func checkWrapped(id ProcID) error {
	info, err := procInfo(id.PID)
	if err != nil {
		return fmt.Errorf("testguard: refusing pid %d: %w", id.PID, err)
	}
	wrapMu.Lock()
	w := wrappers[info.ppid]
	wrapMu.Unlock()
	if w == nil {
		return fmt.Errorf("testguard: refusing pid %d: not spawned by this test process", id.PID)
	}
	if !info.created.Equal(id.Created) {
		return fmt.Errorf("testguard: refusing pid %d: creation time differs (pid reused?)", id.PID)
	}
	wi, err := procInfo(w.ID.PID)
	if err != nil || !wi.created.Equal(w.ID.Created) || wi.ppid != os.Getpid() {
		return fmt.Errorf("testguard: refusing pid %d: its wrapper is not this test's running child", id.PID)
	}
	return verifyHandshake(w.c.token, w.c.dir, id.PID)
}

type lockedBuf struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
