// Package pipe is the helper's named pipe (Windows): a listener with one
// connection per Accept, a DACL from SDDL and remote clients rejected; the
// client's identity (process id, impersonation token); Dial for clients;
// overlapped I/O, so that SetDeadline can cancel a read or write that a
// silent peer would otherwise block forever.
// Other OSes have no implementation: Listen and Dial return ErrUnsupported.
package pipe

import "errors"

// SDDL is the helper pipe's security descriptor: SYSTEM and Administrators
// full control; interactive users read and write without
// FILE_CREATE_PIPE_INSTANCE.
//
// The plan's form was "(A;;GRGW;;;IU)". On a pipe, GENERIC_WRITE maps to
// FILE_GENERIC_WRITE, which includes FILE_APPEND_DATA ==
// FILE_CREATE_PIPE_INSTANCE: any interactive user could then create a
// server instance of our pipe name and receive other users' zatvord
// connections. 0x12019b is FILE_GENERIC_READ | FILE_GENERIC_WRITE without
// FILE_APPEND_DATA (0x120089 | 0x120116 &^ 0x4). The right matters only
// when a server instance is created: a client open asking for
// GENERIC_WRITE is still granted to such users (observed on the Windows
// runner), so the server system test checks CreateNamedPipe itself.
const SDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x12019b;;;IU)"

// DefaultName is the installed service's pipe.
const DefaultName = `\\.\pipe\zatvor-helper`

// ErrClosed is returned by Accept after Close.
var ErrClosed = errors.New("pipe: listener closed")

// ErrUnsupported is returned by Listen on OSes other than Windows.
var ErrUnsupported = errors.New("pipe: named pipes are Windows only")
