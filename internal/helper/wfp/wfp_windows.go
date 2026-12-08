//go:build windows

package wfp

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

// WFP error codes we tolerate.
const (
	errFilterNotFound   = syscall.Errno(0x80320003) // FWP_E_FILTER_NOT_FOUND
	errProviderNotFound = syscall.Errno(0x80320005) // FWP_E_PROVIDER_NOT_FOUND
	errSublayerNotFound = syscall.Errno(0x80320007) // FWP_E_SUBLAYER_NOT_FOUND
	errAlreadyExists    = syscall.Errno(0x80320009) // FWP_E_ALREADY_EXISTS
)

var layerOf = map[rules.Layer]wf.LayerID{
	rules.LayerConnect4: wf.LayerALEAuthConnectV4,
	rules.LayerConnect6: wf.LayerALEAuthConnectV6,
	rules.LayerAccept4:  wf.LayerALEAuthRecvAcceptV4,
	rules.LayerAccept6:  wf.LayerALEAuthRecvAcceptV6,
}

// ourLayers are the only layers our filters live in.
var ourLayers = []wf.LayerID{
	wf.LayerALEAuthConnectV4, wf.LayerALEAuthConnectV6,
	wf.LayerALEAuthRecvAcceptV4, wf.LayerALEAuthRecvAcceptV6,
}

// Engine is a non-dynamic WFP session: what it adds outlives it.
type Engine struct {
	// Logf, if set, receives what Apply skips. Set it before the first Apply.
	Logf func(string, ...any)

	mu      sync.Mutex
	s       *wf.Session
	h       windows.Handle  // s's engine handle, for transactions and enumeration
	skipped map[string]bool // what the last Apply skipped (see noteSkipped)
}

// Open opens a non-dynamic session and adds our provider and sublayer
// (weight 0xFFFF) if they are missing. Both are non-persistent.
func Open() (*Engine, error) {
	e := &Engine{}
	if err := e.open(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Engine) open() error {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return errors.New("wfp: only 64-bit Windows is supported")
	}
	s, err := wf.New(&wf.Options{
		Name:        "Zatvor",
		Description: "Zatvor per-app network blocks",
		Dynamic:     false, // objects outlive the session (and the helper)
	})
	if err != nil {
		return fmt.Errorf("wfp: open session: %w", err)
	}
	h, err := sessionHandle(s)
	if err != nil {
		s.Close()
		return err
	}
	e.s, e.h = s, h
	if err := e.ensure(); err != nil {
		e.closeSession()
		return err
	}
	return nil
}

// sessionHandle reads the engine handle of s. wf does not export it nor
// transactions; the layout is checked so a wf update that changes it fails
// here instead of corrupting memory.
func sessionHandle(s *wf.Session) (windows.Handle, error) {
	f, ok := reflect.TypeOf(wf.Session{}).FieldByName("handle")
	if !ok || f.Offset != 0 || f.Type != reflect.TypeOf(windows.Handle(0)) {
		return 0, errors.New("wfp: unexpected wf.Session layout")
	}
	h := *(*windows.Handle)(unsafe.Pointer(s))
	if h == 0 {
		return 0, errors.New("wfp: session has no engine handle")
	}
	return h, nil
}

func (e *Engine) closeSession() {
	if e.s != nil {
		_ = e.s.Close()
	}
	e.s, e.h = nil, 0
}

// Close closes the session. Filters stay.
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closeSession()
}

// ensure adds our provider and sublayer if they are missing.
func (e *Engine) ensure() error {
	ps, err := e.s.Providers()
	if err != nil {
		return fmt.Errorf("wfp: list providers: %w", err)
	}
	if !hasProvider(ps) {
		err := e.s.AddProvider(&wf.Provider{
			ID:          wf.ProviderID(ProviderID),
			Name:        "Zatvor",
			Description: "Zatvor per-app network blocks",
		})
		if err != nil && !errors.Is(err, errAlreadyExists) {
			return fmt.Errorf("wfp: add provider: %w", err)
		}
	}
	sls, err := e.s.Sublayers(wf.ProviderID(ProviderID))
	if err != nil {
		return fmt.Errorf("wfp: list sublayers: %w", err)
	}
	for _, sl := range sls {
		if sl.ID == wf.SublayerID(SublayerID) {
			return nil
		}
	}
	err = e.s.AddSublayer(&wf.Sublayer{
		ID:          wf.SublayerID(SublayerID),
		Name:        "Zatvor",
		Description: "Zatvor per-app network blocks",
		Provider:    wf.ProviderID(ProviderID),
		Weight:      SublayerWeight,
	})
	if err != nil && !errors.Is(err, errAlreadyExists) {
		return fmt.Errorf("wfp: add sublayer: %w", err)
	}
	return nil
}

