// Package settings keeps the daemon's persisted settings in one JSON file.
// Save writes a temp file in the same directory, fsyncs it and renames it over
// the main file, after copying the current good file to ".bak". Load returns
// the defaults when the file is absent.
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"

	"github.com/ArtikGenius/zatvor/internal/atomicfile"
	"github.com/ArtikGenius/zatvor/internal/gen"
)

// CurrentVersion is the file format version this build reads and writes.
const CurrentVersion = 4

// Settings are the persisted daemon settings.
type Settings struct {
	Version int `json:"version"`
	// Ports are Xray's listeners; Ports.API is Xray's api inbound.
	Ports         gen.Ports `json:"ports"`
	ActiveProfile string    `json:"activeProfile"`
	DevTools      bool      `json:"devTools"`
	LogLevel      string    `json:"logLevel"`
	UpdateOnStart bool      `json:"updateOnStart"`
	// LocalAPIPort is the port of zatvord's own local HTTP API (ADR 0009),
	// separate from every Xray port. 0, also a file without the field, means
	// none persisted.
	LocalAPIPort int `json:"localApiPort"`
	// StartAtLogin starts the UI with the user's session (v2).
	StartAtLogin bool `json:"startAtLogin"`
	// UI holds the UI's preferences (v2).
	UI UIPrefs `json:"ui"`
	// Protection is the app protection configuration (v3).
	Protection Protection `json:"protection"`
}

// Protection modes.
const (
	ModeTunnel         = "tunnel"
	ModeProtectionOnly = "protection-only"
)

// Values of Protection.OnQuit.
const (
	// OnQuitClose treats the quit like a give-up: the frozen apps are
	// terminated unless KeepFrozen is on, in which case they stay frozen.
	OnQuitClose = "close"
	// OnQuitKeep leaves them frozen and journaled for the next start.
	OnQuitKeep = "keep"
	// OnQuitResume resumes each of them once; they then reach the network
	// without the address check.
	OnQuitResume = "resume"
)

// NormalizeOnQuit returns v when it is a known value and OnQuitClose for an
// empty one (a file or request written before the field existed).
func NormalizeOnQuit(v string) string {
	if v == "" {
		return OnQuitClose
	}
	return v
}

// Values of Protection.OnProblem: what happens to a group whose check fails
// while the privileged helper works (stage 3a, D1). Without a working
// helper every value acts as OnProblemFreeze.
const (
	// OnProblemBlock cuts the group's network; its apps stay open, nothing
	// is frozen or closed automatically (default; empty reads as it).
	OnProblemBlock = "block"
	// OnProblemBlockFreeze cuts the network, then freezes, and closes after
	// CloseAfterSec as in stage 2.
	OnProblemBlockFreeze = "block+freeze"
	// OnProblemFreeze is the stage 2 behaviour: freeze, close after the timer.
	OnProblemFreeze = "freeze"
)

// NormalizeOnProblem returns v, or OnProblemBlock for an empty value (a file
// or request written before the field existed).
func NormalizeOnProblem(v string) string {
	if v == "" {
		return OnProblemBlock
	}
	return v
}

// DefaultCloseAfterSec is how long apps stay frozen before they are closed.
const DefaultCloseAfterSec = 60

// Protection is the app protection configuration.
type Protection struct {
	Enabled bool `json:"enabled"`
	// Mode is "tunnel" or "protection-only".
	Mode       string `json:"mode"`
	KeepFrozen bool   `json:"keepFrozen"`
	// OnQuit says what a user-requested quit does with apps that are frozen
	// at that moment: OnQuitClose (default; a missing or empty value reads as
	// it), OnQuitKeep or OnQuitResume. It never applies to a crash, a
	// supervisor give-up or an uninstall.
	OnQuit string `json:"onQuit"`
	// OnProblem says what a failed check does while the helper works:
	// OnProblemBlock (default; empty reads as it), OnProblemBlockFreeze or
	// OnProblemFreeze (v4).
	OnProblem     string       `json:"onProblem"`
	CloseAfterSec int          `json:"closeAfterSec"`
	Groups        []Group      `json:"groups"`
	Trusted       []TrustedNet `json:"trusted"`
	Failover      Failover     `json:"failover"`
}

// Group is a set of apps that share one allow rule.
type Group struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Apps []AppRef `json:"apps"`
	Rule Rule     `json:"rule"`
}

// AppRef names one app; exactly one of Catalog, Path, Exe, Args is set
// (protect.Validate).
type AppRef struct {
	Catalog string `json:"catalog,omitempty"`
	Path    string `json:"path,omitempty"`
	Exe     string `json:"exe,omitempty"`
	Args    string `json:"args,omitempty"`
}

// Rule says where an app's outside traffic may exit. A rule with nothing set
// allows nothing.
type Rule struct {
	TunnelOnly bool     `json:"tunnelOnly"`
	Countries  []string `json:"countries"`
	CIDRs      []string `json:"cidrs"`
}

// TrustedNet is a network (by gateway MAC) where protection stands down.
type TrustedNet struct {
	MAC  string `json:"mac"`
	Name string `json:"name"`
}

// Failover lists the profiles to try when the active one fails.
type Failover struct {
	Enabled  bool     `json:"enabled"`
	Profiles []string `json:"profiles"`
}

// UIPrefs are the UI's own preferences.
type UIPrefs struct {
	// Lang is "" (follow the system), "ru" or "en".
	Lang string `json:"lang"`
	// Theme is "system", "light" or "dark".
	Theme string `json:"theme"`
	// HideIP hides the IP address in the UI (screen-share mode, v3).
	HideIP bool `json:"hideIP"`
}

