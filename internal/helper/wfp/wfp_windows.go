//go:build windows

package wfp

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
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

	mu     sync.Mutex
	s      *wf.Session
	h      windows.Handle    // s's engine handle, for transactions and enumeration
	logged map[string]string // what the last Apply logged per path (see note)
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

// Apply makes our provider's filters exactly the filters of rs, in one
// transaction: it adds every missing filter and deletes every filter of our
// provider that rs does not want. Each rule has one filter per app ID of its
// path (appIDs). A rule whose executable does not exist is skipped and
// logged, never fails the set, and the filters it already has are kept; any
// other failure to resolve an app ID fails Apply (fail closed: the caller
// keeps its old state and falls back to freezing).
//
// If the session broke (for example the filtering engine restarted), Apply
// reopens it once and tries again.
func (e *Engine) Apply(rs []rules.Rule) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.apply(rs)
	if err == nil || errors.Is(err, errResolve) {
		return err
	}
	e.logf("wfp: apply failed, reopening the session: %v", err)
	e.closeSession()
	if oerr := e.open(); oerr != nil {
		return fmt.Errorf("%w; reopening: %v", err, oerr)
	}
	return e.apply(rs)
}

// errResolve marks an Apply that failed before touching WFP (an app ID or
// path could not be resolved); reopening the session would not help.
var errResolve = errors.New("wfp: resolve")

func (e *Engine) apply(rs []rules.Rule) error {
	if e.s == nil {
		return errors.New("wfp: session closed")
	}
	// Resolve app IDs and user conditions before the transaction: they
	// touch the file system.
	res, err := e.resolve(rs)
	if err != nil {
		return err
	}
	if err := e.ensure(); err != nil {
		return err
	}
	err = e.txn(func() error {
		fs, err := e.ourFilters(false)
		if err != nil {
			return err
		}
		have := make([]haveFilter, len(fs))
		for i, f := range fs {
			have[i] = haveFilter{ID: f.ID, RuleKey: f.RuleKey}
		}
		add, del := plan(have, res.want, res.keep)
		for _, id := range del {
			if err := e.s.DeleteRule(wf.RuleID(id)); err != nil && !errors.Is(err, errFilterNotFound) {
				return fmt.Errorf("wfp: delete filter %s: %w", id, err)
			}
		}
		for _, w := range add {
			if err := e.s.AddRule(toWF(w, res.user[w.Rule.SID])); err != nil {
				return fmt.Errorf("wfp: add filter %s: %w", w.ID, err)
			}
		}
		return nil
	})
	if err == nil {
		e.note(res)
	}
	return err
}

// resolved is what one Apply resolved before its transaction.
type resolved struct {
	want []wantFilter
	keep map[string]bool      // keys of skipped rules: their filters stay
	user map[string]*wf.Match // SID -> user condition
	apps map[string][]string  // path as given -> its app IDs (for the log)
	why  map[string]string    // skipped path or "sid:"+SID -> reason
}

func (e *Engine) resolve(rs []rules.Rule) (*resolved, error) {
	res := &resolved{keep: map[string]bool{}, user: map[string]*wf.Match{}, apps: map[string][]string{}, why: map[string]string{}}
	appsOf := map[string][]string{} // lower-case path -> app IDs; nil if skipped
	for _, r := range rs {
		k := strings.ToLower(r.Path)
		ids, done := appsOf[k]
		if !done {
			var err error
			ids, err = appIDs(r.Path)
			switch {
			case errors.Is(err, errNoFile):
				res.why[r.Path] = err.Error()
			case err != nil:
				return nil, fmt.Errorf("%w: app ID of %s: %v", errResolve, r.Path, err)
			default:
				res.apps[r.Path] = ids
			}
			appsOf[k] = ids
		}
		u, done := res.user[r.SID]
		if !done {
			m, err := userMatch(r.SID)
			if err != nil {
				res.why["sid:"+r.SID] = err.Error()
			}
			u = m
			res.user[r.SID] = u
		}
		if ids == nil || u == nil {
			res.keep[r.Key] = true
			continue
		}
		for _, id := range ids {
			res.want = append(res.want, wantFilter{ID: FilterID(r, id), Rule: r, App: id})
		}
	}
	return res, nil
}

// note logs what this Apply skipped and the app IDs of paths that the
// previous Apply did not log the same way, so the log says once, not on
// every Apply, what WFP matches a path by.
func (e *Engine) note(res *resolved) {
	logged := map[string]string{}
	for k, why := range res.why {
		logged[k] = "skip " + why
		if e.logged[k] == logged[k] {
			continue
		}
		if strings.HasPrefix(k, "sid:") {
			e.logf("wfp: skipping the rules of an owner: %s", why)
		} else {
			e.logf("wfp: skipping %s: %s", k, why)
		}
	}
	for p, ids := range res.apps {
		logged[p] = strings.Join(ids, "|")
		if e.logged[p] != logged[p] {
			e.logf("wfp: %s matches app IDs %q", p, ids)
		}
	}
	e.logged = logged
}

