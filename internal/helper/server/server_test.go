package server

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/helper/proto"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// fakes records every dependency call.
type fakes struct {
	mu        sync.Mutex
	verifyErr error
	clients   map[string]Client // Verify answers by conn name
	applyErr  error
	applied   [][]rules.Rule
	resetErr  error
	resets    [][]int
	unreset   []int // what Reset reports as not reset
	sessions  map[string]bool
	boot      string
	bootErr   error
	proc      *fakeProc
	verified  int
}

type fakeProc struct {
	mu    sync.Mutex
	calls []string
	owner map[int]string // pid -> SID
	err   error
}

func (p *fakeProc) do(op string, c Client, id sysapi.ProcID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, fmt.Sprintf("%s %d %s", op, id.PID, c.Owner))
	return p.err
}
func (p *fakeProc) Suspend(c Client, id sysapi.ProcID) error   { return p.do("suspend", c, id) }
func (p *fakeProc) Resume(c Client, id sysapi.ProcID) error    { return p.do("resume", c, id) }
func (p *fakeProc) Terminate(c Client, id sysapi.ProcID) error { return p.do("terminate", c, id) }
func (p *fakeProc) Owned(c Client, pid int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	sid, ok := p.owner[pid]
	if !ok {
		return fmt.Errorf("pid %d: %w", pid, sysapi.ErrGone)
	}
	if sid != c.SID {
		return fmt.Errorf("pid %d: %w", pid, ErrNotOwned)
	}
	return nil
}

type namedConn struct {
	net.Conn
	name string
}

var (
	userA = Client{Owner: "S-1-5-21-1-1001:000000000000aaaa", SID: "S-1-5-21-1-1001", Session: 1, Full: true}
	userB = Client{Owner: "S-1-5-21-1-1002:000000000000bbbb", SID: "S-1-5-21-1-1002", Session: 2, Full: true}
	cliA  = Client{Owner: userA.Owner, SID: userA.SID, Session: 1, Full: false}
)

type bootClock struct {
	id  string
	err error
}

func (b bootClock) BootID() (string, error) { return b.id, b.err }

func newFakes(t *testing.T) (*fakes, string) {
	t.Helper()
	f := &fakes{
		clients:  map[string]Client{"A": userA, "B": userB, "cliA": cliA},
		sessions: map[string]bool{"000000000000aaaa": true, "000000000000bbbb": true},
		boot:     "6f1c0ffee0ddba11",
		proc:     &fakeProc{owner: map[int]string{100: userA.SID, 200: userB.SID}},
	}
	return f, filepath.Join(t.TempDir(), "state.json")
}

func (f *fakes) deps(statePath string) Deps {
	return Deps{
		Verify: func(c Conn) (Client, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.verified++
			if f.verifyErr != nil {
				return Client{}, f.verifyErr
			}
			return f.clients[c.(*namedConn).name], nil
		},
		Apply: func(rs []rules.Rule) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.applyErr != nil {
				return f.applyErr
			}
			f.applied = append(f.applied, append([]rules.Rule(nil), rs...))
			return nil
		},
		Reset: func(pids []int) ([]int, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.resets = append(f.resets, append([]int(nil), pids...))
			return append([]int(nil), f.unreset...), f.resetErr
		},
		Proc:     f.proc,
		OwnDir:   testOwnDir,
		State:    FileStore{Path: statePath},
		Sessions: func() map[string]bool { f.mu.Lock(); defer f.mu.Unlock(); return f.sessions },
		Clock:    bootClock{f.boot, f.bootErr},
		Version:  "1.2.3",
	}
}

func (f *fakes) lastApplied(t *testing.T) []rules.Rule {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.applied) == 0 {
		t.Fatal("Apply never called")
	}
	return f.applied[len(f.applied)-1]
}

func (f *fakes) applyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applied)
}

// client is the test side of one connection.
type client struct {
	t    *testing.T
	c    net.Conn
	next uint64
	done chan struct{}
}

func dial(t *testing.T, s *Server, name string) *client {
	t.Helper()
	cs, ss := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); s.Serve(&namedConn{Conn: ss, name: name}) }()
	cl := &client{t: t, c: cs, done: done}
	t.Cleanup(func() { cs.Close(); <-done })
	_ = cs.SetDeadline(time.Now().Add(10 * time.Second))
	return cl
}