// Errors for errors.Is. Messages never hold file contents.
var (
	// ErrCorrupt: the file is empty or not a settings document.
	ErrCorrupt = errors.New("settings: file is damaged")
	// ErrNewerVersion: the file was written by a newer Zatvor.
	ErrNewerVersion = errors.New("settings: written by a newer version")
	// ErrRefuseEmpty: Save was given the zero Settings while a non-empty file
	// exists; it would wipe the user's settings.
	ErrRefuseEmpty = errors.New("settings: refusing to overwrite a non-empty file with empty settings")
)

// Defaults are the settings used when no file exists.
func Defaults() Settings {
	return Settings{Version: CurrentVersion, LogLevel: "warning", StartAtLogin: true, UI: UIPrefs{Theme: "system"}, Protection: defaultProtection()}
}

func defaultProtection() Protection {
	return Protection{Mode: ModeTunnel, CloseAfterSec: DefaultCloseAfterSec, OnQuit: OnQuitClose, OnProblem: OnProblemBlock}
}

// afterTemp is a test hook run after the temp file is written, before the
// rename.
var afterTemp func() error

// Load reads path. A missing file gives Defaults. It never writes and never
// falls back to ".bak".
func Load(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Defaults(), nil
	}
	if err != nil {
		return Settings{}, err
	}
	return parse(data)
}

func parse(data []byte) (Settings, error) {
	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return Settings{}, fmt.Errorf("%w: not a JSON settings document", ErrCorrupt)
	}
	switch {
	case s.Version > CurrentVersion:
		return Settings{}, fmt.Errorf("%w: version %d", ErrNewerVersion, s.Version)
	case s.Version < 1:
		return Settings{}, fmt.Errorf("%w: missing version", ErrCorrupt)
	}
	if s.Version < 2 {
		// v1 -> v2: the fields v2 added get their defaults.
		s.StartAtLogin = true
		s.UI.Theme = "system"
	}
	if s.Version < 3 {
		// v2 -> v3: protection off, no groups; hideIP stays false.
		s.Protection = defaultProtection()
	}
	// A v3 file written before onQuit existed: the field joined v3 while it
	// was in development, so no version bump; a missing value reads "close".
	s.Protection.OnQuit = NormalizeOnQuit(s.Protection.OnQuit)
	// v3 -> v4: onProblem is new; a missing value reads "block".
	s.Protection.OnProblem = NormalizeOnProblem(s.Protection.OnProblem)
	s.Version = CurrentVersion
	return s, nil
}

// Save writes s to path atomically. The current file becomes ".bak" only if it
// is a valid settings file, so a damaged file never replaces a good backup.
// The zero Settings over an existing non-empty file is ErrRefuseEmpty. The file is
// always written as CurrentVersion.
func Save(path string, s Settings) error {
	if s.Version > CurrentVersion {
		return fmt.Errorf("%w: version %d", ErrNewerVersion, s.Version)
	}
	old, err := os.ReadFile(path)
	switch {
	case err == nil:
		if reflect.DeepEqual(s, Settings{}) && len(bytes.TrimSpace(old)) > 0 {
			return ErrRefuseEmpty
		}
		// A downgrade must not destroy a newer file.
		if _, perr := parse(old); errors.Is(perr, ErrNewerVersion) {
			return perr
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	// Always write the current format, so that a value a caller kept from an
	// older version is not reloaded as a migrated v1 file.
	s.Version = CurrentVersion
	s.Protection.OnQuit = NormalizeOnQuit(s.Protection.OnQuit)
	s.Protection.OnProblem = NormalizeOnProblem(s.Protection.OnProblem)
	if s.Protection.Mode == "" { // a value that never had protection set
		s.Protection.Mode = ModeTunnel
		if s.Protection.CloseAfterSec == 0 {
			s.Protection.CloseAfterSec = DefaultCloseAfterSec
		}
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("settings: encode: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if old != nil {
		if _, perr := parse(old); perr == nil {
			if err := writeAtomic(dir, path+".bak", old); err != nil {
				return err
			}
		}
	}
	if err := writeAtomic(dir, path, data); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil { // best effort: persist the renames
		d.Sync()
		d.Close()
	}
	return nil
}

// writeAtomic writes data to a temp file in dir, fsyncs it and renames it over
// dest. The hook fires only for the main file's write.
func writeAtomic(dir, dest string, data []byte) error {
	o := atomicfile.Options{Perm: 0o600, Pattern: "settings.json.tmp-*"}
	if afterTemp != nil && filepath.Ext(dest) != ".bak" {
		o.BeforeRename = afterTemp
	}
	return atomicfile.Replace(dest, data, o)
}

// nonNil returns s, or an empty slice when s is nil, so that JSON carries []
// instead of null. The UI reads every list as an array.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// MarshalJSON writes empty lists as [] (never null).
func (p Protection) MarshalJSON() ([]byte, error) {
	type plain Protection
	p.Groups = nonNil(p.Groups)
	p.Trusted = nonNil(p.Trusted)
	return json.Marshal(plain(p))
}

// MarshalJSON writes empty lists as [] (never null).
func (g Group) MarshalJSON() ([]byte, error) {
	type plain Group
	g.Apps = nonNil(g.Apps)
	return json.Marshal(plain(g))
}

// MarshalJSON writes empty lists as [] (never null).
func (r Rule) MarshalJSON() ([]byte, error) {
	type plain Rule
	r.Countries = nonNil(r.Countries)
	r.CIDRs = nonNil(r.CIDRs)
	return json.Marshal(plain(r))
}

// MarshalJSON writes empty lists as [] (never null).
func (f Failover) MarshalJSON() ([]byte, error) {
	type plain Failover
	f.Profiles = nonNil(f.Profiles)
	return json.Marshal(plain(f))
}
