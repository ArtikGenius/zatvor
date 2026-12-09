//go:build systemtest && windows

package wfp

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/nettest"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

// TestDiagnoseMatch is a diagnostic. It logs, as "DIAG" lines, how the blocked copy's
// path is spelled (as given, long, short), the app ID WFP computes for each
// form, the kernel's image name of a running copy, and then, one filter at a
// time in our sublayer, which conditions actually block the copy's connect
// to the LAN listener: remote port only; port + each app ID form; port +
// the user condition (production SDDL, and the bare CC form of R3-1); port +
// app ID + user. With net-event collection on, it also logs the app ID the
// kernel reported for the port-only drop. One CI run thereby separates "the
// app ID does not match" from "the user condition does not match" from "our
// sublayer does not block at all".
//
// It fails only on setup errors and when even the port-only filter does not
// block (then nothing of ours can work).
//
// It is opt-in (ZATVOR_WFP_DIAG=1; ruling R4-2): its job, finding that the
// kernel keeps the as-launched spelling of the image path, is done.
func TestDiagnoseMatch(t *testing.T) {
	systest.Require(t)
	if os.Getenv("ZATVOR_WFP_DIAG") != "1" {
		t.Skip("diagnostic; set ZATVOR_WFP_DIAG=1 to run")
	}
	r := newRig(t)
	// newRig cleaned up our provider and sublayer; the diagnostic filters
	// need them, so add them (through the production path).
	r.e.mu.Lock()
	err := r.e.ensure()
	r.e.mu.Unlock()
	if err != nil {
		t.Fatalf("add provider and sublayer: %v", err)
	}
	diag := func(format string, a ...any) { t.Logf("DIAG "+format, a...) }

	given := r.copy
	long, lerr := longPathName(given)
	short, serr := shortPathName(given)
	diag("path as given:  %s", given)
	diag("long form:      %s (err %v)", long, lerr)
	diag("short form:     %s (err %v)", short, serr)
	forms := []struct{ name, path string }{{"given", given}, {"long", long}, {"short", short}}
	api := map[string]string{}
	for _, f := range forms {
		if f.path == "" {
			continue
		}
		id, err := wf.AppID(f.path)
		diag("wf.AppID(%s) = %q err %v\n\tblob %s", f.name, id, err, blobHex(id))
		if err == nil {
			api[f.name] = id
		}
	}
	diag("production appIDs(given) = %q", r.ids)
	native, win32 := runningImageName(t, r.copy)
	diag("running copy, QueryFullProcessImageName native: %s", native)
	diag("running copy, QueryFullProcessImageName win32:  %s", win32)
	nativeLower := strings.ToLower(native)
	for _, id := range r.ids {
		diag("production app ID %q equals the native image name (lower case): %v", id, id == nativeLower)
	}

	restoreNE := setNetEvents(t, r.e, 1)
	defer restoreNE()
	restoreAudit := auditConnectionFailures(t)
	defer restoreAudit()

	port := &wf.Match{Field: wf.FieldIPRemotePort, Op: wf.MatchTypeEqual, Value: r.lan.Port}
	app := func(id string) *wf.Match {
		if id == "" {
			return nil
		}
		return &wf.Match{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: id}
	}
	user, err := userMatch(r.sid)
	if err != nil {
		t.Fatal(err)
	}
	ccSD, err := windows.SecurityDescriptorFromString("O:SYG:SYD:(A;;CC;;;" + r.sid + ")")
	if err != nil {
		t.Fatal(err)
	}
	userCC := &wf.Match{Field: wf.FieldALEUserID, Op: wf.MatchTypeEqual, Value: ccSD}

	type dcase struct {
		name string
		ms   []*wf.Match
	}
	cases := []dcase{
		{"port only", nil},
		{"port + app(API given)", []*wf.Match{app(api["given"])}},
		{"port + app(API long)", []*wf.Match{app(api["long"])}},
		{"port + app(API short)", []*wf.Match{app(api["short"])}},
		{"port + app(native image name, lower case)", []*wf.Match{app(nativeLower)}},
		{"port + app(native image name, as is)", []*wf.Match{app(native)}},
		{"port + user(production SDDL)", []*wf.Match{user}},
		{"port + user(CC only)", []*wf.Match{userCC}},
		{"port + app(API given) + user(production)", []*wf.Match{app(api["given"]), user}},
	}
	for i, id := range r.ids {
		cases = append(cases, dcase{fmt.Sprintf("port + production app ID %d + user(production)", i), []*wf.Match{app(id), user}})
	}
	var summary []string
	portOnly := false
	for i, c := range cases {
		if len(c.ms) > 0 && c.ms[0] == nil {
			diag("%-55s skipped (no value)", c.name)
			continue
		}
		var id GUID
		id.Data1, id.Data2, id.Data3 = 0x5a7a7f0e, 0xd1a6, uint16(i)
		copy(id.Data4[:], "zatvdiag")
		rule := &wf.Rule{
			ID:         wf.RuleID(id),
			Name:       "Zatvor diagnostic " + c.name,
			Layer:      wf.LayerALEAuthConnectV4,
			Sublayer:   wf.SublayerID(SublayerID),
			Weight:     1000,
			Conditions: append([]*wf.Match{port}, c.ms...),
			Action:     wf.ActionBlock,
			HardAction: true,
			Provider:   wf.ProviderID(ProviderID),
		}
		r.e.mu.Lock()
		err := r.e.s.AddRule(rule)
		r.e.mu.Unlock()
		if err != nil {
			diag("%-55s add failed: %v", c.name, err)
			summary = append(summary, c.name+": add failed")
			continue
		}
		code, cerr := nettest.TryCurl(r.copy, r.lan.URL)
		blocked := cerr == nil && nettest.Blocked(code)
		if i == 0 {
			portOnly = blocked
			logDrops(t, r, diag)
		}
		r.e.mu.Lock()
		derr := r.e.s.DeleteRule(wf.RuleID(id))
		r.e.mu.Unlock()
		if derr != nil {
			t.Fatalf("delete diagnostic filter: %v", derr)
		}
		diag("%-55s curl exit %d (%v) -> blocked=%v", c.name, code, cerr, blocked)
		summary = append(summary, fmt.Sprintf("%s: blocked=%v", c.name, blocked))
	}
	diag("SUMMARY\n\t%s", strings.Join(summary, "\n\t"))
	if !portOnly {
		t.Fatal("even a port-only hard block in our sublayer did not block the copy: the sublayer, layer or weight is wrong, not the app or user condition")
	}
}