func (c *client) call(op string, args any) proto.Response {
	c.t.Helper()
	c.next++
	req := proto.Request{ID: c.next, Op: op}
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			c.t.Fatal(err)
		}
		req.Args = b
	}
	if err := proto.WriteMessage(c.c, req); err != nil {
		c.t.Fatalf("%s: write: %v", op, err)
	}
	var resp proto.Response
	if err := proto.ReadMessage(c.c, &resp); err != nil {
		c.t.Fatalf("%s: read: %v", op, err)
	}
	if resp.ID != req.ID {
		c.t.Fatalf("%s: response id %d, want %d", op, resp.ID, req.ID)
	}
	return resp
}

func (c *client) hello() {
	c.t.Helper()
	if r := c.call(proto.OpHello, proto.HelloArgs{Proto: proto.Version}); !r.OK {
		c.t.Fatalf("hello: %+v", r.Error)
	}
}

func wantCode(t *testing.T, r proto.Response, code string) {
	t.Helper()
	if r.OK || r.Error == nil || r.Error.Code != code {
		t.Fatalf("response %+v (error %+v), want error %q", r, r.Error, code)
	}
}

func wantOK(t *testing.T, r proto.Response) {
	t.Helper()
	if !r.OK {
		t.Fatalf("response error %+v", r.Error)
	}
}

func start(t *testing.T, f *fakes, statePath string) *Server {
	t.Helper()
	s := New(f.deps(statePath))
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return s
}

func cut(group string, paths ...string) rules.GroupBlock {
	return rules.GroupBlock{Group: group, Paths: paths, Level: rules.LevelCut, DenyLoopbackPorts: []uint16{10808}}
}

func status(t *testing.T, c *client) proto.StatusResult {
	t.Helper()
	r := c.call(proto.OpStatus, nil)
	wantOK(t, r)
	var st proto.StatusResult
	if err := json.Unmarshal(r.Result, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRefusesUnverified(t *testing.T) {
	f, sp := newFakes(t)
	s := New(f.deps(sp))
	f.verifyErr = errors.New("image is not zatvord.exe")
	c := dial(t, s, "A")
	wantCode(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}), proto.Forbidden)
	// The connection is closed after the refusal.
	if _, err := proto.ReadFrame(c.c); err == nil {
		t.Fatal("connection still open after forbidden")
	}
	if f.applyCount() != 0 || len(f.resets) != 0 || len(f.proc.calls) != 0 {
		t.Fatalf("deps called: apply %d reset %d proc %v", f.applyCount(), len(f.resets), f.proc.calls)
	}
	if _, err := os.Stat(sp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written: %v", err)
	}
}

func TestCLIOnlyHelloStatus(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	n := f.applyCount()
	c := dial(t, s, "cliA")
	c.hello()
	status(t, c)
	wantCode(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}), proto.Forbidden)
	wantCode(t, c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{100}}), proto.Forbidden)
	wantCode(t, c.call(proto.OpProcSuspend, sysapi.ProcID{PID: 100, Created: time.Now()}), proto.Forbidden)
	if f.applyCount() != n || len(f.resets) != 0 || len(f.proc.calls) != 0 {
		t.Fatal("CLI changed something")
	}
}

