package pipe

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const bufSize = 64 << 10

var (
	advapi32                       = windows.NewLazySystemDLL("advapi32.dll")
	procImpersonateNamedPipeClient = advapi32.NewProc("ImpersonateNamedPipeClient")
)

// Listener accepts connections on one pipe name. There is always one
// listening instance of ours, created before the previous one is handed
// out, so no other process can take the name between Accepts; the first
// instance is created with FILE_FLAG_FIRST_PIPE_INSTANCE, so Listen fails
// if someone else holds the name.
type Listener struct {
	name   string
	name16 *uint16
	sa     *windows.SecurityAttributes
	mu     sync.Mutex
	next   windows.Handle // the listening instance, 0 if creating it failed
	closed bool
}

// Listen creates the first instance of the pipe name with the DACL of sddl.
func Listen(name, sddl string) (*Listener, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("pipe: SDDL: %w", err)
	}
	n16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	l := &Listener{name: name, name16: n16, sa: &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}}
	h, err := l.create(true)
	if err != nil {
		return nil, fmt.Errorf("pipe: CreateNamedPipe %s: %w", name, err)
	}
	l.next = h
	return l, nil
}

func (l *Listener) create(first bool) (windows.Handle, error) {
	flags := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		flags |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	mode := uint32(windows.PIPE_TYPE_BYTE | windows.PIPE_READMODE_BYTE | windows.PIPE_WAIT | windows.PIPE_REJECT_REMOTE_CLIENTS)
	return windows.CreateNamedPipe(l.name16, flags, mode, windows.PIPE_UNLIMITED_INSTANCES, bufSize, bufSize, 0, l.sa)
}

// Accept waits for a client and returns its connection.
func (l *Listener) Accept() (*Conn, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil, ErrClosed
		}
		if l.next == 0 {
			h, err := l.create(false)
			if err != nil {
				l.mu.Unlock()
				return nil, fmt.Errorf("pipe: CreateNamedPipe: %w", err)
			}
			l.next = h
		}
		h := l.next
		l.mu.Unlock()

		err := connect(h)

		l.mu.Lock()
		if l.closed {
			// Woken by Close's self-connect, or a client raced it.
			l.next = 0
			l.mu.Unlock()
			windows.CloseHandle(h)
			return nil, ErrClosed
		}
		if err != nil {
			// ERROR_NO_DATA: the client came and went. Reuse the instance.
			l.mu.Unlock()
			_ = windows.DisconnectNamedPipe(h)
			if errors.Is(err, windows.ERROR_NO_DATA) {
				continue
			}
			return nil, fmt.Errorf("pipe: ConnectNamedPipe: %w", err)
		}
		// Keep a listening instance before handing this one out.
		nh, cerr := l.create(false)
		if cerr != nil {
			nh = 0 // the next Accept retries
		}
		l.next = nh
		l.mu.Unlock()
		return &Conn{h: h}, nil
	}
}

// connect is ConnectNamedPipe on an overlapped instance, waiting for the
// client without a timeout (Close wakes it with a self-connect).
func connect(h windows.Handle) error {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	ov := &windows.Overlapped{HEvent: ev}
	err = windows.ConnectNamedPipe(h, ov)
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		var n uint32
		err = windows.GetOverlappedResult(h, ov, &n, true)
	}
	runtime.KeepAlive(ov)
	if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return nil
	}
	return err
}

// Close stops the listener: a pending Accept returns ErrClosed. It wakes a
// blocked ConnectNamedPipe by connecting to the pipe itself.
func (l *Listener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	h := l.next
	l.mu.Unlock()
	if h == 0 {
		return nil
	}
	f, err := windows.CreateFile(l.name16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err == nil {
		windows.CloseHandle(f)
	}
	return nil
}

// Conn is one end of a connected pipe: a server instance from Accept or a
// client handle from Dial. I/O is overlapped so that a deadline can cancel
// it (CancelIoEx); Read and Write may not run concurrently with Close.
type Conn struct {
	h        windows.Handle
	deadline atomic.Int64 // unix nanoseconds; 0 is none
	once     sync.Once
}

// SetDeadline bounds every later Read and Write, like net.Conn: past it they
// fail with os.ErrDeadlineExceeded. The zero time removes the deadline.
func (c *Conn) SetDeadline(t time.Time) error {
	if t.IsZero() {
		c.deadline.Store(0)
	} else {
		c.deadline.Store(t.UnixNano())
	}
	return nil
}

func (c *Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := c.io(false, p)
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		return n, io.EOF
	}
	return n, err
}

