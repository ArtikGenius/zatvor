// Package client is zatvord's side of the zatvor-helper pipe: it implements
// sysapi.NetBlocker. It keeps one connection, sends one request at a time,
// reconnects with backoff (1 s to 30 s) and, after every reconnect, sends
// the last desired block set again before any new call.
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/helper/pipe"
	"github.com/ArtikGenius/zatvor/internal/helper/proto"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// DialTimeout is how long one Dial may wait for a busy pipe.
const DialTimeout = 2 * time.Second

// Backoff bounds between connection attempts.
const (
	MinBackoff = time.Second
	MaxBackoff = 30 * time.Second
)

// requestTimeout bounds one request/response exchange.
const requestTimeout = 15 * time.Second

// elevatedTimeout bounds one process op through the helper (Elevated): a
// freeze or close waits on it, so it gives up sooner than other requests.
// A variable for tests.
var elevatedTimeout = 10 * time.Second

// Conn is one connection to the helper.
type Conn interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

// Options configure a Client. The zero value is the installed helper:
// the real pipe, with the LocalSystem check of the server (Windows).
type Options struct {
	// Dial opens a connection. Default: pipe.Dial(pipe.DefaultName,
	// DialTimeout).
	Dial func() (Conn, error)
	// Verify checks, before anything is sent, that the peer is the real
	// helper (a LocalSystem process on Windows). Default: that check.
	// A non-nil error makes the status error/untrusted_server.
	Verify func(Conn) error
	// MinBackoff and MaxBackoff override the reconnect bounds (tests).
	MinBackoff, MaxBackoff time.Duration
	// Heartbeat is how often an idle connection is probed with "status",
	// so a helper that went away is noticed (and the set replayed) without
	// waiting for the next call. Default 5 s.
	Heartbeat time.Duration
}

// Client implements sysapi.NetBlocker over the helper pipe.
type Client struct {
	opts Options

	reqMu sync.Mutex          // one connect or request at a time
	conn  Conn                // guarded by reqMu
	want  *[]sysapi.BlockRule // the last desired set; guarded by reqMu

	stMu    sync.Mutex
	st      sysapi.HelperStatus
	everOK  bool
	updates chan sysapi.HelperStatus

	first chan struct{} // closed after the first connection attempt
	lost  chan struct{} // signalled when a request found the connection broken
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
	start sync.Once
}

var _ sysapi.NetBlocker = (*Client)(nil)

// New returns a Client that is not yet connected; Start begins connecting.
func New(o Options) *Client {
	if o.Dial == nil {
		o.Dial = defaultDial
	}
	if o.Verify == nil {
		o.Verify = defaultVerify
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = MinBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = MaxBackoff
	}
	if o.Heartbeat <= 0 {
		o.Heartbeat = 5 * time.Second
	}
	return &Client{
		opts:    o,
		st:      sysapi.HelperStatus{State: sysapi.StatusAbsent, Since: time.Now()},
		updates: make(chan sysapi.HelperStatus, 1),
		first:   make(chan struct{}),
		lost:    make(chan struct{}, 1),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
}

// Start begins the connection loop. Calls before the first attempt ends
// wait for it.
func (c *Client) Start() { c.start.Do(func() { go c.loop() }) }

// Close stops the loop and closes the connection. Blocks are left in
// place: they outlive zatvord (D4).
func (c *Client) Close() {
	c.once.Do(func() { close(c.stop) })
	// Never started: there is no loop to wait for, and later calls see
	// no connection.
	c.start.Do(func() { close(c.first); close(c.done) })
	<-c.done
	c.reqMu.Lock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	c.reqMu.Unlock()
}

// Updates delivers every status change; it holds at most one value (the
// latest) and is never closed.
func (c *Client) Updates() <-chan sysapi.HelperStatus { return c.updates }

// Status is the current state.
func (c *Client) Status() sysapi.HelperStatus {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	return c.st
}

func (c *Client) setStatus(state, reason, version string) {
	c.stMu.Lock()
	if c.st.State == state && c.st.Reason == reason && c.st.Version == version {
		c.stMu.Unlock()
		return
	}
	c.st = sysapi.HelperStatus{State: state, Reason: reason, Version: version, Since: time.Now()}
	if state == sysapi.StatusOK {
		c.everOK = true
	}
	st := c.st
	// Latest wins: drop an unread older value.
	select {
	case <-c.updates:
	default:
	}
	c.updates <- st
	c.stMu.Unlock()
}

func (c *Client) loop() {
	defer close(c.done)
	backoff := c.opts.MinBackoff
	firstDone := false
	for {
		ok := c.connect()
		if !firstDone {
			firstDone = true
			close(c.first)
		}
		if ok {
			backoff = c.opts.MinBackoff
			if !c.watch() {
				return
			}
			continue
		}
		select {
		case <-time.After(backoff):
		case <-c.stop:
			return
		}
		backoff = min(backoff*2, c.opts.MaxBackoff)
	}
}

// watch returns when the connection broke (true) or the client stopped
// (false).
func (c *Client) watch() bool {
	select { // a stale signal from before this connection
	case <-c.lost:
	default:
	}
	t := time.NewTicker(c.opts.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-c.lost:
			return true
		case <-c.stop:
			return false
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
			err := c.call(ctx, proto.OpStatus, struct{}{}, nil)
			cancel()
			if errors.Is(err, sysapi.ErrHelperUnavailable) {
				return true
			}
		}
	}
}