// D-a: a CLI connection (hello and status only) is closed after
// CLITimeout in all, so it cannot hold a slot; zatvord's is not.
func TestCLIConnectionDeadline(t *testing.T) {
	f, sp := newFakes(t)
	d := f.deps(sp)
	d.CLITimeout = 200 * time.Millisecond
	s := New(d)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	cli := dial(t, s, "cliA")
	full := dial(t, s, "A")
	cli.hello()
	full.hello()
	status(t, cli)
	expectClosed(t, cli, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	status(t, full) // still served
	waitCounts(t, s, 1, 0)
}

func rulePaths(rs []rules.Rule) map[string]bool {
	m := map[string]bool{}
	for _, r := range rs {
		m[r.Path] = true
	}
	return m
}

func TestOwnersIsolated(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	a, b := dial(t, s, "A"), dial(t, s, "B")
	a.hello()
	b.hello()
	wantOK(t, a.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}))
	wantOK(t, b.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\b.exe`)}}))

	want := append(rules.Compile(userA.Owner, userA.SID, []rules.GroupBlock{cut("g", `C:\a.exe`)}),
		rules.Compile(userB.Owner, userB.SID, []rules.GroupBlock{cut("g", `C:\b.exe`)})...)
	if got := f.lastApplied(t); !sameRules(got, want) {
		t.Fatalf("Apply got %d rules, want the union %d", len(got), len(want))
	}
	// A replaces its set with nothing: B's rules stay.
	wantOK(t, a.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: nil}))
	if p := rulePaths(f.lastApplied(t)); p[`C:\a.exe`] || !p[`C:\b.exe`] {
		t.Fatalf("after A cleared: paths %v", p)
	}
	// Status shows only own blocks, and the owner count.
	stA, stB := status(t, a), status(t, b)
	if len(stA.Blocks) != 0 || stA.Owners != 1 || stA.WFP != proto.WFPOK || stA.Version != "1.2.3" {
		t.Fatalf("A status %+v", stA)
	}
	if len(stB.Blocks) != 1 || stB.Blocks[0].Paths[0] != `C:\b.exe` {
		t.Fatalf("B status %+v", stB)
	}
}

func sameRules(a, b []rules.Rule) bool {
	ka, kb := map[string]rules.Rule{}, map[string]rules.Rule{}
	for _, r := range a {
		ka[r.Key] = r
	}
	for _, r := range b {
		kb[r.Key] = r
	}
	return len(a) == len(b) && reflect.DeepEqual(ka, kb)
}

func TestBadRequestBeforeApply(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	n := f.applyCount()
	c := dial(t, s, "A")
	c.hello()
	for _, bad := range []rules.GroupBlock{
		{Group: "g", Paths: []string{`relative\a.exe`}, Level: rules.LevelCut},
		{Group: "g", Paths: []string{`C:\a\..\b.exe`}, Level: rules.LevelCut},
		{Group: "g", Paths: []string{`C:\a.exe`}, Level: "everything"},
		{Group: "", Paths: []string{`C:\a.exe`}, Level: rules.LevelCut},
	} {
		wantCode(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{bad}}), proto.BadRequest)
	}
	// Malformed and unknown-field args, unknown ops.
	wantCode(t, c.call(proto.OpBlocksSet, map[string]any{"blocks": "x"}), proto.BadRequest)
	wantCode(t, c.call(proto.OpBlocksSet, map[string]any{"blocks": nil, "cmd": "calc.exe"}), proto.BadRequest)
	wantCode(t, c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{0}}), proto.BadRequest)
	wantCode(t, c.call(proto.OpProcTerminate, sysapi.ProcID{PID: 100}), proto.BadRequest)
	wantCode(t, c.call("exec", nil), proto.NotFound)
	if f.applyCount() != n || len(f.resets) != 0 || len(f.proc.calls) != 0 {
		t.Fatal("a bad request reached a dependency")
	}
}

// testOwnDir is the trusted install directory of the fake helper.
const testOwnDir = `C:\Program Files\Zatvor`

// TestOwnDirPathsRefused: a block naming anything in the helper's own
// install directory is refused before Apply; other paths pass.
func TestOwnDirPathsRefused(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	n := f.applyCount()
	c := dial(t, s, "A")
	c.hello()
	for _, p := range []string{`C:\Program Files\Zatvor\zatvord.exe`, `c:\program files\zatvor\xray\xray.exe`, `\\?\C:\Program Files\Zatvor\zatvor-helper.exe`} {
		wantCode(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`, p)}}), proto.BadRequest)
	}
	if f.applyCount() != n {
		t.Fatal("a path in our install dir reached Apply")
	}
	wantOK(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\Program Files\Zatvor2\a.exe`)}}))
}

func TestHelloRequiredFirst(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	wantCode(t, c.call(proto.OpStatus, nil), proto.BadRequest)
}

func TestProtoMismatch(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	r := c.call(proto.OpHello, proto.HelloArgs{Proto: proto.Version + 1})
	wantCode(t, r, proto.UnsupportedVersion)
	if _, err := proto.ReadFrame(c.c); err == nil {
		t.Fatal("connection open after a version mismatch")
	}
	c2 := dial(t, s, "A")
	r = c2.call(proto.OpHello, proto.HelloArgs{Proto: proto.Version})
	wantOK(t, r)
	var h proto.HelloResult
	if err := json.Unmarshal(r.Result, &h); err != nil || h.Proto != proto.Version || h.Version != "1.2.3" {
		t.Fatalf("hello result %s %v", r.Result, err)
	}
}

func TestOversizeMessageClosed(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], proto.MaxMessage+1)
	if _, err := c.c.Write(hdr[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := proto.ReadFrame(c.c); err == nil {
		t.Fatal("got a response to an oversize message")
	}
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
	// Oversize as the very first message: closed before Verify.
	f.mu.Lock()
	before := f.verified
	f.mu.Unlock()
	c2 := dial(t, s, "A")
	if _, err := c2.c.Write(hdr[:]); err != nil {
		t.Fatal(err)
	}
	<-c2.done
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.verified != before {
		t.Fatal("Verify called for an oversize first message")
	}
}

func readState(t *testing.T, p string) State {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStateWritten(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	wantOK(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}))
	st := readState(t, sp)
	o, ok := st.Owners[userA.Owner]
	if st.Boot != f.boot || !ok || o.SID != userA.SID || o.Session != 1 || len(o.Blocks) != 1 {
		t.Fatalf("state %+v", st)
	}
}

func writeState(t *testing.T, p string, st State) {
	t.Helper()
	if err := (FileStore{Path: p}).Save(st); err != nil {
		t.Fatal(err)
	}
}

func TestStateReplayOnStart(t *testing.T) {
	f, sp := newFakes(t)
	writeState(t, sp, State{Boot: f.boot, Owners: map[string]OwnerState{
		userA.Owner: {SID: userA.SID, Session: 1, Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}},
		userB.Owner: {SID: userB.SID, Session: 2, Blocks: []rules.GroupBlock{cut("g", `C:\b.exe`)}},
		// Logon session gone: dropped.
		"S-1-5-21-1-1003:000000000000cccc": {SID: "S-1-5-21-1-1003", Session: 3, Blocks: []rules.GroupBlock{cut("g", `C:\c.exe`)}},
		// Invalid blocks (hand-edited file): dropped.
		"S-1-5-21-1-1004:000000000000aaaa": {SID: "S-1-5-21-1-1004", Session: 1, Blocks: []rules.GroupBlock{{Group: "g", Paths: []string{"rel.exe"}, Level: rules.LevelCut}}},
	}})
	start(t, f, sp)
	p := rulePaths(f.lastApplied(t))
	if !p[`C:\a.exe`] || !p[`C:\b.exe`] || p[`C:\c.exe`] || p["rel.exe"] || len(p) != 2 {
		t.Fatalf("replayed paths %v", p)
	}
	st := readState(t, sp)
	if len(st.Owners) != 2 {
		t.Fatalf("state after start has %d owners", len(st.Owners))
	}
}

// TestBootUnknownKeepsState: if this boot cannot be identified, the stored
// owners are kept (fail-closed) and the stored boot id is not replaced.
func TestBootUnknownKeepsState(t *testing.T) {
	f, sp := newFakes(t)
	writeState(t, sp, State{Boot: "0123456789abcdef", Owners: map[string]OwnerState{
		userA.Owner: {SID: userA.SID, Session: 1, Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}},
	}})
	f.boot, f.bootErr = "", errors.New("registry: access denied")
	start(t, f, sp)
	if p := rulePaths(f.lastApplied(t)); !p[`C:\a.exe`] {
		t.Fatalf("state dropped although the boot is unknown: %v", p)
	}
	if st := readState(t, sp); st.Boot != "0123456789abcdef" {
		t.Fatalf("stored boot replaced with %q", st.Boot)
	}
}

func TestStateDroppedOnNewBoot(t *testing.T) {
	f, sp := newFakes(t)
	writeState(t, sp, State{Boot: "previous-boot-id", Owners: map[string]OwnerState{
		userA.Owner: {SID: userA.SID, Session: 1, Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}},
	}})
	start(t, f, sp)
	if got := f.lastApplied(t); len(got) != 0 {
		t.Fatalf("applied %d rules from a previous boot", len(got))
	}
	st := readState(t, sp)
	if st.Boot != f.boot || len(st.Owners) != 0 {
		t.Fatalf("state %+v", st)
	}
}

func TestStateCorruptStartsEmpty(t *testing.T) {
	f, sp := newFakes(t)
	if err := os.WriteFile(sp, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	start(t, f, sp)
	if got := f.lastApplied(t); len(got) != 0 {
		t.Fatalf("applied %d rules", len(got))
	}
}

func (f *fakes) endLogon(logon string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := map[string]bool{}
	for k, v := range f.sessions {
		if k != logon {
			next[k] = v
		}
	}
	f.sessions = next
}

func setAB(t *testing.T, s *Server) (a, b *client) {
	t.Helper()
	a, b = dial(t, s, "A"), dial(t, s, "B")
	a.hello()
	b.hello()
	wantOK(t, a.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}))
	wantOK(t, b.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\b.exe`)}}))
	return a, b
}

