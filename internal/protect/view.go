package protect

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/ArtikGenius/zatvor/internal/protect/fsm"
	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

// App statuses (AppView.Status).
const (
	StatusRunning    = "running"
	StatusNotRunning = "not_running"
	StatusFrozen     = "frozen"
	StatusClosed     = "closed"
	StatusElevated   = "elevated" // R3.8: cannot be suspended, never counted as protected
	StatusBypass     = "bypass"   // D4: goes around the system proxy
	// StatusFreezeFailed: the freeze of a process failed (not access
	// denied); it runs, and is not tried again in this episode.
	StatusFreezeFailed = "freeze_failed"
	// Stage 3a network blocks (D1 to D5).
	StatusCut       = "cut"        // «Сеть отключена»: every process of the app is held by the confirmed cut, none frozen
	StatusProxyOnly = "proxy_only" // «Только через Затвор»: every process held at proxy-only (only loopback, so only our proxy)
	// StatusNeedsDevTools: proxy-only, and the app ignores the system proxy
	// while dev-tool routing is off, so it has no network at all (D5).
	StatusNeedsDevTools = "needs_devtools"
	// StatusNotBlockableArgs: matched only by its command line; its
	// executable cannot be blocked without blocking every other run of it,
	// so it is frozen instead (D3).
	StatusNotBlockableArgs = "not_blockable_args"
	// StatusClosePending: a polite close (D6) asked it to close and it did
	// not within 30 s («Не закрылась: ждёт ответа в окне программы»); it
	// runs on with its network cut. Never terminated.
	StatusClosePending = "close_pending"
)

// View warnings (stable codes the UI words).
const (
	warningTrustedProxyMode = "trusted_proxy_mode" // a trusted network while our proxy mode is on (K22)
	warningDNSResolver      = "dns_resolver"       // whoami: the resolver is not in the exit country (D5: warning only)
	// ip_split: an IP service saw a non-allowed address while the
	// protected services saw the allowed exit (protection-only; ipVerdict).
	warningIPSplit = "ip_split"
	warningGiveUp  = "giveup" // the supervisor gave up and left apps frozen
	// adopt_pending: the process table could not be read at start; what
	// the previous run froze stays frozen, untouched, until it can be.
	warningAdoptPending = "adopt_pending"
	// own_unknown: our web-view folder is unknown, so a user rule could
	// match our own web view (K1); freezing is not stopped by it. The daemon
	// always derives the folder, so this shows only if that ever fails.
	warningWebViewUnknown = "own_unknown"
	// netwatch_unavailable: the network and power watch did not start (or
	// its start has not returned): sleep, wake and network changes are not
	// seen, so only the regular check cadence notices them (final review I6).
	warningNetwatch = "netwatch_unavailable"
)

// View is the protection state for the API and the UI.
type View struct {
	Enabled     bool               `json:"enabled"`
	Mode        string             `json:"mode"`
	Groups      []GroupView        `json:"groups"`
	Checks      Checks             `json:"checks"`
	Suggestions []rules.Suggestion `json:"suggestions"`
	Trusted     bool               `json:"trusted"`
	// PausedUntil is the end of a user pause (D2); nil when not paused.
	PausedUntil *time.Time `json:"pausedUntil,omitempty"`
	// CanUndo: Undo would restore the configuration before the last change.
	CanUndo  bool     `json:"canUndo"`
	Warnings []string `json:"warnings"`
	// GiveUp is set while processes the supervisor left frozen when it gave
	// up on the daemon are still frozen (giveup.json).
	GiveUp *GiveUpView `json:"giveUp,omitempty"`
}

// GiveUpView summarises the supervisor's give-up marker.
type GiveUpView struct {
	At   time.Time `json:"at"`
	Apps int       `json:"apps"` // processes it left frozen
}

// GroupView is one group.
type GroupView struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	State   fsm.State  `json:"state"`
	Since   time.Time  `json:"since"`
	CloseAt *time.Time `json:"closeAt,omitempty"`
	Reason  string     `json:"reason"`
	// Kept: "keep frozen" was chosen for this episode (no close timer).
	Kept bool `json:"kept,omitempty"`
	// Isolation is how the group is held now: "cut" (its network, through
	// the helper), "frozen", "cut+frozen" or "" (neither).
	Isolation string `json:"isolation,omitempty"`
	// Level is the block the helper confirmed for it: "none" (or ""),
	// "proxy-only" or "cut".
	Level string `json:"level,omitempty"`
	// CutError is why its network could not be cut, so it was frozen
	// instead: helper_unavailable, helper_timeout or helper_failed.
	CutError string `json:"cutError,omitempty"`
	// Closing: a polite close (D6) is waiting for its apps to exit (up to
	// 30 s); its network stays cut meanwhile.
	Closing bool      `json:"closing,omitempty"`
	Apps    []AppView `json:"apps"`
}