func (c *Conn) Write(p []byte) (int, error) {
	total := 0
	for total < len(p) {
		n, err := c.io(true, p[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// io runs one overlapped ReadFile or WriteFile and waits for it until the
// deadline; past it the I/O is cancelled.
func (c *Conn) io(write bool, p []byte) (int, error) {
	timeout := uint32(windows.INFINITE)
	if d := c.deadline.Load(); d != 0 {
		left := time.Until(time.Unix(0, d))
		if left <= 0 {
			return 0, os.ErrDeadlineExceeded
		}
		ms := left.Milliseconds() + 1
		if ms >= int64(windows.INFINITE) {
			ms = int64(windows.INFINITE) - 1
		}
		timeout = uint32(ms)
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)
	ov := &windows.Overlapped{HEvent: ev}
	if write {
		err = windows.WriteFile(c.h, p, nil, ov)
	} else {
		err = windows.ReadFile(c.h, p, nil, ov)
	}
	if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	timedOut := false
	if err != nil {
		r, werr := windows.WaitForSingleObject(ev, timeout)
		if werr != nil || r != windows.WAIT_OBJECT_0 {
			timedOut = true
			_ = windows.CancelIoEx(c.h, ov)
		}
	}
	var n uint32
	err = windows.GetOverlappedResult(c.h, ov, &n, true)
	runtime.KeepAlive(ov)
	runtime.KeepAlive(p)
	if err != nil && timedOut && errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
		return int(n), os.ErrDeadlineExceeded
	}
	return int(n), err
}

// Close closes the instance. Data written and not yet read stays readable
// by the client (no DisconnectNamedPipe), so a final error reply arrives.
func (c *Conn) Close() error {
	var err error
	c.once.Do(func() { err = windows.CloseHandle(c.h) })
	return err
}

// ServerPID is GetNamedPipeServerProcessId: a client checks with it that
// the pipe is served by the real helper (a SYSTEM process).
func (c *Conn) ServerPID() (uint32, error) {
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(c.h, &pid); err != nil {
		return 0, fmt.Errorf("GetNamedPipeServerProcessId: %w", err)
	}
	return pid, nil
}

// ClientAccess is the access Dial asks for: read, and write without
// FILE_APPEND_DATA (FILE_CREATE_PIPE_INSTANCE), which SDDL denies to
// non-admin users. A client never needs that right; asking only for what
// it uses keeps Dial independent of whether the pipe file system checks it
// on a client open (the Windows runner did not).
const ClientAccess = windows.FILE_GENERIC_READ | windows.FILE_WRITE_DATA

// Dial connects to the pipe name as a client, waiting up to timeout while
// every instance is busy. The handle allows the server to identify the
// client but not to impersonate it (SECURITY_IDENTIFICATION).
func Dial(name string, timeout time.Duration) (*Conn, error) {
	n16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	end := time.Now().Add(timeout)
	for {
		h, err := windows.CreateFile(n16, ClientAccess, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			return &Conn{h: h}, nil
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) || time.Now().After(end) {
			return nil, fmt.Errorf("pipe: open %s: %w", name, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ClientPID is GetNamedPipeClientProcessId.
func (c *Conn) ClientPID() (uint32, error) {
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(c.h, &pid); err != nil {
		return 0, fmt.Errorf("GetNamedPipeClientProcessId: %w", err)
	}
	return pid, nil
}

// Impersonate runs fn with the client's token (ImpersonateNamedPipeClient,
// then OpenThreadToken), on a locked OS thread, and reverts. Windows allows
// it only after data was read from the pipe. If RevertToSelf fails the
// thread stays locked, so the runtime ends it when the goroutine exits, and
// an error is returned.
func (c *Conn) Impersonate(fn func(token windows.Token) error) (err error) {
	if err := procImpersonateNamedPipeClient.Find(); err != nil {
		return err
	}
	runtime.LockOSThread()
	if r, _, e := procImpersonateNamedPipeClient.Call(uintptr(c.h)); r == 0 {
		runtime.UnlockOSThread()
		return fmt.Errorf("ImpersonateNamedPipeClient: %w", e)
	}
	defer func() {
		if rerr := windows.RevertToSelf(); rerr != nil {
			// Never run on with the client's identity: keep the thread
			// locked so it dies with this goroutine.
			err = fmt.Errorf("RevertToSelf: %w", rerr)
			return
		}
		runtime.UnlockOSThread()
	}()
	var tok windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &tok); err != nil {
		return fmt.Errorf("OpenThreadToken: %w", err)
	}
	defer tok.Close()
	return fn(tok)
}