// TestLogoffDropsOwner: a logoff prunes owners whose logon session is gone,
// whatever session id the notification named.
func TestLogoffDropsOwner(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	setAB(t, s)
	f.endLogon(logonOf(userA.Owner))
	if err := s.PruneLogons(); err != nil {
		t.Fatal(err)
	}
	if p := rulePaths(f.lastApplied(t)); p[`C:\a.exe`] || !p[`C:\b.exe`] {
		t.Fatalf("after A's logoff: %v", p)
	}
	st := readState(t, sp)
	if _, ok := st.Owners[userA.Owner]; ok || len(st.Owners) != 1 {
		t.Fatalf("state %+v", st)
	}
}

// TestLogoffKeepsLiveOwners: a logoff notification (with any id, even a
// bogus one) drops nothing whose logon is still live, and an unknown list
// of logons drops nothing.
func TestLogoffKeepsLiveOwners(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	setAB(t, s)
	n := f.applyCount()
	if err := s.PruneLogons(); err != nil || f.applyCount() != n {
		t.Fatalf("prune with every logon live: err %v, applies %d -> %d", err, n, f.applyCount())
	}
	f.mu.Lock()
	f.sessions = nil
	f.mu.Unlock()
	if err := s.PruneLogons(); err != nil || f.applyCount() != n {
		t.Fatalf("prune with unknown logons: err %v, applies %d -> %d", err, n, f.applyCount())
	}
	if st := readState(t, sp); len(st.Owners) != 2 {
		t.Fatalf("state %+v", st)
	}
}

