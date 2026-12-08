package server

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// ErrNotOwned: the process does not run as the client's user in the
// client's session, or runs as a service account or in session 0.
var ErrNotOwned = errors.New("helper: process is not the caller's")

// Mandatory integrity levels (the RID of the token's integrity label).
const (
	IntegrityLow    = 0x1000
	IntegrityMedium = 0x2000
	IntegrityHigh   = 0x3000
	IntegritySystem = 0x4000
)

// TargetInfo is what the helper reads from a target process's token.
type TargetInfo struct {
	SID       string // token user SID
	Session   uint32 // Windows session id
	Protected bool   // a protected process (PP/PPL)
	Integrity uint32 // integrity level RID
}

// serviceSIDs are LocalSystem, LocalService and NetworkService.
var serviceSIDs = map[string]bool{"S-1-5-18": true, "S-1-5-19": true, "S-1-5-20": true}

// CheckTarget decides whether a client may act on a process (R3.8): only
// on a process of the client's own user SID and session, never in session
// 0, never one running as SYSTEM, LocalService or NetworkService, and never
// a protected process or one above High integrity (sysapi.ErrAccessDenied).
// High is allowed: zatvord runs at Medium and must reach its user's own
// elevated apps (R3.8); System and above never.
func CheckTarget(c Client, t TargetInfo) error {
	switch {
	case t.SID == "" || serviceSIDs[strings.ToUpper(t.SID)]:
		return fmt.Errorf("%w: runs as a service account", ErrNotOwned)
	case t.Session == 0:
		return fmt.Errorf("%w: runs in session 0", ErrNotOwned)
	case c.SID == "" || !strings.EqualFold(t.SID, c.SID):
		return fmt.Errorf("%w: runs as another user", ErrNotOwned)
	case t.Session != c.Session:
		return fmt.Errorf("%w: runs in another session", ErrNotOwned)
	case t.Protected:
		return fmt.Errorf("protected process: %w", sysapi.ErrAccessDenied)
	case t.Integrity > IntegrityHigh:
		return fmt.Errorf("integrity level %#x is above High: %w", t.Integrity, sysapi.ErrAccessDenied)
	}
	return nil
}