func hasProvider(ps []*wf.Provider) bool {
	for _, p := range ps {
		if p.ID == wf.ProviderID(ProviderID) {
			return true
		}
	}
	return false
}

func (e *Engine) logf(format string, a ...any) {
	if e.Logf != nil {
		e.Logf(format, a...)
	}
}

// Apply makes our provider's filters exactly rs, in one transaction: it
// adds the filter of every rule whose filter is missing and deletes every
// filter of our provider that no rule of rs has. A rule whose executable has
// no app ID (the file does not exist) or whose SID is invalid is skipped and
// logged; it never fails the set, and a filter it already has is kept.
//
// If the session broke (for example the filtering engine restarted), Apply
// reopens it once and tries again.
func (e *Engine) Apply(rs []rules.Rule) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.apply(rs)
	if err == nil {
		return nil
	}
	e.logf("wfp: apply failed, reopening the session: %v", err)
	e.closeSession()
	if oerr := e.open(); oerr != nil {
		return fmt.Errorf("%w; reopening: %v", err, oerr)
	}
	return e.apply(rs)
}

func (e *Engine) apply(rs []rules.Rule) error {
	if e.s == nil {
		return errors.New("wfp: session closed")
	}
	if err := e.ensure(); err != nil {
		return err
	}
	// Resolve the conditions of the filters to add before the transaction
	// (app IDs touch the file system); the plan made in the transaction is
	// the one applied, and anything it adds beyond this is resolved there.
	conds := e.newConds()
	have, err := e.ourFilterIDs()
	if err != nil {
		return err
	}
	add, _ := plan(have, rs)
	for _, r := range add {
		conds.of(r)
	}
	err = e.txn(func() error {
		have, err := e.ourFilterIDs()
		if err != nil {
			return err
		}
		add, del := plan(have, rs)
		for _, id := range del {
			if err := e.s.DeleteRule(wf.RuleID(id)); err != nil && !errors.Is(err, errFilterNotFound) {
				return fmt.Errorf("wfp: delete filter %s: %w", id, err)
			}
		}
		for _, r := range add {
			c := conds.of(r)
			if c == nil {
				continue // skipped and logged
			}
			if err := e.s.AddRule(toWF(r, c)); err != nil {
				return fmt.Errorf("wfp: add filter %s: %w", FilterID(r), err)
			}
		}
		return nil
	})
	if err == nil {
		e.noteSkipped(conds)
	}
	return err
}

func (e *Engine) ourFilterIDs() ([]GUID, error) {
	fs, err := e.ourFilters()
	if err != nil {
		return nil, err
	}
	ids := make([]GUID, len(fs))
	for i, f := range fs {
		ids[i] = f.ID
	}
	return ids, nil
}

// condSet resolves, once per Apply, the conditions shared by the filters of
// a path and SID: the app ID of the path and the user condition of the SID.
type condSet struct {
	app  map[string]*wf.Match // lower-case path -> app ID match; nil if skipped
	user map[string]*wf.Match // SID -> user match; nil if skipped
	why  map[string]string    // skipped path or "sid:"+SID -> reason
}

func (e *Engine) newConds() *condSet {
	return &condSet{app: map[string]*wf.Match{}, user: map[string]*wf.Match{}, why: map[string]string{}}
}