// TestSetAfterLogoffRefused: blocks.set from a client whose logon is gone
// (a request racing the logoff) is refused and adds nothing.
func TestSetAfterLogoffRefused(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	a := dial(t, s, "A")
	a.hello()
	f.endLogon(logonOf(userA.Owner))
	n := f.applyCount()
	wantCode(t, a.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}), proto.Forbidden)
	if f.applyCount() != n {
		t.Fatal("Apply called for a dead logon")
	}
	if st := readState(t, sp); len(st.Owners) != 0 {
		t.Fatalf("state %+v", st)
	}
}

// TestCommitDropsDeadOwners: any change also drops owners whose logon is
// gone, so a missed logoff notification does not keep their blocks.
func TestCommitDropsDeadOwners(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	_, b := setAB(t, s)
	f.endLogon(logonOf(userA.Owner))
	wantOK(t, b.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\b2.exe`)}}))
	if p := rulePaths(f.lastApplied(t)); p[`C:\a.exe`] || !p[`C:\b2.exe`] {
		t.Fatalf("after B's set: %v", p)
	}
	if st := readState(t, sp); len(st.Owners) != 1 {
		t.Fatalf("state %+v", st)
	}
	if st := status(t, b); st.Owners != 1 {
		t.Fatalf("status owners %d", st.Owners)
	}
}

func TestApplyFailureKeepsOldState(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	wantOK(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}))
	before, err := os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.applyErr = errors.New("FwpmTransactionCommit0: boom")
	f.mu.Unlock()
	wantCode(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\other.exe`)}}), proto.Internal)
	after, _ := os.ReadFile(sp)
	if string(after) != string(before) {
		t.Fatalf("state changed after a failed apply:\n%s\n%s", before, after)
	}
	st := status(t, c)
	if st.WFP != proto.WFPError || len(st.Blocks) != 1 || st.Blocks[0].Paths[0] != `C:\a.exe` {
		t.Fatalf("status after failed apply %+v", st)
	}
	f.mu.Lock()
	f.applyErr = nil
	f.mu.Unlock()
	wantOK(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\other.exe`)}}))
	if st := status(t, c); st.WFP != proto.WFPOK {
		t.Fatalf("wfp after a good apply %q", st.WFP)
	}
}

func TestConnsResetOwnOnly(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	// 300 is gone: skipped. 200 is B's: the whole request is refused.
	wantCode(t, c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{100, 200}}), proto.Forbidden)
	if len(f.resets) != 0 {
		t.Fatalf("reset called: %v", f.resets)
	}
	wantOK(t, c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{100, 300}}))
	if !reflect.DeepEqual(f.resets, [][]int{{100}}) {
		t.Fatalf("resets %v", f.resets)
	}
	f.resetErr = errors.New("SetTcpEntry failed")
	wantCode(t, c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{100}}), proto.Internal)
}

// TestConnsResetReportsUnreset: the pids whose connections could not all
// be reset (IPv6) come back in the result, limited to the pids reset.
func TestConnsResetReportsUnreset(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	r := c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{100}})
	wantOK(t, r)
	var res proto.ConnsResetResult
	if err := json.Unmarshal(r.Result, &res); err != nil || len(res.Unreset) != 0 {
		t.Fatalf("all reset: %s (%v)", r.Result, err)
	}
	f.mu.Lock()
	f.unreset = []int{100, 999} // 999 was never asked for
	f.mu.Unlock()
	r = c.call(proto.OpConnsReset, proto.ConnsResetArgs{PIDs: []int{100, 300}})
	wantOK(t, r)
	if err := json.Unmarshal(r.Result, &res); err != nil || !reflect.DeepEqual(res.Unreset, []int{100}) {
		t.Fatalf("result %s (%v), want unreset [100]", r.Result, err)
	}
}

func TestProcOpsErrorCodes(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	id := sysapi.ProcID{PID: 100, Created: time.Unix(1765000000, 5)}
	wantOK(t, c.call(proto.OpProcSuspend, id))
	wantOK(t, c.call(proto.OpProcResume, id))
	wantOK(t, c.call(proto.OpProcTerminate, id))
	for err, code := range map[error]string{
		fmt.Errorf("x: %w", ErrNotOwned):            proto.Forbidden,
		fmt.Errorf("x: %w", sysapi.ErrAccessDenied): proto.AccessDenied,
		fmt.Errorf("x: %w", sysapi.ErrGone):         proto.Gone,
		errors.New("other"):                         proto.Internal,
	} {
		f.proc.err = err
		wantCode(t, c.call(proto.OpProcSuspend, id), code)
	}
	want := []string{"suspend 100 " + userA.Owner, "resume 100 " + userA.Owner, "terminate 100 " + userA.Owner}
	if !reflect.DeepEqual(f.proc.calls[:3], want) {
		t.Fatalf("calls %v", f.proc.calls)
	}
}

func TestBadJSONKeepsConnection(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	if err := proto.WriteFrame(c.c, []byte("{nope")); err != nil {
		t.Fatal(err)
	}
	var r proto.Response
	if err := proto.ReadMessage(c.c, &r); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r, proto.BadRequest)
	status(t, c)
}

func TestPanicInDepClosesOnlyThatConnection(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	f.proc.err = nil
	c := dial(t, s, "A")
	c.hello()
	s.deps.Reset = func([]int) ([]int, error) { panic("boom") }
	if err := proto.WriteMessage(c.c, proto.Request{ID: 9, Op: proto.OpConnsReset, Args: json.RawMessage(`{"pids":[100]}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := proto.ReadFrame(c.c); err != io.EOF && err == nil {
		t.Fatal("expected the connection to close")
	}
	<-c.done
}

