// Package xrayrun supervises the Xray child process and measures latency
// through the core. It signals only the process it started and never looks
// processes up by name.
package xrayrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
	"github.com/ArtikGenius/zatvor/internal/validate"
)

// Clock abstracts time so tests need no real waiting for backoff.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the wall clock.
type RealClock struct{}

func (RealClock) Now() time.Time                         { return time.Now() }
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// EventKind says what happened to the supervised process.
type EventKind int

const (
	Started    EventKind = iota // process launched (Err: see Event)
	Exited                      // process ended (Err is set for a crash)
	Restarting                  // a crash restart is scheduled after Delay
	GaveUp                      // too many crashes; no more restarts until Stop, then Start
)

func (k EventKind) String() string {
	return [...]string{"Started", "Exited", "Restarting", "GaveUp"}[k]
}

// Event is a supervisor notification. A Started event has Err set when the
// child runs but could not be tied to this process's lifetime (on Windows,
// a job object with kill-on-close, so Xray dies with the daemon even when
// the daemon is killed); the child is not stopped for it.
type Event struct {
	Kind  EventKind
	Err   error
	Delay time.Duration // Restarting only
	At    time.Time
}

// ReadyCheck returns nil once Xray accepts connections.
type ReadyCheck func(ctx context.Context) error

const (
	outputCap     = 64 << 10
	errTail       = 2048
	eventBuf      = 64
	crashLimit    = 5
	crashWindow   = 2 * time.Minute
	readyTimeout  = 10 * time.Second
	readyInterval = 50 * time.Millisecond
)

var backoff = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}

// DialReady dials addr until it accepts, for at most 10 seconds.
func DialReady(addr string) ReadyCheck {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, readyTimeout)
		defer cancel()
		var d net.Dialer
		for {
			c, err := d.DialContext(ctx, "tcp", addr)
			if err == nil {
				return c.Close()
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("xray not ready at %s: %w", addr, err)
			case <-time.After(readyInterval):
			}
		}
	}
}

// Errors from Start and in Events, for errors.Is.
var (
	// ErrAlreadyStarted: Start on a Runner that is started (also after
	// GaveUp, until Stop).
	ErrAlreadyStarted = errors.New("xrayrun: already started")
	// ErrStopping: a launch raced a Stop.
	ErrStopping = errors.New("xrayrun: stopping")
	// ErrSpawn: the Xray binary could not be launched.
	ErrSpawn = errors.New("xrayrun: cannot start xray")
	// ErrNotReady: the ready check failed; the cause is wrapped too.
	ErrNotReady = errors.New("xrayrun: xray not ready")
	// ErrExited: Xray exited on its own (Exited events, and Start when it
	// exits before it is ready).
	ErrExited = errors.New("xrayrun: xray exited")
	// ErrGaveUp: too many crashes; it wraps the last crash error.
	ErrGaveUp = errors.New("xrayrun: too many crashes")
)

// Runner starts Xray with the config on stdin and restarts it after crashes.
type Runner struct {
	xrayPath, assetDir string
	clock              Clock
	events             chan Event

	mu       sync.Mutex
	running  bool // Start succeeded and Stop has not completed
	stopping bool
	gen      uint64 // bumped by each Start; Stop clears only its own
	cur      *os.Process
	// curCreated is cur's creation time, read right after the start while
	// cur's handle is open (so its PID cannot have been reused).
	curCreated time.Time
	// output collects every child's output since the last Start; outCfg
	// is that Start's config, to scrub it with.
	output *ringBuf
	outCfg []byte
	stopCh chan struct{}
	done   chan struct{} // closed when the supervisor loop has ended

	// afterStopWait is a test hook run by Stop after the child has ended,
	// before Stop clears the state.
	afterStopWait func()
}

// New creates a Runner. A nil clock means the wall clock.
func New(xrayPath, assetDir string, clock Clock) *Runner {
	if clock == nil {
		clock = RealClock{}
	}
	return &Runner{xrayPath: xrayPath, assetDir: assetDir, clock: clock, events: make(chan Event, eventBuf)}
}

// Events delivers supervisor events. The channel is buffered; when the
// reader is slow the oldest event is dropped so the supervisor never blocks.
func (r *Runner) Events() <-chan Event { return r.events }

func (r *Runner) emit(ev Event) {
	ev.At = r.clock.Now()
	for {
		select {
		case r.events <- ev:
			return
		default:
		}
		select { // drop the oldest
		case <-r.events:
		default:
		}
	}
}