// of returns the conditions shared by every filter of r, or nil if r is
// skipped (its executable has no app ID, or its SID is invalid).
func (c *condSet) of(r rules.Rule) []*wf.Match {
	k := strings.ToLower(r.Path)
	a, done := c.app[k]
	if !done {
		id, err := wf.AppID(r.Path)
		if err != nil {
			c.why[r.Path] = "no app ID: " + err.Error()
		} else {
			a = &wf.Match{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: id}
		}
		c.app[k] = a
	}
	u, done := c.user[r.SID]
	if !done {
		m, err := userMatch(r.SID)
		if err != nil {
			c.why["sid:"+r.SID] = err.Error()
		}
		u = m
		c.user[r.SID] = u
	}
	if a == nil || u == nil {
		return nil
	}
	return []*wf.Match{a, u}
}

// noteSkipped logs what this Apply skipped that the previous one did not,
// so a missing executable is logged once, not on every Apply.
func (e *Engine) noteSkipped(c *condSet) {
	for k, why := range c.why {
		if !e.skipped[k] {
			if strings.HasPrefix(k, "sid:") {
				e.logf("wfp: skipping the rules of an owner: %s", why)
			} else {
				e.logf("wfp: skipping %s: %s", k, why)
			}
		}
	}
	e.skipped = map[string]bool{}
	for k := range c.why {
		e.skipped[k] = true
	}
}

// userMatch is the FWPM_CONDITION_ALE_USER_ID condition for sid.
func userMatch(sid string) (*wf.Match, error) {
	sddl, err := UserSDDL(sid)
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("wfp: user security descriptor: %w", err)
	}
	return &wf.Match{Field: wf.FieldALEUserID, Op: wf.MatchTypeEqual, Value: sd}, nil
}

// toWF builds the filter of r. Blocks are hard (FWPM_FILTER_FLAG_CLEAR_ACTION_RIGHT):
// no lower sublayer can override them. Permits are soft: a block of any
// other sublayer still applies.
func toWF(r rules.Rule, shared []*wf.Match) *wf.Rule {
	ms := append([]*wf.Match{}, shared...)
	if r.Loopback {
		ms = append(ms, &wf.Match{Field: wf.FieldIPRemoteAddress, Op: wf.MatchTypeEqual, Value: loopbackOf(r.Layer)})
	}
	if r.Port != 0 {
		ms = append(ms, &wf.Match{Field: wf.FieldIPRemotePort, Op: wf.MatchTypeEqual, Value: r.Port})
	}
	w := &wf.Rule{
		ID:         wf.RuleID(FilterID(r)),
		Name:       "Zatvor " + ruleName(r),
		Layer:      layerOf[r.Layer],
		Sublayer:   wf.SublayerID(SublayerID),
		Weight:     r.Weight,
		Conditions: ms,
		Action:     wf.ActionBlock,
		HardAction: true,
		Provider:   wf.ProviderID(ProviderID),
		Persistent: false, // gone on reboot
	}
	if r.Action == rules.ActionPermit {
		w.Action, w.HardAction = wf.ActionPermit, false
	}
	return w
}

// loopbackOf is the loopback prefix of the address family of layer l.
//
// Loopback is matched by the remote address, not by
// FWP_CONDITION_FLAG_IS_LOOPBACK: Windows sets that flag for traffic to any
// of the host's own addresses (its LAN address too), and a rule's loopback
// exemption is meant for 127.0.0.0/8 and ::1 only.
func loopbackOf(l rules.Layer) netip.Prefix {
	if l == rules.LayerConnect6 || l == rules.LayerAccept6 {
		return netip.MustParsePrefix("::1/128")
	}
	return netip.MustParsePrefix("127.0.0.0/8")
}

func ruleName(r rules.Rule) string {
	switch {
	case r.Action == rules.ActionPermit:
		return "permit loopback"
	case r.Port != 0:
		return fmt.Sprintf("deny loopback port %d", r.Port)
	}
	return "block"
}