// blobHex is the app ID blob of s as WFP holds it: UTF-16LE with the NUL.
func blobHex(s string) string {
	if s == "" {
		return ""
	}
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return "(" + err.Error() + ")"
	}
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return hex.EncodeToString(b)
}

// runningImageName starts exe against a listener that never answers and
// returns its image name as the kernel holds it (native form) and in Win32
// form, while it waits.
func runningImageName(t *testing.T, exe string) (native, win32 string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	cmd := exec.Command(exe, "-s", "-o", "NUL", "--noproxy", "*", "--max-time", "5", "http://"+ln.Addr().String()+"/")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		return "(" + err.Error() + ")", ""
	}
	defer windows.CloseHandle(h)
	name := func(flags uint32) string {
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		if err := windows.QueryFullProcessImageName(h, flags, &buf[0], &n); err != nil {
			return "(" + err.Error() + ")"
		}
		return windows.UTF16ToString(buf[:n])
	}
	return name(windows.PROCESS_NAME_NATIVE), name(0)
}

var (
	procFwpmEngineGetOption0 = modfwpuclnt.NewProc("FwpmEngineGetOption0")
	procFwpmEngineSetOption0 = modfwpuclnt.NewProc("FwpmEngineSetOption0")
)

// fwpValue0 is FWP_VALUE0 (64-bit layout).
type fwpValue0 struct {
	Type uint32
	_    uint32
	U    uint64
}

