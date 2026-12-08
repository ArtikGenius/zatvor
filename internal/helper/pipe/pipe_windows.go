package pipe

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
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
	flags := uint32(windows.PIPE_ACCESS_DUPLEX)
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

		err := windows.ConnectNamedPipe(h, nil)
		if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			err = nil
		}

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

// Conn is one connected pipe instance, synchronous.
type Conn struct {
	h    windows.Handle
	once sync.Once
}

func (c *Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var n uint32
	err := windows.ReadFile(c.h, p, &n, nil)
	if err != nil {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
			return int(n), io.EOF
		}
		return int(n), err
	}
	return int(n), nil
}

func (c *Conn) Write(p []byte) (int, error) {
	total := 0
	for total < len(p) {
		var n uint32
		if err := windows.WriteFile(c.h, p[total:], &n, nil); err != nil {
			return total, err
		}
		total += int(n)
	}
	return total, nil
}

// Close closes the instance. Data written and not yet read stays readable
// by the client (no DisconnectNamedPipe), so a final error reply arrives.
func (c *Conn) Close() error {
	var err error
	c.once.Do(func() { err = windows.CloseHandle(c.h) })
	return err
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
