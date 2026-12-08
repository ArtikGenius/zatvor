//go:build !windows

package pipe

import "time"

// Listener is not implemented on this OS.
type Listener struct{}

// Conn is not implemented on this OS.
type Conn struct{}

// Listen returns ErrUnsupported.
func Listen(name, sddl string) (*Listener, error) { return nil, ErrUnsupported }

// Dial returns ErrUnsupported.
func Dial(name string, timeout time.Duration) (*Conn, error) { return nil, ErrUnsupported }

func (*Listener) Accept() (*Conn, error) { return nil, ErrUnsupported }
func (*Listener) Close() error           { return nil }

func (*Conn) Read([]byte) (int, error)    { return 0, ErrUnsupported }
func (*Conn) Write([]byte) (int, error)   { return 0, ErrUnsupported }
func (*Conn) Close() error                { return nil }
func (*Conn) ClientPID() (uint32, error)  { return 0, ErrUnsupported }
func (*Conn) ServerPID() (uint32, error)  { return 0, ErrUnsupported }
func (*Conn) SetDeadline(time.Time) error { return ErrUnsupported }
