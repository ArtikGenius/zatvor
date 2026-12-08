package server

import (
	"errors"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

func TestProcOpsOwnUserOnly(t *testing.T) {
	c := Client{Owner: "S-1-5-21-9-1001:0000000000001234", SID: "S-1-5-21-9-1001", Session: 2, Full: true}
	own := TargetInfo{SID: "S-1-5-21-9-1001", Session: 2}
	if err := CheckTarget(c, own); err != nil {
		t.Fatalf("own process refused: %v", err)
	}
	if err := CheckTarget(c, TargetInfo{SID: "s-1-5-21-9-1001", Session: 2}); err != nil {
		t.Fatalf("SID case differs: %v", err)
	}
	for name, ti := range map[string]TargetInfo{
		"other SID":       {SID: "S-1-5-21-9-1002", Session: 2},
		"other session":   {SID: own.SID, Session: 3},
		"session 0":       {SID: own.SID, Session: 0},
		"SYSTEM":          {SID: "S-1-5-18", Session: 2},
		"LocalService":    {SID: "S-1-5-19", Session: 2},
		"NetworkService":  {SID: "S-1-5-20", Session: 2},
		"no SID":          {SID: "", Session: 2},
		"SID prefix only": {SID: "S-1-5-21-9-100", Session: 2},
	} {
		if err := CheckTarget(c, ti); !errors.Is(err, ErrNotOwned) {
			t.Errorf("%s: err = %v, want ErrNotOwned", name, err)
		}
	}
	// A client in session 0 (a service) acts on nothing.
	svc := Client{SID: "S-1-5-21-9-1001", Session: 0, Full: true}
	if err := CheckTarget(svc, TargetInfo{SID: svc.SID, Session: 0}); !errors.Is(err, ErrNotOwned) {
		t.Errorf("session 0 client: %v", err)
	}
	// A client with no SID acts on nothing.
	if err := CheckTarget(Client{Session: 2}, TargetInfo{SID: "", Session: 2}); !errors.Is(err, ErrNotOwned) {
		t.Errorf("empty SIDs: %v", err)
	}
	if err := CheckTarget(c, TargetInfo{SID: own.SID, Session: 2, Protected: true}); !errors.Is(err, sysapi.ErrAccessDenied) {
		t.Errorf("protected: %v", err)
	}
}

// TestProcOpsIntegrityUpToHigh: zatvord (medium) may act on its user's own
// elevated (high) app, but never on a process at System integrity or above.
func TestProcOpsIntegrityUpToHigh(t *testing.T) {
	c := Client{Owner: "S-1-5-21-9-1001:0000000000001234", SID: "S-1-5-21-9-1001", Session: 2, Full: true}
	for _, il := range []uint32{IntegrityLow, IntegrityMedium, IntegrityMedium + 0x100, IntegrityHigh} {
		if err := CheckTarget(c, TargetInfo{SID: c.SID, Session: 2, Integrity: il}); err != nil {
			t.Errorf("integrity %#x refused: %v", il, err)
		}
	}
	for _, il := range []uint32{IntegrityHigh + 1, IntegritySystem, 0x5000} {
		if err := CheckTarget(c, TargetInfo{SID: c.SID, Session: 2, Integrity: il}); !errors.Is(err, sysapi.ErrAccessDenied) {
			t.Errorf("integrity %#x: %v, want ErrAccessDenied", il, err)
		}
	}
}
