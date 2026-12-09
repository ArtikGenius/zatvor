// Package rules is the pure per-app network block rule model. It has no OS
// calls and builds everywhere; the privileged helper turns Rules into WFP
// filters.
package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type Level string

const (
	LevelNone      Level = "none"
	LevelProxyOnly Level = "proxy-only"
	LevelCut       Level = "cut"
)

func (l Level) rank() int {
	switch l {
	case LevelCut:
		return 2
	case LevelProxyOnly:
		return 1
	}
	return 0
}

// GroupBlock is one group's desired block. Its JSON form is the helper
// wire form (blocks.set, status, state.json).
type GroupBlock struct {
	Group             string   `json:"group"` // stable group id
	Paths             []string `json:"paths"` // absolute exe paths, Windows form
	Level             Level    `json:"level"`
	DenyLoopbackPorts []uint16 `json:"denyLoopbackPorts,omitempty"` // used only by "cut"
}

type Action string

const (
	ActionPermit Action = "permit"
	ActionBlock  Action = "block"
)

type Layer string

const (
	LayerConnect4 Layer = "connect4"
	LayerConnect6 Layer = "connect6"
	LayerAccept4  Layer = "accept4"
	LayerAccept6  Layer = "accept6"
)

var layers = []Layer{LayerConnect4, LayerConnect6, LayerAccept4, LayerAccept6}

const (
	weightBlock  uint64 = 10
	weightPermit uint64 = 20
	weightDeny   uint64 = 30

	MaxGroups        = 64
	MaxPathsPerGroup = 256
	MaxPorts         = 32
	maxPathLen       = 32767
)

type Rule struct {
	Key      string // deterministic hex sha256 of (owner, sid, group, path, layer, kind, port)
	SID      string // owner's user SID: the filter matches only this user's processes
	Layer    Layer
	Path     string
	Action   Action
	Weight   uint64
	Loopback bool   // condition: remote address is loopback (127.0.0.0/8, ::1)
	Port     uint16 // remote port condition, 0 = none
}

// GUIDBytes returns the first 16 bytes of the key hash, for deriving a filter GUID.
func (r Rule) GUIDBytes() [16]byte {
	var out [16]byte
	b, err := hex.DecodeString(r.Key)
	if err == nil {
		copy(out[:], b)
	}
	return out
}

// isWinAbs reports whether p is "X:\..." or "\\server\...", on any OS.
func isWinAbs(p string) bool {
	if len(p) >= 3 && p[1] == ':' && p[2] == '\\' &&
		(p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z') {
		return true
	}
	return strings.HasPrefix(p, `\\`) && len(p) > 2 && p[2] != '\\'
}

func hasDotDot(p string) bool {
	for _, e := range strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' }) {
		if e == ".." {
			return true
		}
	}
	return false
}

func Validate(bs []GroupBlock) error {
	if len(bs) > MaxGroups {
		return fmt.Errorf("too many groups: %d > %d", len(bs), MaxGroups)
	}
	groups := map[string]bool{}
	for _, g := range bs {
		if g.Group == "" {
			return errors.New("empty group id")
		}
		if groups[g.Group] {
			return fmt.Errorf("duplicate group %q", g.Group)
		}
		groups[g.Group] = true
		switch g.Level {
		case LevelNone, LevelProxyOnly, LevelCut:
		default:
			return fmt.Errorf("group %q: invalid level %q", g.Group, g.Level)
		}
		if len(g.Paths) > MaxPathsPerGroup {
			return fmt.Errorf("group %q: too many paths", g.Group)
		}
		seen := map[string]bool{}
		for _, p := range g.Paths {
			if len(p) > maxPathLen || !isWinAbs(p) {
				return fmt.Errorf("group %q: path is not absolute", g.Group)
			}
			if strings.ContainsRune(p, 0) || hasDotDot(p) {
				return fmt.Errorf("group %q: invalid path element", g.Group)
			}
			k := strings.ToLower(p)
			if seen[k] {
				return fmt.Errorf("group %q: duplicate path", g.Group)
			}
			seen[k] = true
		}
		if len(g.DenyLoopbackPorts) > MaxPorts {
			return fmt.Errorf("group %q: too many ports", g.Group)
		}
		ps := map[uint16]bool{}
		for _, p := range g.DenyLoopbackPorts {
			if p == 0 || ps[p] {
				return fmt.Errorf("group %q: invalid or duplicate port", g.Group)
			}
			ps[p] = true
		}
	}
	return nil
}

