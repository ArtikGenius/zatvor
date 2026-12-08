// Package sysapi holds the interfaces through which Zatvor changes the
// system. Real implementations come in later stages; in safe mode every
// interface is served by the Recorder, which changes nothing.
package sysapi

import (
	"errors"
	"time"
)

// ProxyState is the OS system-proxy setting of one connection.
type ProxyState struct {
	Enabled    bool     `json:"enabled"`               // manual proxy (Server) in use
	Server     string   `json:"server,omitempty"`      // host:port, kept even when not Enabled
	Bypass     []string `json:"bypass,omitempty"`      // hosts that skip the proxy, in order
	PACURL     string   `json:"pac_url,omitempty"`     // auto-config URL in use, if any
	AutoDetect bool     `json:"auto_detect,omitempty"` // WPAD auto-detection in use
}

// SystemProxy reads and writes the OS system proxy. Get and Set are the LAN
// settings; GetConn and SetConn address one connection, where name "" is the
// LAN settings and any other name is an entry listed by Connections.
type SystemProxy interface {
	Get() (ProxyState, error)
	Set(ProxyState) error
	// Connections lists the dial-up/VPN (RAS) entries, not the LAN. It
	// returns an error wrapping ErrRASUnavailable when the system has no
	// RAS to ask.
	Connections() ([]string, error)
	GetConn(name string) (ProxyState, error)
	SetConn(name string, s ProxyState) error
}

// ErrRASUnavailable means the RAS API cannot be loaded, so the dial-up/VPN
// entries are unknown (not known to be none).
var ErrRASUnavailable = errors.New("sysapi: RAS is not available")

// ProcID identifies a process across PID reuse: the PID plus the creation
// time exactly as the OS reports it.
type ProcID struct {
	PID     int       `json:"pid"`
	Created time.Time `json:"created"`
}

// ProcessControl freezes, unfreezes and closes processes. An implementation
// acts only on the process the ProcID names: it re-checks the creation time
// on the handle it acts through. Its errors wrap ErrAccessDenied or ErrGone
// where those apply.
type ProcessControl interface {
	Suspend(ProcID) error
	Resume(ProcID) error
	Terminate(ProcID) error
}

// ErrAccessDenied: the process exists but we may not act on it (an elevated
// or protected process seen from a non-elevated daemon).
var ErrAccessDenied = errors.New("sysapi: access denied")

// ErrGone: the process the ProcID named no longer runs, or its PID now
// names another process (the creation time differs).
var ErrGone = errors.New("sysapi: process gone or pid reused")
