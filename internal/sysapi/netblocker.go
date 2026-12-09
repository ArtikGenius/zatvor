package sysapi

import (
	"context"
	"errors"
	"time"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

// BlockRule is one group's desired network block (the helper wire form).
type BlockRule = rules.GroupBlock

// Helper states (HelperStatus.State). The UI keeps a text for each in both
// languages.
const (
	StatusOK      = "ok"      // connected, hello accepted
	StatusAbsent  = "absent"  // no helper to talk to (not installed, or safe mode)
	StatusStopped = "stopped" // the connection was lost; reconnecting
	StatusVersion = "version" // the helper speaks another protocol version
	StatusError   = "error"   // something else; Reason says what
)

// Helper reasons (HelperStatus.Reason), a short code the UI also has texts for.
const (
	ReasonSafeMode        = "safe_mode"        // safe mode: nothing is installed or changed
	ReasonUntrustedServer = "untrusted_server" // the pipe server does not run as LocalSystem
	ReasonDialFailed      = "dial_failed"      // the pipe exists but cannot be opened
	ReasonHandshake       = "handshake"        // hello failed or answered nonsense
	ReasonReplay          = "replay_failed"    // the helper refused the replayed block set
)

// HelperStatus is the state of the privileged helper as zatvord sees it.
type HelperStatus struct {
	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	Version string    `json:"version,omitempty"` // the helper's version, when known
	Since   time.Time `json:"since"`
}

// ErrHelperUnavailable: the helper cannot be reached now (absent, stopped,
// wrong version, untrusted). The caller falls back to what it can do alone.
var ErrHelperUnavailable = errors.New("sysapi: the helper is unavailable")

// NetBlocker is the per-app network blocking of the privileged helper.
type NetBlocker interface {
	// SetBlocks replaces this user's whole desired set; it returns only
	// after the helper confirmed it (or with an error).
	SetBlocks(ctx context.Context, bs []BlockRule) error
	// ResetConns resets the established non-loopback TCP connections of
	// pids and returns those it could not fully reset (an IPv6 connection
	// has no reset): a block does not cover them yet.
	ResetConns(ctx context.Context, pids []int) (unreset []int, err error)
	// Elevated is the ProcessControl for processes we cannot open
	// ourselves.
	Elevated() ProcessControl
	Status() HelperStatus
}

// BlockReader is a NetBlocker that can read back the blocks the helper
// holds for this user now. Blocks outlive zatvord (D4), so a daemon that
// starts after a crash reads them before it sends a set of its own: a
// group the helper still holds cut stays cut until a fresh ok verdict.
type BlockReader interface {
	HeldBlocks(ctx context.Context) ([]BlockRule, error)
}