// expectClosed waits until the server side of c is closed.
func expectClosed(t *testing.T, c *client, within time.Duration) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(within):
		t.Fatal("Serve still running")
	}
	_ = c.c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := proto.ReadFrame(c.c); err == nil {
		t.Fatal("got a frame from a closed connection")
	}
}

func (f *fakes) verifiedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verified
}

func TestAdmitRefusedBeforeRead(t *testing.T) {
	f, sp := newFakes(t)
	d := f.deps(sp)
	admitted := 0
	d.Admit = func(Conn) error { admitted++; return errors.New("image is not zatvord.exe") }
	s := New(d)
	c := dial(t, s, "A")
	// Nothing is written: Serve must refuse without waiting for a frame.
	var r proto.Response
	if err := proto.ReadMessage(c.c, &r); err != nil {
		t.Fatalf("no refusal: %v", err)
	}
	if r.ID != 0 {
		t.Fatalf("refusal id %d", r.ID)
	}
	wantCode(t, r, proto.Forbidden)
	expectClosed(t, c, 2*time.Second)
	if admitted != 1 || f.verifiedCount() != 0 {
		t.Fatalf("admit %d, verify %d", admitted, f.verifiedCount())
	}
}

func (s *Server) connCounts() (all, unverified int) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	return s.conns, s.unverified
}