// canon is p in one form for comparing Windows paths: lower-case,
// backslashes, without the \\?\ and \\.\ prefixes, empty and "."
// elements, and with the trailing dots and spaces Windows ignores removed
// from each element. It does not resolve short (8.3) names or links.
func canon(p string) string {
	p = strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	prefix := ""
	switch {
	case strings.HasPrefix(p, `\\?\unc\`):
		p, prefix = p[len(`\\?\unc\`):], `\\`
	case strings.HasPrefix(p, `\\?\`), strings.HasPrefix(p, `\\.\`), strings.HasPrefix(p, `\??\`):
		p = p[4:]
	case strings.HasPrefix(p, `\\`):
		prefix = `\\`
	}
	var parts []string
	for _, e := range strings.Split(p, `\`) {
		e = strings.TrimRight(e, ". ")
		if e != "" {
			parts = append(parts, e)
		}
	}
	return prefix + strings.Join(parts, `\`)
}

// InDir reports whether path p lies in directory dir or below it (not dir
// itself), comparing the forms Windows treats as the same path (canon).
// An empty dir contains nothing.
func InDir(p, dir string) bool {
	d := canon(dir)
	return d != "" && d != `\\` && strings.HasPrefix(canon(p), d+`\`)
}

// ValidateOutside refuses blocks that name a path in dir or below it: the
// helper's own install directory (zatvord, zatvor, xray, the helper) is
// never blocked. An empty dir refuses nothing.
func ValidateOutside(bs []GroupBlock, dir string) error {
	for _, g := range bs {
		for _, p := range g.Paths {
			if InDir(p, dir) {
				return fmt.Errorf("group %q: path is in Zatvor's own install directory", g.Group)
			}
		}
	}
	return nil
}

type pathState struct {
	path  string
	group string
	level Level
	ports map[uint16]bool
}

// Compile turns validated blocks into a deterministic, sorted rule list.
// Paths are de-duplicated case-insensitively across groups; the strongest
// level wins, and for cut the deny ports are the union over cut groups.
// sid is the owner's token user SID: every rule carries it, so the filters
// built from them match only that user's processes.
func Compile(owner, sid string, bs []GroupBlock) []Rule {
	byPath := map[string]*pathState{}
	for _, g := range bs {
		if g.Level.rank() == 0 {
			continue
		}
		for _, p := range g.Paths {
			k := strings.ToLower(p)
			st := byPath[k]
			if st == nil {
				st = &pathState{path: p, group: g.Group, level: g.Level, ports: map[uint16]bool{}}
				byPath[k] = st
			} else if g.Level.rank() > st.level.rank() {
				st.path, st.group, st.level = p, g.Group, g.Level
				st.ports = map[uint16]bool{}
			} else if g.Level.rank() == st.level.rank() && g.Group < st.group {
				st.path, st.group = p, g.Group
			}
			if g.Level == LevelCut && st.level == LevelCut {
				for _, port := range g.DenyLoopbackPorts {
					st.ports[port] = true
				}
			}
		}
	}
	var out []Rule
	for _, st := range byPath {
		var ports []uint16
		for p := range st.ports {
			ports = append(ports, p)
		}
		sort.Slice(ports, func(i, j int) bool { return ports[i] < ports[j] })
		for _, l := range layers {
			connect := l == LayerConnect4 || l == LayerConnect6
			if st.level == LevelCut && connect {
				for _, p := range ports {
					out = append(out, mk(owner, sid, st, l, "deny-port", ActionBlock, weightDeny, true, p))
				}
			}
			out = append(out, mk(owner, sid, st, l, "permit-loopback", ActionPermit, weightPermit, true, 0))
			out = append(out, mk(owner, sid, st, l, "block", ActionBlock, weightBlock, false, 0))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if la, lb := strings.ToLower(a.Path), strings.ToLower(b.Path); la != lb {
			return la < lb
		}
		if a.Layer != b.Layer {
			return a.Layer < b.Layer
		}
		if a.Weight != b.Weight {
			return a.Weight > b.Weight
		}
		return a.Port < b.Port
	})
	return out
}

func mk(owner, sid string, st *pathState, l Layer, kind string, a Action, w uint64, lb bool, port uint16) Rule {
	h := sha256.New()
	for _, f := range []string{owner, sid, st.group, strings.ToLower(st.path), string(l), kind, strconv.Itoa(int(port))} {
		h.Write([]byte(strconv.Itoa(len(f))))
		h.Write([]byte{':'})
		h.Write([]byte(f))
	}
	return Rule{Key: hex.EncodeToString(h.Sum(nil)), SID: sid, Layer: l, Path: st.path, Action: a, Weight: w, Loopback: lb, Port: port}
}