// Cleanup deletes every filter of our provider, then our sublayer, then the
// provider, in one transaction. Objects of other providers are never touched.
func (e *Engine) Cleanup() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.s == nil {
		return errors.New("wfp: session closed")
	}
	return e.txn(func() error {
		all, err := e.allFilters()
		if err != nil {
			return err
		}
		for _, f := range all {
			if f.Provider != ProviderID {
				continue
			}
			if err := e.s.DeleteRule(wf.RuleID(f.ID)); err != nil && !errors.Is(err, errFilterNotFound) {
				return fmt.Errorf("wfp: delete filter %s: %w", f.ID, err)
			}
		}
		if err := e.s.DeleteSublayer(wf.SublayerID(SublayerID)); err != nil && !errors.Is(err, errSublayerNotFound) {
			return fmt.Errorf("wfp: delete sublayer: %w", err)
		}
		if err := e.s.DeleteProvider(wf.ProviderID(ProviderID)); err != nil && !errors.Is(err, errProviderNotFound) {
			return fmt.Errorf("wfp: delete provider: %w", err)
		}
		return nil
	})
}

// Count returns the number of filters of our provider (for status and tests).
func (e *Engine) Count() (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.s == nil {
		return 0, errors.New("wfp: session closed")
	}
	all, err := e.allFilters()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, f := range all {
		if f.Provider == ProviderID {
			n++
		}
	}
	return n, nil
}

// --- raw fwpuclnt calls: transactions and enumeration (wf exports neither
// transactions nor provider-scoped enumeration, and its full enumeration
// fails on filters it cannot parse).

var (
	modfwpuclnt                      = windows.NewLazySystemDLL("fwpuclnt.dll")
	procFwpmTransactionBegin0        = modfwpuclnt.NewProc("FwpmTransactionBegin0")
	procFwpmTransactionCommit0       = modfwpuclnt.NewProc("FwpmTransactionCommit0")
	procFwpmTransactionAbort0        = modfwpuclnt.NewProc("FwpmTransactionAbort0")
	procFwpmFilterCreateEnumHandle0  = modfwpuclnt.NewProc("FwpmFilterCreateEnumHandle0")
	procFwpmFilterEnum0              = modfwpuclnt.NewProc("FwpmFilterEnum0")
	procFwpmFilterDestroyEnumHandle0 = modfwpuclnt.NewProc("FwpmFilterDestroyEnumHandle0")
	procFwpmFreeMemory0              = modfwpuclnt.NewProc("FwpmFreeMemory0")
)

func fwpCall(p *windows.LazyProc, args ...uintptr) error {
	if err := p.Find(); err != nil {
		return err
	}
	r, _, _ := syscall.SyscallN(p.Addr(), args...)
	if uint32(r) != 0 {
		return syscall.Errno(uint32(r))
	}
	return nil
}

// txn runs fn in one read-write transaction: it commits only if fn
// succeeds, and aborts otherwise (also on a panic).
func (e *Engine) txn(fn func() error) (err error) {
	if err := fwpCall(procFwpmTransactionBegin0, uintptr(e.h), 0); err != nil {
		return fmt.Errorf("wfp: begin transaction: %w", err)
	}
	done := false
	defer func() {
		if !done {
			_ = fwpCall(procFwpmTransactionAbort0, uintptr(e.h))
		}
	}()
	if err := fn(); err != nil {
		return err
	}
	done = true
	if err := fwpCall(procFwpmTransactionCommit0, uintptr(e.h)); err != nil {
		_ = fwpCall(procFwpmTransactionAbort0, uintptr(e.h))
		return fmt.Errorf("wfp: commit: %w", err)
	}
	return nil
}

// fwpmFilterEnumTemplate0 is FWPM_FILTER_ENUM_TEMPLATE0 (64-bit layout).
type fwpmFilterEnumTemplate0 struct {
	ProviderKey             *windows.GUID
	LayerKey                windows.GUID
	EnumType                uint32
	Flags                   uint32
	ProviderContextTemplate uintptr
	NumFilterConditions     uint32
	FilterCondition         uintptr
	ActionMask              uint32
	CalloutKey              *windows.GUID
}

// fwpmFilter0Head is the head of FWPM_FILTER0 (64-bit layout), up to the
// conditions; nothing after them is read.
type fwpmFilter0Head struct {
	FilterKey           windows.GUID
	Name                *uint16
	Description         *uint16
	Flags               uint32
	ProviderKey         *windows.GUID
	ProviderDataSize    uint32
	ProviderData        *byte
	LayerKey            windows.GUID
	SublayerKey         windows.GUID
	WeightType          uint32
	WeightValue         unsafe.Pointer
	NumFilterConditions uint32
	FilterConditions    *fwpmFilterCondition0
}