func waitCounts(t *testing.T, s *Server, all, unverified int) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if a, u := s.connCounts(); a == all && u == unverified {
			return
		}
	}
	a, u := s.connCounts()
	t.Fatalf("connections %d/%d unverified, want %d/%d", a, u, all, unverified)
}

func TestUnverifiedConnectionsCapped(t *testing.T) {
	f, sp := newFakes(t)
	d := f.deps(sp)
	d.FirstFrameTimeout = time.Minute
	s := New(d)
	var idle []*client
	for i := 0; i < MaxUnverified; i++ {
		idle = append(idle, dial(t, s, "A"))
	}
	waitCounts(t, s, MaxUnverified, MaxUnverified)
	extra := dial(t, s, "A")
	expectClosed(t, extra, 2*time.Second)
	// One idle client verifies: a new connection is served again.
	idle[0].hello()
	waitCounts(t, s, MaxUnverified, MaxUnverified-1)
	ok := dial(t, s, "A")
	ok.hello()
}

func TestConnectionsCapped(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	var cs []*client
	for i := 0; i < MaxConns; i++ {
		c := dial(t, s, "A")
		c.hello()
		cs = append(cs, c)
	}
	waitCounts(t, s, MaxConns, 0)
	extra := dial(t, s, "A")
	expectClosed(t, extra, 2*time.Second)
	cs[0].c.Close()
	<-cs[0].done
	waitCounts(t, s, MaxConns-1, 0)
	dial(t, s, "A").hello()
}

func TestFirstFrameDeadline(t *testing.T) {
	f, sp := newFakes(t)
	d := f.deps(sp)
	d.FirstFrameTimeout = 100 * time.Millisecond
	s := New(d)
	// Silent client.
	expectClosed(t, dial(t, s, "A"), 3*time.Second)
	// Slow client: a header and one byte of a 100-byte body.
	slow := dial(t, s, "A")
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], 100)
	if _, err := slow.c.Write(append(hdr[:], '{')); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, slow, 3*time.Second)
	if f.verifiedCount() != 0 {
		t.Fatal("Verify called for a client that never sent a whole frame")
	}
	waitCounts(t, s, 0, 0)
	// A verified client is not bound by the first-frame deadline.
	c := dial(t, s, "A")
	c.hello()
	time.Sleep(300 * time.Millisecond)
	status(t, c)
}

func TestFirstMessageLimit(t *testing.T) {
	f, sp := newFakes(t)
	s := start(t, f, sp)
	c := dial(t, s, "A")
	big := make([]byte, proto.MaxFirstMessage+1)
	for i := range big {
		big[i] = ' '
	}
	go proto.WriteFrame(c.c, big) // the server stops reading after the header
	expectClosed(t, c, 3*time.Second)
	if f.verifiedCount() != 0 {
		t.Fatal("Verify called for an oversize first message")
	}
}

// With the logon list unknown, a failed Apply still leaves the state as it
// was (the next state is always a copy).
func TestApplyFailureKeepsOldStateUnknownLogons(t *testing.T) {
	f, sp := newFakes(t)
	f.sessions = nil
	s := start(t, f, sp)
	c := dial(t, s, "A")
	c.hello()
	wantOK(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: []rules.GroupBlock{cut("g", `C:\a.exe`)}}))
	f.mu.Lock()
	f.applyErr = errors.New("boom")
	f.mu.Unlock()
	wantCode(t, c.call(proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: nil}), proto.Internal)
	if st := status(t, c); len(st.Blocks) != 1 {
		t.Fatalf("in-memory state changed by a failed apply: %+v", st)
	}
}