// connect dials, verifies, says hello and replays the desired set. It
// reports whether the connection is usable.
func (c *Client) connect() bool {
	c.reqMu.Lock()
	defer c.reqMu.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	conn, err := c.opts.Dial()
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, pipe.ErrUnsupported):
			c.setLost()
		default:
			c.setStatus(sysapi.StatusError, sysapi.ReasonDialFailed, "")
		}
		return false
	}
	if err := c.opts.Verify(conn); err != nil {
		conn.Close()
		c.setStatus(sysapi.StatusError, sysapi.ReasonUntrustedServer, "")
		return false
	}
	var hr proto.HelloResult
	if err := exchange(conn, 1, proto.OpHello, proto.HelloArgs{Proto: proto.Version}, &hr); err != nil {
		conn.Close()
		var pe *proto.Error
		if errors.As(err, &pe) && pe.Code == proto.UnsupportedVersion {
			c.setStatus(sysapi.StatusVersion, "", "")
		} else {
			c.setStatus(sysapi.StatusError, sysapi.ReasonHandshake, "")
		}
		return false
	}
	if hr.Proto != proto.Version {
		conn.Close()
		c.setStatus(sysapi.StatusVersion, "", hr.Version)
		return false
	}
	c.conn = conn
	if c.want != nil {
		var res json.RawMessage
		err := exchange(conn, c.nextID(), proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: *c.want}, &res)
		var pe *proto.Error
		switch {
		case err == nil:
		case errors.As(err, &pe):
			// Handled like a lost connection: drop it and retry with
			// backoff, so the set is replayed again without waiting for
			// the next SetBlocks.
			conn.Close()
			c.conn = nil
			c.setStatus(sysapi.StatusError, sysapi.ReasonReplay, hr.Version)
			return false
		default:
			conn.Close()
			c.conn = nil
			c.setLost()
			return false
		}
	}
	c.setStatus(sysapi.StatusOK, "", hr.Version)
	return true
}

// setLost: no connection. "stopped" once a helper was seen, else "absent".
func (c *Client) setLost() {
	c.stMu.Lock()
	ever := c.everOK
	c.stMu.Unlock()
	if ever {
		c.setStatus(sysapi.StatusStopped, "", "")
	} else {
		c.setStatus(sysapi.StatusAbsent, "", "")
	}
}

var idMu sync.Mutex
var idSeq uint64 = 1

func (c *Client) nextID() uint64 {
	idMu.Lock()
	defer idMu.Unlock()
	idSeq++
	return idSeq
}