// errNoFile is the error of appIDs for an executable that does not exist.
var errNoFile = errors.New("no such executable")

// appIDs returns the ALE app IDs a process started from path may carry
// (ruling R4-1). The kernel takes a process's app ID from its image name as
// the process was started, 8.3 components included, so a path is matched
// in its long form, in its short form and as given. For each form the
// app ID is FwpmGetAppIdFromFileName0's, and, because that function may
// expand 8.3 names, also the form itself put under the volume's device path
// (read off the app ID of the long form, and spelled in its case).
// Duplicates are dropped.
//
// Confirmed on CI (run 48213720768): the kernel's image name of a running
// copy is the as-launched spelling (\device\harddiskvolume3\users\
// runner~1\...\x.exe, 8.3 components included), not the long form the API
// returns for it, so a filter on the long form alone never matched.
//
// A missing file or directory gives errNoFile; any other failure is an
// error (the caller fails closed).
func appIDs(path string) ([]string, error) {
	long, err := longPathName(path)
	if err != nil {
		return nil, notFound(err)
	}
	short, err := shortPathName(long)
	if err != nil {
		return nil, notFound(err)
	}
	forms := []string{long}
	for _, f := range []string{short, path} {
		if !slices.ContainsFunc(forms, func(g string) bool { return strings.EqualFold(f, g) }) {
			forms = append(forms, f)
		}
	}
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	var dev string // the volume's device path, as the app ID of long spells it
	lower := false // whether app IDs are lower case
	for i, f := range forms {
		id, err := wf.AppID(f)
		if err != nil {
			return nil, notFound(err)
		}
		add(id)
		if i == 0 {
			dev, lower = devicePrefix(long, id)
		}
	}
	if dev != "" {
		for _, f := range forms {
			if tail, ok := driveTail(f); ok {
				if lower {
					tail = strings.ToLower(tail)
				}
				add(dev + tail)
			}
		}
	}
	return ids, nil
}

// notFound maps a missing file or directory to errNoFile.
func notFound(err error) error {
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return fmt.Errorf("%w: %v", errNoFile, err)
	}
	return err
}

// longPathName is GetLongPathNameW of p.
func longPathName(p string) (string, error) {
	return pathCall(p, windows.GetLongPathName)
}

// shortPathName is GetShortPathNameW of p (p itself where 8.3 names are off).
func shortPathName(p string) (string, error) {
	return pathCall(p, windows.GetShortPathName)
}

