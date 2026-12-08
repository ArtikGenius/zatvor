//go:build !windows

package pipe

// Listener is not implemented on this OS.
type Listener struct{}

// Conn is not implemented on this OS.
type Conn struct{}

// Listen returns ErrUnsupported.
func Listen(name, sddl string) (*Listener, error) { return nil, ErrUnsupported }

func (*Listener) Accept() (*Conn, error) { return nil, ErrUnsupported }
func (*Listener) Close() error           { return nil }

func (*Conn) Read([]byte) (int, error)   { return 0, ErrUnsupported }
func (*Conn) Write([]byte) (int, error)  { return 0, ErrUnsupported }
func (*Conn) Close() error               { return nil }
func (*Conn) ClientPID() (uint32, error) { return 0, ErrUnsupported }