const (
	fwpmEngineCollectNetEvents = 0 // FWPM_ENGINE_COLLECT_NET_EVENTS
	fwpUint32                  = 3 // FWP_UINT32
)

// setNetEvents sets FWPM_ENGINE_COLLECT_NET_EVENTS and returns a function
// that restores the previous value.
func setNetEvents(t *testing.T, e *Engine, v uint32) func() {
	t.Helper()
	var old *fwpValue0
	var prev uint32
	known := false
	if err := fwpCall(procFwpmEngineGetOption0, uintptr(e.h), fwpmEngineCollectNetEvents, uintptr(unsafe.Pointer(&old))); err != nil {
		t.Logf("DIAG net events: get option: %v", err)
	} else if old != nil {
		prev, known = uint32(old.U), true
		_ = fwpCall(procFwpmFreeMemory0, uintptr(unsafe.Pointer(&old)))
	}
	set := func(v uint32) error {
		nv := &fwpValue0{Type: fwpUint32, U: uint64(v)}
		return fwpCall(procFwpmEngineSetOption0, uintptr(e.h), fwpmEngineCollectNetEvents, uintptr(unsafe.Pointer(nv)))
	}
	t.Logf("DIAG net events: collection was %d (known %v)", prev, known)
	if err := set(v); err != nil {
		t.Logf("DIAG net events: set option: %v", err)
	}
	return func() {
		if known && prev != v {
			if err := set(prev); err != nil {
				t.Errorf("restore net-event collection: %v", err)
			}
		}
	}
}

// auditGUID is the "Filtering Platform Connection" audit subcategory.
const auditGUID = "{0CCE9226-69AE-11D9-BED3-505054503030}"

// auditConnectionFailures turns on failure auditing of WFP connections
// (some Windows versions record classify drops as net events only then) and
// returns a function that restores the previous setting.
func auditConnectionFailures(t *testing.T) func() {
	t.Helper()
	out, err := exec.Command("auditpol", "/get", "/subcategory:"+auditGUID, "/r").CombinedOutput()
	if err != nil {
		t.Logf("DIAG auditpol /get: %v %s", err, out)
		return func() {}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	setting := ""
	if len(lines) >= 2 {
		cols := strings.Split(strings.TrimSpace(lines[len(lines)-1]), ",")
		if len(cols) >= 5 {
			setting = cols[4]
		}
	}
	t.Logf("DIAG audit Filtering Platform Connection was %q", setting)
	if b, err := exec.Command("auditpol", "/set", "/subcategory:"+auditGUID, "/failure:enable").CombinedOutput(); err != nil {
		t.Logf("DIAG auditpol /set: %v %s", err, b)
		return func() {}
	}
	if setting == "" {
		return func() {}
	}
	onOff := func(on bool) string {
		if on {
			return "enable"
		}
		return "disable"
	}
	succ, fail := strings.Contains(setting, "Success"), strings.Contains(setting, "Failure")
	return func() {
		if b, err := exec.Command("auditpol", "/set", "/subcategory:"+auditGUID,
			"/success:"+onOff(succ), "/failure:"+onOff(fail)).CombinedOutput(); err != nil {
			t.Errorf("restore audit policy: %v %s", err, b)
		}
	}
}

// logDrops logs the drop net events of connections to the LAN listener:
// the app ID there is the kernel's own.
func logDrops(t *testing.T, r *rig, diag func(string, ...any)) {
	t.Helper()
	time.Sleep(500 * time.Millisecond) // net events are recorded asynchronously
	r.e.mu.Lock()
	evs, err := r.e.s.DropEvents()
	r.e.mu.Unlock()
	if err != nil {
		diag("drop events: %v", err)
		return
	}
	n := 0
	for _, ev := range evs {
		if ev.RemoteAddr.Port() != r.lan.Port {
			continue
		}
		n++
		if n <= 3 {
			diag("drop event: app ID %q (layer %d, filter %d)\n\tblob %s", ev.AppID, ev.LayerID, ev.FilterID, blobHex(ev.AppID))
		}
	}
	diag("drop events to the LAN listener's port: %d of %d", n, len(evs))
}