func pathCall(p string, fn func(*uint16, *uint16, uint32) (uint32, error)) (string, error) {
	p16, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	n := uint32(windows.MAX_PATH)
	for range 3 {
		buf := make([]uint16, n)
		r, err := fn(p16, &buf[0], n)
		if r == 0 {
			return "", err
		}
		if r < n {
			return windows.UTF16ToString(buf[:r]), nil
		}
		n = r + 1
	}
	return "", errors.New("wfp: path keeps growing")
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

// toWF builds the filter w: its rule under its app ID. Blocks are hard (FWPM_FILTER_FLAG_CLEAR_ACTION_RIGHT):
// no lower sublayer can override them. Permits are soft: a block of any
// other sublayer still applies.
func toWF(w wantFilter, user *wf.Match) *wf.Rule {
	r := w.Rule
	ms := []*wf.Match{{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: w.App}, user}
	if r.Loopback {
		ms = append(ms, &wf.Match{Field: wf.FieldIPRemoteAddress, Op: wf.MatchTypeEqual, Value: loopbackOf(r.Layer)})
	}
	if r.Port != 0 {
		ms = append(ms, &wf.Match{Field: wf.FieldIPRemotePort, Op: wf.MatchTypeEqual, Value: r.Port})
	}
	f := &wf.Rule{
		ID:           wf.RuleID(w.ID),
		Name:         "Zatvor " + ruleName(r),
		ProviderData: []byte(r.Key), // lets Apply keep the filters of a skipped rule
		Layer:        layerOf[r.Layer],
		Sublayer:     wf.SublayerID(SublayerID),
		Weight:       r.Weight,
		Conditions:   ms,
		Action:       wf.ActionBlock,
		HardAction:   true,
		Provider:     wf.ProviderID(ProviderID),
		Persistent:   false, // gone on reboot
	}
	if r.Action == rules.ActionPermit {
		f.Action, f.HardAction = wf.ActionPermit, false
	}
	return f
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

// uintptrescapes keeps pointers passed as uintptr alive and unmoved until the call returns.
//
//go:uintptrescapes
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

// fwpmFilterCondition0 is FWPM_FILTER_CONDITION0 (64-bit layout): the
// GUID, the match type, 4 bytes of padding, then FWP_CONDITION_VALUE0
// (type at 24, union at 32); 40 bytes.
type fwpmFilterCondition0 struct {
	FieldKey  windows.GUID
	MatchType uint32
	Value     fwpConditionValue0
}

// fwpConditionValue0 is FWP_CONDITION_VALUE0 (64-bit layout).
type fwpConditionValue0 struct {
	Type uint32
	Ptr  unsafe.Pointer // the union; every type we read is a pointer
}

type fwpByteBlob struct {
	Size uint32
	Data *byte
}

const (
	fwpFilterEnumOverlapping  = 1  // FWP_FILTER_ENUM_OVERLAPPING
	fwpByteBlobType           = 12 // FWP_BYTE_BLOB_TYPE
	fwpSecurityDescriptorType = 14 // FWP_SECURITY_DESCRIPTOR_TYPE
)

// filterInfo is what we read of one filter.
type filterInfo struct {
	ID       GUID
	Provider GUID   // zero if none
	RuleKey  string // our filters' provider data: the key of their rule
	Layer    windows.GUID
	Sublayer windows.GUID
	Conds    []condInfo // read only with withConds (tests)
}

type condInfo struct {
	Field windows.GUID
	Match uint32
	App   string // for a byte blob value (the app ID)
	SDDL  string // for a security descriptor value
}

// ruleKeyLen bounds the provider data read as a rule key (a hex sha256).
const ruleKeyLen = 64

// ourFilters lists our provider's filters in our layers. Only identities
// are read (filter key, provider key, provider data, layer, sublayer);
// conditions only if withConds, which only tests set.
func (e *Engine) ourFilters(withConds bool) ([]filterInfo, error) {
	var out []filterInfo
	pk := windows.GUID(ProviderID)
	for _, l := range ourLayers {
		t := &fwpmFilterEnumTemplate0{
			ProviderKey: &pk,
			LayerKey:    windows.GUID(l),
			EnumType:    fwpFilterEnumOverlapping,
			ActionMask:  0xFFFFFFFF,
		}
		fs, err := e.enumFilters(t, withConds)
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

// allFilters lists every filter on the system: identities only, never
// conditions (other providers' filters are not ours to parse).
func (e *Engine) allFilters() ([]filterInfo, error) { return e.enumFilters(nil, false) }

func (e *Engine) enumFilters(t *fwpmFilterEnumTemplate0, withConds bool) ([]filterInfo, error) {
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
		if entries == nil {
			return out, nil
		}
		for _, f := range unsafe.Slice(entries, n) {
			out = append(out, readFilter(f, withConds))
		}
		_ = fwpCall(procFwpmFreeMemory0, uintptr(unsafe.Pointer(&entries)))
		if n == 0 {
			return out, nil
		}
	}
}

// readFilter copies what we need out of WFP-owned memory.
func readFilter(f *fwpmFilter0Head, withConds bool) filterInfo {
	fi := filterInfo{ID: GUID(f.FilterKey), Layer: f.LayerKey, Sublayer: f.SublayerKey}
	if f.ProviderKey != nil {
		fi.Provider = GUID(*f.ProviderKey)
	}
	if fi.Provider == ProviderID && f.ProviderData != nil && f.ProviderDataSize > 0 && f.ProviderDataSize <= ruleKeyLen {
		fi.RuleKey = string(unsafe.Slice(f.ProviderData, f.ProviderDataSize))
	}
	if !withConds || f.FilterConditions == nil {
		return fi
	}
	for _, c := range unsafe.Slice(f.FilterConditions, f.NumFilterConditions) {
		ci := condInfo{Field: c.FieldKey, Match: c.MatchType}
		switch {
		case c.Value.Ptr == nil:
		case c.Value.Type == fwpByteBlobType:
			ci.App = blobString((*fwpByteBlob)(c.Value.Ptr))
		case c.Value.Type == fwpSecurityDescriptorType:
			bb := (*fwpByteBlob)(c.Value.Ptr)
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

// blobString reads a byte blob holding a NUL-terminated UTF-16 string.
func blobString(bb *fwpByteBlob) string {
	if bb.Data == nil || bb.Size < 2 {
		return ""
	}
	u := unsafe.Slice((*uint16)(unsafe.Pointer(bb.Data)), bb.Size/2)
	return windows.UTF16ToString(u)
}