// Output is the last 64 KiB of what Xray printed since the last Start,
// across its restarts, with every secret value of that Start's config
// replaced by ***. Once older output was dropped, the first line may begin
// in the middle of a secret the scrubber would not recognize, so Output
// then starts after the first newline. It stays readable after Stop; ""
// before any Start.
func (r *Runner) Output() string {
	r.mu.Lock()
	out, cfg := r.output, r.outCfg
	r.mu.Unlock()
	if out == nil {
		return ""
	}
	text, wrapped := out.snapshot()
	if wrapped {
		_, text, _ = strings.Cut(text, "\n")
	}
	return validate.Scrub(text, cfg)
}

// Pid is the process id of the running child, or 0.
func (r *Runner) Pid() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return 0
	}
	return r.cur.Pid
}

// Proc is the running child's PID with its creation time, or the zero
// ProcID. The creation time is zero where it cannot be read.
func (r *Runner) Proc() sysapi.ProcID {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return sysapi.ProcID{}
	}
	return sysapi.ProcID{PID: r.cur.Pid, Created: r.curCreated}
}

// Start launches Xray with cfg on stdin (never on disk). cfg is kept in
// memory only, for restarts and to scrub Output. With a ready check, Start
// returns once it passes; if it fails, or Xray exits first, the child is
// stopped and the error is returned. ctx bounds the readiness wait only;
// the child lives until Stop.
func (r *Runner) Start(ctx context.Context, cfg []byte, ready ReadyCheck) error {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return ErrAlreadyStarted
	}
	cfg = append([]byte(nil), cfg...)
	r.gen++
	gen := r.gen
	r.running, r.stopping = true, false
	r.stopCh, r.done = make(chan struct{}), make(chan struct{})
	r.output, r.outCfg = newRingBuf(outputCap), cfg
	r.mu.Unlock()
	firstCrash := make(chan error, 1) // this Start's first crash only

	w, err := r.spawn(cfg)
	if err != nil {
		r.mu.Lock()
		r.running = false
		close(r.done) // release a concurrent Stop that already saw running
		r.mu.Unlock()
		return err
	}
	go r.loop(cfg, w, firstCrash)

	if ready == nil {
		return nil
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res := make(chan error, 1)
	go func() { res <- ready(rctx) }()
	var failure error
	select {
	case err := <-res:
		if err == nil {
			return nil
		}
		failure = fmt.Errorf("%w: %w", ErrNotReady, err)
	case err := <-firstCrash:
		failure = fmt.Errorf("%w (before it was ready)", err)
	}
	cancel()
	// Stop this Start only: a Stop and a newer Start may have happened
	// while the ready check ran.
	_ = r.stop(2*time.Second, gen)
	return failure
}

type waiter struct {
	cmd *exec.Cmd
	out *ringBuf
	end chan error
}

func (r *Runner) spawn(cfg []byte) (*waiter, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return nil, ErrStopping
	}
	cmd := exec.Command(r.xrayPath, "run", "-config", "stdin:")
	cmd.Env = validate.MinimalEnv(r.assetDir)
	cmd.Dir = r.assetDir
	if cmd.Dir == "" {
		cmd.Dir = os.TempDir()
	}
	cmd.Stdin = bytes.NewReader(cfg)
	out := newRingBuf(outputCap)
	all := io.MultiWriter(out, r.output) // one writer: exec serializes its Writes
	cmd.Stdout, cmd.Stderr = all, all
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrSpawn, validate.Scrub(err.Error(), cfg))
	}
	r.cur = cmd.Process
	r.curCreated, _ = ptable.Created(cmd.Process.Pid) // the handle is open: the PID is this child's
	// Before Wait starts: see assignJob.
	jobErr := assignJob(cmd.Process)
	w := &waiter{cmd: cmd, out: out, end: make(chan error, 1)}
	go func() { w.end <- cmd.Wait() }()
	r.emit(Event{Kind: Started, Err: jobErr})
	return w, nil
}

