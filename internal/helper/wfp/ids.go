// Package wfp applies the helper's per-app block rules (internal/helper/rules)
// as Windows Filtering Platform filters.
//
// Every object it creates belongs to one provider and one sublayer, whose
// fixed GUIDs are below; it never deletes or changes anything else. Filters
// are added non-persistent in a non-dynamic session, so they outlive the
// helper process but not a reboot (or a restart of the filtering engine).
// A rule has one filter per app ID of its executable (8.3 and long forms);
// the GUID of each filter is derived from the rule key and the app ID
// (FilterID), so the set on the system is diffed against the wanted set by
// GUID alone. Each filter carries its rule key as provider data, so the
// filters of a rule whose executable is gone can be kept.
//
// This file is the pure part and builds everywhere.
package wfp

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

// ErrUnsupported is returned by everything on systems without WFP.
var ErrUnsupported = errors.New("wfp: not supported on this OS")

// GUID has the layout of windows.GUID, on every OS.
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

func (g GUID) String() string {
	return fmt.Sprintf("{%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x}",
		g.Data1, g.Data2, g.Data3, g.Data4[0], g.Data4[1],
		g.Data4[2], g.Data4[3], g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7])
}

// Fixed identities of Zatvor's WFP objects, generated once. Never change
// them: --cleanup of an older install must find the objects of a newer one.
var (
	// ProviderID is {5a7a7f0e-2ef6-40af-9059-38fa45889436}.
	ProviderID = GUID{0x5a7a7f0e, 0x2ef6, 0x40af, [8]byte{0x90, 0x59, 0x38, 0xfa, 0x45, 0x88, 0x94, 0x36}}
	// SublayerID is {5a7a7f0e-ba5b-4762-b3e4-ac8a375541d6}.
	SublayerID = GUID{0x5a7a7f0e, 0xba5b, 0x4762, [8]byte{0xb3, 0xe4, 0xac, 0x8a, 0x37, 0x55, 0x41, 0xd6}}
)

// SublayerWeight is the highest sublayer weight: ours is evaluated first.
const SublayerWeight = 0xFFFF

// FilterID is the GUID of the filter of r under the app ID app: the first
// 16 bytes of sha256(key, NUL, app), stored as a version-4-style random GUID.
func FilterID(r rules.Rule, app string) GUID {
	h := sha256.New()
	h.Write([]byte(r.Key))
	h.Write([]byte{0})
	h.Write([]byte(app))
	var b [16]byte
	copy(b[:], h.Sum(nil))
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	g := GUID{
		Data1: binary.BigEndian.Uint32(b[0:4]),
		Data2: binary.BigEndian.Uint16(b[4:6]),
		Data3: binary.BigEndian.Uint16(b[6:8]),
	}
	copy(g.Data4[:], b[8:])
	return g
}

// sidRE is the string form of a SID with at least one sub-authority.
var sidRE = regexp.MustCompile(`^S-1-[0-9]{1,15}(-[0-9]{1,10}){1,15}$`)

// UserSDDL is the security descriptor of the FWPM_CONDITION_ALE_USER_ID
// condition of every filter: WFP matches it by an access check of the
// connecting process's token for FWP_ACTRL_MATCH_FILTER (CC), so the filter
// applies only to processes of the user sid (ruling R3-1).
//
// The two extra ACEs (ALL APPLICATION PACKAGES, ALL RESTRICTED APPLICATION
// PACKAGES) do not widen it to other users: for an AppContainer token the
// access check needs both the user pass (only sid's ACE can grant) and the
// package pass, and a normal token never holds those SIDs. Without them the
// user's own AppContainer processes would not match and not be blocked.
func UserSDDL(sid string) (string, error) {
	if len(sid) > 184 || !sidRE.MatchString(sid) {
		return "", errors.New("wfp: invalid user SID")
	}
	return "O:SYG:SYD:(A;;CCRC;;;" + sid + ")(A;;CCRC;;;AC)(A;;CCRC;;;S-1-15-2-2)", nil
}

// wantFilter is one filter Apply wants: rule Rule under app ID App.
type wantFilter struct {
	ID   GUID
	Rule rules.Rule
	App  string
}

// haveFilter is one filter of our provider on the system.
type haveFilter struct {
	ID      GUID
	RuleKey string // its provider data
}

// plan returns the filters of want to add (not in have) and the filters of
// have to delete (not in want, and not of a rule whose key is in keep). Both
// are free of duplicates.
func plan(have []haveFilter, want []wantFilter, keep map[string]bool) (add []wantFilter, del []GUID) {
	haveSet := make(map[GUID]bool, len(have))
	for _, h := range have {
		haveSet[h.ID] = true
	}
	wantSet := make(map[GUID]bool, len(want))
	for _, w := range want {
		if wantSet[w.ID] {
			continue
		}
		wantSet[w.ID] = true
		if !haveSet[w.ID] {
			add = append(add, w)
		}
	}
	deleted := map[GUID]bool{}
	for _, h := range have {
		if !wantSet[h.ID] && !deleted[h.ID] && !(h.RuleKey != "" && keep[h.RuleKey]) {
			deleted[h.ID] = true
			del = append(del, h.ID)
		}
	}
	return add, del
}

// driveTail is p without its drive ("C:"), if p is a plain drive path.
func driveTail(p string) (string, bool) {
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return "", false
	}
	c := p[0] | 0x20
	if c < 'a' || c > 'z' {
		return "", false
	}
	return strings.ReplaceAll(p[2:], "/", `\`), true
}

// devicePrefix is the device path of the volume of long, read off id (the
// app ID of long): id minus the tail of long, compared without case; lower
// reports whether id is all lower case (then constructed app IDs are too).
// It is "" if id does not end with that tail (a junction, a subst drive, a
// case mapping we do not know); then no app ID is constructed.
func devicePrefix(long, id string) (dev string, lower bool) {
	tail, ok := driveTail(long)
	if !ok || len(id) <= len(tail) {
		return "", false
	}
	cut := len(id) - len(tail)
	if !strings.EqualFold(id[cut:], tail) || !strings.HasPrefix(strings.ToLower(id), `\device\`) {
		return "", false
	}
	return id[:cut], id == strings.ToLower(id)
}