// exchange sends one request and reads its response into result.
func exchange(conn Conn, id uint64, op string, args, result any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(requestTimeout))
	defer conn.SetDeadline(time.Time{})
	if err := proto.WriteMessage(conn, proto.Request{ID: id, Op: op, Args: raw}); err != nil {
		return &ioError{err}
	}
	var resp proto.Response
	if err := proto.ReadMessage(conn, &resp); err != nil {
		return &ioError{err}
	}
	if resp.ID != id {
		return &ioError{fmt.Errorf("response id %d, want %d", resp.ID, id)}
	}
	if !resp.OK {
		if resp.Error == nil {
			return &ioError{errors.New("failed response without error")}
		}
		return resp.Error
	}
	if result != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return &ioError{err}
		}
	}
	return nil
}

// ioError: the connection is broken or out of step and must be dropped.
type ioError struct{ err error }

func (e *ioError) Error() string { return "helper connection: " + e.err.Error() }
func (e *ioError) Unwrap() error { return e.err }

// call runs one request on the live connection. It returns
// sysapi.ErrHelperUnavailable (wrapped) when there is none or it broke.
func (c *Client) call(ctx context.Context, op string, args, result any) error {
	select {
	case <-c.first:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.reqMu.Lock()
	defer c.reqMu.Unlock()
	return c.callLocked(ctx, op, args, result)
}

func (c *Client) callLocked(ctx context.Context, op string, args, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.conn == nil {
		return fmt.Errorf("%w (%s)", sysapi.ErrHelperUnavailable, c.Status().State)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetDeadline(time.Unix(1, 0)) })
	err := exchange(c.conn, c.nextID(), op, args, result)
	stop()
	var ie *ioError
	if errors.As(err, &ie) {
		c.conn.Close()
		c.conn = nil
		c.setLost()
		select {
		case c.lost <- struct{}{}:
		default:
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: %v", sysapi.ErrHelperUnavailable, ie.err)
	}
	return err
}

// SetBlocks records bs as the desired set (replayed after a reconnect) and
// sends it.
func (c *Client) SetBlocks(ctx context.Context, bs []sysapi.BlockRule) error {
	if bs == nil {
		bs = []sysapi.BlockRule{}
	}
	select {
	case <-c.first:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.reqMu.Lock()
	defer c.reqMu.Unlock()
	c.want = &bs
	return c.callLocked(ctx, proto.OpBlocksSet, proto.BlocksSetArgs{Blocks: bs}, nil)
}

// HeldBlocks reads the blocks the helper holds for this owner (status).
func (c *Client) HeldBlocks(ctx context.Context) ([]sysapi.BlockRule, error) {
	var res proto.StatusResult
	if err := c.call(ctx, proto.OpStatus, struct{}{}, &res); err != nil {
		return nil, err
	}
	return res.Blocks, nil
}

var _ sysapi.BlockReader = (*Client)(nil)

// ResetConns resets the connections of pids and returns those the helper
// could not fully reset (IPv6).
func (c *Client) ResetConns(ctx context.Context, pids []int) ([]int, error) {
	var res proto.ConnsResetResult
	if err := c.call(ctx, proto.OpConnsReset, proto.ConnsResetArgs{PIDs: pids}, &res); err != nil {
		return nil, err
	}
	return res.Unreset, nil
}

// Elevated is a ProcessControl through the helper.
func (c *Client) Elevated() sysapi.ProcessControl { return elevated{c} }

type elevated struct{ c *Client }

func (e elevated) Suspend(id sysapi.ProcID) error   { return e.proc(proto.OpProcSuspend, id) }
func (e elevated) Resume(id sysapi.ProcID) error    { return e.proc(proto.OpProcResume, id) }
func (e elevated) Terminate(id sysapi.ProcID) error { return e.proc(proto.OpProcTerminate, id) }

func (e elevated) proc(op string, id sysapi.ProcID) error {
	ctx, cancel := context.WithTimeout(context.Background(), elevatedTimeout)
	defer cancel()
	err := e.c.call(ctx, op, id, nil)
	var pe *proto.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case proto.AccessDenied:
			return fmt.Errorf("%w: %s", sysapi.ErrAccessDenied, pe.Message)
		case proto.Gone:
			return fmt.Errorf("%w: %s", sysapi.ErrGone, pe.Message)
		}
	}
	return err
}