// fwpmFilterCondition0 is FWPM_FILTER_CONDITION0 (64-bit layout).
type fwpmFilterCondition0 struct {
	FieldKey  windows.GUID
	MatchType uint32
	ValueType uint32
	Value     unsafe.Pointer
}

type fwpByteBlob struct {
	Size uint32
	Data *byte
}

const (
	fwpFilterEnumOverlapping  = 1  // FWP_FILTER_ENUM_OVERLAPPING
	fwpSecurityDescriptorType = 14 // FWP_SECURITY_DESCRIPTOR_TYPE
)

// filterInfo is what we read of one filter.
type filterInfo struct {
	ID       GUID
	Provider GUID // zero if none
	Layer    windows.GUID
	Sublayer windows.GUID
	Conds    []condInfo
}

type condInfo struct {
	Field windows.GUID
	Match uint32
	SDDL  string // for a security descriptor value
}

// ourFilters lists our provider's filters in our layers.
func (e *Engine) ourFilters() ([]filterInfo, error) {
	var out []filterInfo
	pk := windows.GUID(ProviderID)
	for _, l := range ourLayers {
		t := &fwpmFilterEnumTemplate0{
			ProviderKey: &pk,
			LayerKey:    windows.GUID(l),
			EnumType:    fwpFilterEnumOverlapping,
			ActionMask:  0xFFFFFFFF,
		}
		fs, err := e.enumFilters(t)
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			if f.Provider == ProviderID { // the template should ensure it; check anyway
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// allFilters lists every filter on the system.
func (e *Engine) allFilters() ([]filterInfo, error) { return e.enumFilters(nil) }

func (e *Engine) enumFilters(t *fwpmFilterEnumTemplate0) ([]filterInfo, error) {
	var enum windows.Handle
	err := fwpCall(procFwpmFilterCreateEnumHandle0, uintptr(e.h), uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(&enum)))
	runtime.KeepAlive(t)
	if err != nil {
		return nil, fmt.Errorf("wfp: enumerate filters: %w", err)
	}
	defer fwpCall(procFwpmFilterDestroyEnumHandle0, uintptr(e.h), uintptr(enum))
	var out []filterInfo
	for {
		var entries **fwpmFilter0Head
		var n uint32
		if err := fwpCall(procFwpmFilterEnum0, uintptr(e.h), uintptr(enum), 100,
			uintptr(unsafe.Pointer(&entries)), uintptr(unsafe.Pointer(&n))); err != nil {
			return nil, fmt.Errorf("wfp: enumerate filters: %w", err)
		}
		if n == 0 || entries == nil {
			return out, nil
		}
		for _, f := range unsafe.Slice(entries, n) {
			out = append(out, readFilter(f))
		}
		_ = fwpCall(procFwpmFreeMemory0, uintptr(unsafe.Pointer(&entries)))
	}
}

// readFilter copies what we need out of WFP-owned memory.
func readFilter(f *fwpmFilter0Head) filterInfo {
	fi := filterInfo{ID: GUID(f.FilterKey), Layer: f.LayerKey, Sublayer: f.SublayerKey}
	if f.ProviderKey != nil {
		fi.Provider = GUID(*f.ProviderKey)
	}
	if f.FilterConditions == nil {
		return fi
	}
	for _, c := range unsafe.Slice(f.FilterConditions, f.NumFilterConditions) {
		ci := condInfo{Field: c.FieldKey, Match: c.MatchType}
		if c.ValueType == fwpSecurityDescriptorType && c.Value != nil {
			bb := (*fwpByteBlob)(c.Value)
			if bb.Data != nil && bb.Size > 0 {
				raw := append([]byte(nil), unsafe.Slice(bb.Data, bb.Size)...)
				sd := (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&raw[0]))
				ci.SDDL = sd.String()
			}
		}
		fi.Conds = append(fi.Conds, ci)
	}
	return fi
}
