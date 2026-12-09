package client

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/helper/proto"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// fakeServer serves connections handed out by Dial over net.Pipe.
type fakeServer struct {
	t *testing.T

	mu        sync.Mutex
	protoVer  int
	helloErr  string
	conns     []net.Conn
	log       []string // "<conn index>:<op>" in arrival order
	sets      [][]sysapi.BlockRule
	setOnConn []int
	procErr   string
	inflight  int
	maxFlight int
	delay     time.Duration
	dialErr   error
	held      []sysapi.BlockRule // what status reports as this owner's blocks
	failSets  int                // the next failSets blocks.set calls fail with a proto error
	unreset   []int              // what conns.reset reports as not reset
}

func newFake(t *testing.T) *fakeServer { return &fakeServer{t: t, protoVer: proto.Version} }

func (f *fakeServer) dial() (Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	cl, sv := net.Pipe()
	idx := len(f.conns)
	f.conns = append(f.conns, sv)
	go f.serve(idx, sv)
	return cl, nil
}

func (f *fakeServer) serve(idx int, c net.Conn) {
	defer c.Close()
	for {
		var req proto.Request
		if err := proto.ReadMessage(c, &req); err != nil {
			return
		}
		f.mu.Lock()
		f.log = append(f.log, itoa(idx)+":"+req.Op)
		f.inflight++
		f.maxFlight = max(f.maxFlight, f.inflight)
		delay, helloErr, ver, procErr := f.delay, f.helloErr, f.protoVer, f.procErr
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		resp := proto.Response{ID: req.ID, OK: true}
		switch req.Op {
		case proto.OpHello:
			if helloErr != "" {
				resp = proto.Response{ID: req.ID, Error: &proto.Error{Code: helloErr, Message: "no"}}
			} else {
				resp.Result = mustJSON(proto.HelloResult{Proto: ver, Version: "9.9"})
			}
		case proto.OpStatus:
			f.mu.Lock()
			resp.Result = mustJSON(proto.StatusResult{Version: "9.9", Owners: 1, Blocks: f.held})
			f.mu.Unlock()
		case proto.OpBlocksSet:
			var a proto.BlocksSetArgs
			if err := proto.DecodeArgs(req.Args, &a); err != nil {
				f.t.Errorf("blocks.set args: %v", err)
			}
			f.mu.Lock()
			if f.failSets > 0 {
				f.failSets--
				resp = proto.Response{ID: req.ID, Error: &proto.Error{Code: proto.Internal, Message: "wfp"}}
			} else {
				f.sets = append(f.sets, a.Blocks)
				f.setOnConn = append(f.setOnConn, idx)
			}
			f.mu.Unlock()
		case proto.OpConnsReset:
			f.mu.Lock()
			resp.Result = mustJSON(proto.ConnsResetResult{Unreset: f.unreset})
			f.mu.Unlock()
		case proto.OpProcSuspend, proto.OpProcResume, proto.OpProcTerminate:
			if procErr != "" {
				resp = proto.Response{ID: req.ID, Error: &proto.Error{Code: procErr, Message: "x"}}
			}
		}
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
		if err := proto.WriteMessage(c, resp); err != nil {
			return
		}
	}
}

func (f *fakeServer) nconns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

func (f *fakeServer) drop(idx int) {
	f.mu.Lock()
	c := f.conns[idx]
	f.mu.Unlock()
	c.Close()
}

func (f *fakeServer) snapshot() (log []string, sets [][]sysapi.BlockRule, on []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...), append([][]sysapi.BlockRule(nil), f.sets...), append([]int(nil), f.setOnConn...)
}