// AppView is one app of a group.
type AppView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Procs  int    `json:"procs"`
	// Bypass: one of its processes has an established connection around
	// the proxy (D4); shown with any status, frozen included.
	Bypass bool `json:"bypass,omitempty"`
}

// CheckView is the latest result of one check.
type CheckView struct {
	Status  string `json:"status"` // ok, bad, unknown, none or "" (not run)
	Value   string `json:"value,omitempty"`
	Country string `json:"country,omitempty"`
	// Agree and Total: how many of the services that answered name Value
	// ("3 of 3 services agree"); 0 when the check has no such count.
	Agree int `json:"agree,omitempty"`
	Total int `json:"total,omitempty"`
	// Answers is what each service saw, in the order they came: every one
	// counts in the verdict (K15), so a service that saw another address is
	// shown, not only the first answer.
	Answers []AnswerView `json:"answers,omitempty"`
	At      time.Time    `json:"at"`
	Gen     uint64       `json:"gen"`
}

// AnswerView is one IP service's answer: its host, the address, the country.
type AnswerView struct {
	Service string `json:"service"`
	Value   string `json:"value"`
	Country string `json:"country,omitempty"`
}

// TraceView is one route trace.
type TraceView struct {
	Host    string    `json:"host"`
	Path    string    `json:"path"`
	Status  string    `json:"status"`
	IP      string    `json:"ip,omitempty"`
	Country string    `json:"country,omitempty"`
	At      time.Time `json:"at"`
	Gen     uint64    `json:"gen"`
}

// Checks are the probe results behind the verdicts.
type Checks struct {
	Tunnel    CheckView   `json:"tunnel"`
	IPv6      CheckView   `json:"ipv6"`
	Route     []TraceView `json:"route"`
	DNS       CheckView   `json:"dns"`       // whoami resolver (a warning only)
	DNSConfig CheckView   `json:"dnsConfig"` // D5 config analysis (bad freezes)
	TimeZone  CheckView   `json:"timeZone"`
}

// AppInfo is a catalog app for GET /v1/apps.
type AppInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	NameEN    string `json:"nameEn"`
	Category  string `json:"category"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	// Terminal: a command-line tool that follows the proxy environment
	// ("запущен в терминале"), not a desktop app.
	Terminal bool `json:"terminal"`
}

// Networks is GET /v1/networks.
type Networks struct {
	GatewayMAC string `json:"gatewayMAC"` // "" when unknown
	Trusted    bool   `json:"trusted"`
}

// Error codes of the protection API.
const (
	CodeBadApp        = "bad_app"         // an app reference is malformed or names no catalog app
	CodeBadRule       = "bad_rule"        // a CIDR or country of a rule is malformed
	CodeNothingToUndo = "nothing_to_undo" // Undo with no earlier configuration
)

// Error is a protection error with a stable code.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return "protect: " + e.Code + ": " + e.Message }

var (
	// ErrNothingToUndo: there is no earlier configuration.
	ErrNothingToUndo = &Error{CodeNothingToUndo, "there is no earlier protection configuration"}
	// ErrNoGroup: no group has this id.
	ErrNoGroup = errors.New("protect: no such group")
	// ErrBadPause: a pause is 15 or 60 minutes.
	ErrBadPause = errors.New("protect: a pause is 15 or 60 minutes")
)

// nonNil returns s, or an empty slice when s is nil, so that JSON carries []
// instead of null: the UI reads every list as an array.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// MarshalJSON writes empty lists as [] (never null).
func (v View) MarshalJSON() ([]byte, error) {
	type plain View
	v.Groups = nonNil(v.Groups)
	v.Suggestions = nonNil(v.Suggestions)
	v.Warnings = nonNil(v.Warnings)
	return json.Marshal(plain(v))
}

// MarshalJSON writes empty lists as [] (never null).
func (g GroupView) MarshalJSON() ([]byte, error) {
	type plain GroupView
	g.Apps = nonNil(g.Apps)
	return json.Marshal(plain(g))
}

// MarshalJSON writes empty lists as [] (never null).
func (c Checks) MarshalJSON() ([]byte, error) {
	type plain Checks
	c.Route = nonNil(c.Route)
	return json.Marshal(plain(c))
}