func (r *Runner) loop(cfg []byte, w *waiter, firstCrash chan<- error) {
	defer close(r.done)
	var crashes []time.Time
	first := true
	for {
		err := <-w.end
		r.mu.Lock()
		r.cur = nil
		stopping := r.stopping
		r.mu.Unlock()
		if stopping {
			r.emit(Event{Kind: Exited})
			return
		}
		if err == nil {
			err = errors.New("exited unexpectedly")
		}
		crashErr := r.crashError(err, w.out, cfg)
		if first {
			first = false
			firstCrash <- crashErr
		}
		r.emit(Event{Kind: Exited, Err: crashErr})
		now := r.clock.Now()
		crashes = append(crashes, now)
		for len(crashes) > 0 && now.Sub(crashes[0]) >= crashWindow {
			crashes = crashes[1:]
		}
		if len(crashes) >= crashLimit {
			r.emit(Event{Kind: GaveUp, Err: fmt.Errorf("%w: %d within %v: %w", ErrGaveUp, len(crashes), crashWindow, crashErr)})
			return
		}
		delay := backoff[min(len(crashes), len(backoff))-1]
		timer := r.clock.After(delay)
		r.emit(Event{Kind: Restarting, Delay: delay})
		select {
		case <-r.stopCh:
			return
		case <-timer:
		}
		for {
			nw, serr := r.spawn(cfg)
			if serr == nil {
				w = nw
				break
			}
			if r.isStopping() {
				return
			}
			// A failed launch counts as a crash too.
			now = r.clock.Now()
			crashes = append(crashes, now)
			for len(crashes) > 0 && now.Sub(crashes[0]) >= crashWindow {
				crashes = crashes[1:]
			}
			r.emit(Event{Kind: Exited, Err: serr})
			if len(crashes) >= crashLimit {
				r.emit(Event{Kind: GaveUp, Err: fmt.Errorf("%w: %w", ErrGaveUp, serr)})
				return
			}
			delay = backoff[min(len(crashes), len(backoff))-1]
			timer = r.clock.After(delay)
			r.emit(Event{Kind: Restarting, Delay: delay})
			select {
			case <-r.stopCh:
				return
			case <-timer:
			}
		}
	}
}

func (r *Runner) isStopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopping
}

func (r *Runner) crashError(err error, out *ringBuf, cfg []byte) error {
	tail := strings.TrimSpace(validate.Scrub(out.String(), cfg))
	if len(tail) > errTail {
		tail = "..." + tail[len(tail)-errTail:]
	}
	if tail == "" {
		return fmt.Errorf("%w: %v", ErrExited, err)
	}
	return fmt.Errorf("%w: %v: %s", ErrExited, err, tail)
}

// Stop ends the supervised child: a graceful interrupt first (Unix), then
// Kill after timeout; on Windows it kills at once. Only the process this
// Runner started is signalled. Stopping a runner that is not running is a
// no-op. Stop ends only the Start it saw: if a newer Start happens while
// it waits, that Start's state is left alone.
//
// After a GaveUp event no child runs, but the Runner stays started: Start
// returns ErrAlreadyStarted until Stop is called.
func (r *Runner) Stop(timeout time.Duration) error { return r.stop(timeout, 0) }

// stop is Stop limited to generation only (0: whichever is current).
func (r *Runner) stop(timeout time.Duration, only uint64) error {
	r.mu.Lock()
	if !r.running || (only != 0 && r.gen != only) {
		r.mu.Unlock()
		return nil
	}
	if !r.stopping {
		r.stopping = true
		close(r.stopCh)
	}
	p, done, gen := r.cur, r.done, r.gen
	r.mu.Unlock()

	var killErr error
	if p != nil {
		if runtime.GOOS == "windows" {
			killErr = ignoreDone(p.Kill())
		} else if err := p.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
			killErr = ignoreDone(p.Kill())
		}
		select {
		case <-done:
		case <-time.After(timeout):
			killErr = ignoreDone(p.Kill())
			<-done
		}
	} else {
		<-done
	}
	if r.afterStopWait != nil {
		r.afterStopWait()
	}
	r.mu.Lock()
	if r.gen == gen { // a newer Start owns the state otherwise
		r.running, r.cur = false, nil
	}
	r.mu.Unlock()
	return killErr
}

func ignoreDone(err error) error {
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

// ringBuf keeps the last cap bytes written to it.
type ringBuf struct {
	mu      sync.Mutex
	buf     []byte
	cap     int
	wrapped bool // older bytes were dropped
}

func newRingBuf(capacity int) *ringBuf { return &ringBuf{cap: capacity} }

func (b *ringBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.cap {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.cap:]...)
		b.wrapped = true
	}
	return len(p), nil
}

func (b *ringBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// snapshot is String and whether older bytes were dropped.
func (b *ringBuf) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf), b.wrapped
}