func itoa(i int) string { return string(rune('0' + i)) }

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func fast(f *fakeServer) Options {
	return Options{Dial: f.dial, Verify: func(Conn) error { return nil }, MinBackoff: 10 * time.Millisecond, MaxBackoff: 40 * time.Millisecond, Heartbeat: 20 * time.Millisecond}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func started(t *testing.T, o Options) *Client {
	c := New(o)
	c.Start()
	t.Cleanup(c.Close)
	return c
}

var ctx = context.Background()

func rule(g string) sysapi.BlockRule {
	return sysapi.BlockRule{Group: g, Paths: []string{`C:\x\` + g + `.exe`}, Level: "cut"}
}

func TestClientReplaysAfterReconnect(t *testing.T) {
	f := newFake(t)
	c := started(t, fast(f))
	want := []sysapi.BlockRule{rule("a"), rule("b")}
	if err := c.SetBlocks(ctx, want); err != nil {
		t.Fatal(err)
	}
	if st := c.Status(); st.State != sysapi.StatusOK || st.Version != "9.9" {
		t.Fatalf("status %+v", st)
	}
	f.drop(0)
	waitFor(t, "replay on the second connection", func() bool {
		_, _, on := f.snapshot()
		return len(on) == 2
	})
	log, sets, on := f.snapshot()
	if on[1] != 1 || len(sets[1]) != 2 || sets[1][0].Group != "a" {
		t.Fatalf("replay: conn %v sets %+v", on, sets)
	}
	// hello comes first on the new connection, then the replayed set, before any new call.
	if log[len(log)-2] != "1:hello" || log[len(log)-1] != "1:blocks.set" {
		t.Fatalf("log %v", log)
	}
	if err := c.SetBlocks(ctx, []sysapi.BlockRule{rule("c")}); err != nil {
		t.Fatal(err)
	}
	_, sets, _ = f.snapshot()
	if len(sets) != 3 || sets[2][0].Group != "c" {
		t.Fatalf("sets %+v", sets)
	}
	if c.Status().State != sysapi.StatusOK {
		t.Fatalf("status %+v", c.Status())
	}
}

func TestClientSerializes(t *testing.T) {
	f := newFake(t)
	f.delay = 5 * time.Millisecond
	c := started(t, fast(f))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.ResetConns(ctx, []int{i + 1}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.maxFlight != 1 {
		t.Fatalf("max requests in flight = %d", f.maxFlight)
	}
}

func TestClientAbsent(t *testing.T) {
	f := newFake(t)
	f.dialErr = &fs.PathError{Op: "open", Path: "pipe", Err: fs.ErrNotExist}
	c := started(t, fast(f))
	start := time.Now()
	err := c.SetBlocks(ctx, []sysapi.BlockRule{rule("a")})
	if !errors.Is(err, sysapi.ErrHelperUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
	if st := c.Status(); st.State != sysapi.StatusAbsent {
		t.Fatalf("status %+v", st)
	}
	// The helper appears later: the desired set is delivered without a new call.
	f.mu.Lock()
	f.dialErr = nil
	f.mu.Unlock()
	waitFor(t, "connect and replay", func() bool { _, s, _ := f.snapshot(); return len(s) == 1 })
	waitFor(t, "ok", func() bool { return c.Status().State == sysapi.StatusOK })
}

func TestClientVersionMismatch(t *testing.T) {
	for name, mod := range map[string]func(*fakeServer){
		"proto number": func(f *fakeServer) { f.protoVer = proto.Version + 1 },
		"error code":   func(f *fakeServer) { f.helloErr = proto.UnsupportedVersion },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			mod(f)
			c := started(t, fast(f))
			err := c.SetBlocks(ctx, nil)
			if !errors.Is(err, sysapi.ErrHelperUnavailable) {
				t.Fatalf("err = %v", err)
			}
			if st := c.Status(); st.State != sysapi.StatusVersion {
				t.Fatalf("status %+v", st)
			}
		})
	}
}

func TestClientUntrustedServerSendsNothing(t *testing.T) {
	f := newFake(t)
	o := fast(f)
	o.Verify = func(Conn) error { return errors.New("not system") }
	c := started(t, o)
	if err := c.SetBlocks(ctx, []sysapi.BlockRule{rule("a")}); !errors.Is(err, sysapi.ErrHelperUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if st := c.Status(); st.State != sysapi.StatusError || st.Reason != sysapi.ReasonUntrustedServer {
		t.Fatalf("status %+v", st)
	}
	time.Sleep(50 * time.Millisecond) // several retries
	if log, _, _ := f.snapshot(); len(log) != 0 {
		t.Fatalf("requests reached an untrusted server: %v", log)
	}
}

func TestClientStatusUpdates(t *testing.T) {
	f := newFake(t)
	c := started(t, fast(f))
	waitFor(t, "ok", func() bool { return c.Status().State == sysapi.StatusOK })
	f.drop(0)
	waitFor(t, "stopped then ok", func() bool { return c.Status().State == sysapi.StatusOK && f.nconns() == 2 })
	// Only the latest is kept (buffered 1).
	select {
	case st := <-c.Updates():
		if st.State == "" {
			t.Fatal("empty update")
		}
	default:
		t.Fatal("no update")
	}
}

func TestElevatedMapsErrors(t *testing.T) {
	f := newFake(t)
	c := started(t, fast(f))
	id := sysapi.ProcID{PID: 5, Created: time.Unix(100, 0)}
	if err := c.Elevated().Suspend(id); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.procErr = proto.AccessDenied
	f.mu.Unlock()
	if err := c.Elevated().Resume(id); !errors.Is(err, sysapi.ErrAccessDenied) {
		t.Fatalf("err = %v", err)
	}
	f.mu.Lock()
	f.procErr = proto.Gone
	f.mu.Unlock()
	if err := c.Elevated().Terminate(id); !errors.Is(err, sysapi.ErrGone) {
		t.Fatalf("err = %v", err)
	}
	if c.Status().State != sysapi.StatusOK {
		t.Fatal("a refused op must not drop the connection")
	}
}

func TestCloseWithoutStart(t *testing.T) {
	c := New(Options{})
	c.Close()
	if err := c.SetBlocks(ctx, nil); !errors.Is(err, sysapi.ErrHelperUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

// TestHeldBlocksReadsStatus: HeldBlocks returns the blocks status reports
// for this owner, and is unavailable without a connection.
func TestHeldBlocksReadsStatus(t *testing.T) {
	f := newFake(t)
	f.held = []sysapi.BlockRule{rule("ai")}
	c := started(t, fast(f))
	got, err := c.HeldBlocks(ctx)
	if err != nil || len(got) != 1 || got[0].Group != "ai" || got[0].Level != "cut" {
		t.Fatalf("held %+v %v", got, err)
	}
	g := newFake(t)
	g.dialErr = fs.ErrNotExist
	c2 := started(t, fast(g))
	if _, err := c2.HeldBlocks(ctx); !errors.Is(err, sysapi.ErrHelperUnavailable) {
		t.Fatalf("absent: %v", err)
	}
}

// TestClientRecoversFromReplayFailure: a refused replay after a reconnect
// is handled like a lost connection: the connection is dropped and the
// client retries with backoff until the replay succeeds.
func TestClientRecoversFromReplayFailure(t *testing.T) {
	f := newFake(t)
	c := started(t, fast(f))
	if err := c.SetBlocks(ctx, []sysapi.BlockRule{rule("a")}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failSets = 2 // the replays on the next two connections fail
	f.mu.Unlock()
	f.drop(0)
	waitFor(t, "replay accepted on a later connection", func() bool {
		_, sets, _ := f.snapshot()
		return len(sets) == 2
	})
	waitFor(t, "ok", func() bool { return c.Status().State == sysapi.StatusOK })
	if n := f.nconns(); n < 4 {
		t.Fatalf("connections = %d, want a new connection after each failed replay", n)
	}
	_, sets, on := f.snapshot()
	if sets[1][0].Group != "a" || on[1] != f.nconns()-1 {
		t.Fatalf("sets %+v on %v", sets, on)
	}
}

// TestResetConnsReturnsUnreset: the pids the helper could not fully reset
// reach the caller.
func TestResetConnsReturnsUnreset(t *testing.T) {
	f := newFake(t)
	c := started(t, fast(f))
	if left, err := c.ResetConns(ctx, []int{1, 2}); err != nil || len(left) != 0 {
		t.Fatalf("all reset: %v %v", left, err)
	}
	f.mu.Lock()
	f.unreset = []int{2}
	f.mu.Unlock()
	if left, err := c.ResetConns(ctx, []int{1, 2}); err != nil || len(left) != 1 || left[0] != 2 {
		t.Fatalf("unreset: %v %v", left, err)
	}
}

// Elevated process ops have their own, shorter bound than other requests.
func TestElevatedTimeout(t *testing.T) {
	if elevatedTimeout > 10*time.Second || elevatedTimeout >= requestTimeout {
		t.Fatalf("elevatedTimeout %s, want at most 10 s and below %s", elevatedTimeout, requestTimeout)
	}
	old := elevatedTimeout
	elevatedTimeout = 50 * time.Millisecond
	t.Cleanup(func() { elevatedTimeout = old })
	f := newFake(t)
	c := started(t, fast(f))
	waitFor(t, "ok", func() bool { return c.Status().State == sysapi.StatusOK })
	f.mu.Lock()
	f.delay = time.Second
	f.mu.Unlock()
	start := time.Now()
	err := c.Elevated().Suspend(sysapi.ProcID{PID: 5, Created: time.Unix(100, 0)})
	if err == nil {
		t.Fatal("a slow helper answered in time")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}
