// Package match turns user rules into process trees and guarantees that
// Zatvor's own processes are never part of any tree.
package match

import (
	"os"
	"strings"
	"time"

	"github.com/ArtikGenius/zatvor/internal/proc/ptable"
	"github.com/ArtikGenius/zatvor/internal/protect/catalog"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Own describes what belongs to Zatvor itself.
type Own struct {
	InstallDir     string          // directory of the running zatvord.exe
	WebViewDataDir string          // our WebView2 user data folder
	PIDs           []sysapi.ProcID // zatvord, supervisor, Xray: PID and creation time
}

// Tree is a matched process and every descendant, own processes removed.
type Tree struct {
	Root ptable.Proc
	All  []ptable.Proc
	// ArgsOnly: the root matched only through its command line (an args
	// rule, or an exe or path rule that also needs args), never through its
	// identity alone. Its executable cannot be blocked by path without
	// blocking every other run of it (node.exe), so the tree is frozen
	// instead (stage 3a D3).
	ArgsOnly bool
}

// IsOwn reports whether p is one of Zatvor's own processes: a known ProcID,
// an image that is a file directly in the install directory, or any process
// whose --user-data-dir is our web-view data folder. Never by name alone.
func (o Own) IsOwn(p ptable.Proc) bool {
	for _, id := range o.PIDs {
		if id.PID == p.ID.PID && id.Created.Equal(p.ID.Created) {
			return true
		}
	}
	if o.InstallDir != "" && p.Image != "" && normPath(dirOf(p.Image)) == normPath(o.InstallDir) {
		return true
	}
	if o.WebViewDataDir != "" {
		if v, ok := userDataDir(p.Cmdline); ok && normPath(v) == normPath(o.WebViewDataDir) {
			return true
		}
		if hasDirAfterKey(p.Cmdline, o.WebViewDataDir) {
			return true
		}
	}
	return false
}

// Match returns, per group ID, the trees of the processes the group's apps
// match. A tree is the matched process plus every descendant (linked by
// parent PID with a parent created no later than the child), minus own
// processes. The walk passes through own processes, so a command run via
// "zatvor run" stays in the tree of the terminal that started it. A process
// belongs to the first group that claims it.
func Match(procs []ptable.Proc, groups []settings.Group, cat []catalog.App, own Own) map[string][]Tree {
	byID := map[string]catalog.App{}
	for _, a := range cat {
		byID[a.ID] = a
	}
	isOwn := make([]bool, len(procs))
	byPID := map[int]int{}
	children := map[int][]int{}
	for i, p := range procs {
		isOwn[i] = own.IsOwn(p)
		byPID[p.ID.PID] = i
	}
	for i, p := range procs {
		if pi, ok := byPID[p.PPID]; ok && pi != i && linked(procs[pi], p) {
			children[pi] = append(children[pi], i)
		}
	}

	out := map[string][]Tree{}
	claimed := make([]bool, len(procs))
	for _, g := range groups {
		var rules []rule
		for _, ref := range g.Apps {
			rules = append(rules, refRules(ref, byID)...)
		}
		matched := make([]bool, len(procs))
		ident := make([]bool, len(procs)) // matched by a rule without args
		for i, p := range procs {
			if isOwn[i] || claimed[i] {
				continue
			}
			for _, r := range rules {
				if r.matches(p) {
					matched[i] = true
					if !r.isArg && !r.both {
						ident[i] = true
						break
					}
				}
			}
		}
		out[g.ID] = nil
		for i := range procs {
			if !matched[i] || claimed[i] || hasMatchedAncestor(i, procs, byPID, matched, claimed, isOwn) {
				continue
			}
			t := Tree{Root: procs[i], ArgsOnly: !ident[i]}
			seen := map[int]bool{i: true}
			stack := []int{i}
			for len(stack) > 0 {
				n := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if !isOwn[n] && !claimed[n] {
					t.All = append(t.All, procs[n])
				}
				for _, c := range children[n] {
					if !seen[c] {
						seen[c] = true
						stack = append(stack, c)
					}
				}
			}
			out[g.ID] = append(out[g.ID], t)
			for _, p := range t.All {
				claimed[byPID[p.ID.PID]] = true
			}
		}
	}
	return out
}

// hasMatchedAncestor reports whether a linked ancestor of i is itself a
// root candidate (so i is absorbed into that tree). Bounded by the number of
// processes, so a PID cycle cannot loop. Equal creation times can link a
// cycle (two processes naming each other); when the walk comes back to i,
// the cycle's first candidate in snapshot order is its root, so a cycle
// never ends up with no root at all.
func hasMatchedAncestor(i int, procs []ptable.Proc, byPID map[int]int, matched, claimed, isOwn []bool) bool {
	cur, found, earlier := i, false, false
	for steps := 0; steps < len(procs); steps++ {
		pi, ok := byPID[procs[cur].PPID]
		if !ok || pi == cur || !linked(procs[pi], procs[cur]) {
			return found
		}
		if pi == i {
			return earlier // i is on a cycle of its ancestors
		}
		if matched[pi] && !isOwn[pi] && !claimed[pi] {
			found = true
			earlier = earlier || pi < i
		}
		cur = pi
	}
	return found
}

// rule is one way to match a process.
type rule struct {
	path  string // exact image path, normalised
	dir   string // image under this directory, normalised (catalog paths)
	glob  string // image under a directory with "*" in its elements, normalised
	exe   string // base name, lower case
	args  string // normalised command-line substring
	both  bool   // exe/path AND args must hold (user rule with both set)
	isArg bool
	// not: an exe match under one of these (normalised, may hold "*")
	// does not count (catalog NotUnder).
	not []string
}

func refRules(ref settings.AppRef, cat map[string]catalog.App) []rule {
	var rs []rule
	if ref.Catalog != "" {
		a, ok := cat[ref.Catalog]
		if !ok {
			return nil
		}
		var not []string
		for _, p := range a.NotUnder {
			if full, ok := catalog.Expand(p, os.Getenv); ok {
				not = append(not, normPath(full))
			}
		}
		for _, e := range a.Exe {
			rs = append(rs, rule{exe: strings.ToLower(e), not: not})
		}
		for _, s := range a.Args {
			rs = append(rs, rule{args: normArgs(s), isArg: true})
		}
		for _, p := range a.Paths {
			if full, ok := catalog.Expand(p, os.Getenv); ok {
				n := normPath(full)
				if strings.Contains(n, "*") {
					rs = append(rs, rule{glob: n})
					continue
				}
				rs = append(rs, rule{path: n, dir: n})
			}
		}
		return rs
	}
	switch {
	case ref.Path != "" && ref.Args != "":
		rs = append(rs, rule{path: normPath(ref.Path), args: normArgs(ref.Args), both: true})
	case ref.Path != "":
		rs = append(rs, rule{path: normPath(ref.Path)})
	case ref.Exe != "" && ref.Args != "":
		rs = append(rs, rule{exe: strings.ToLower(ref.Exe), args: normArgs(ref.Args), both: true})
	case ref.Exe != "":
		rs = append(rs, rule{exe: strings.ToLower(ref.Exe)})
	case ref.Args != "":
		rs = append(rs, rule{args: normArgs(ref.Args), isArg: true})
	}
	return rs
}

func (r rule) matches(p ptable.Proc) bool {
	argOK := r.args != "" && strings.Contains(normArgs(p.Cmdline), r.args)
	if r.isArg {
		return argOK
	}
	var idOK bool
	switch {
	case r.exe != "":
		idOK = p.Image != "" && strings.ToLower(baseOf(p.Image)) == r.exe && !r.excluded(normPath(p.Image))
	case r.path != "":
		img := normPath(p.Image)
		idOK = p.Image != "" && (img == r.path || (r.dir != "" && strings.HasPrefix(img, r.dir+`\`)))
	case r.glob != "":
		idOK = p.Image != "" && underGlob(normPath(p.Image), r.glob)
	}
	if r.both {
		return idOK && argOK
	}
	return idOK
}

// excluded reports whether img lies under one of r.not.
func (r rule) excluded(img string) bool {
	for _, n := range r.not {
		if underGlob(img, n) {
			return true
		}
	}
	return false
}

// underGlob: img is the path pattern or lies under it, element by element;
// "*" in a pattern element matches any run of characters of that element
// only, never a separator. Both are normalised (normPath).
func underGlob(img, pattern string) bool {
	pe, ie := strings.Split(pattern, `\`), strings.Split(img, `\`)
	if len(ie) < len(pe) {
		return false
	}
	for i, p := range pe {
		if !starMatch(p, ie[i]) {
			return false
		}
	}
	return true
}

// starMatch matches s against p, where "*" is any run of characters.
func starMatch(p, s string) bool {
	parts := strings.Split(p, "*")
	if len(parts) == 1 {
		return p == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return len(s) >= len(last) && strings.HasSuffix(s, last)
}

func normArgs(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, `\`, "/"))
}

// normPath lower-cases, uses backslashes, collapses repeats and drops the
// trailing separator, with no dependency on the host OS path rules.
func normPath(s string) string {
	s = strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"`)))
	s = strings.ReplaceAll(s, "/", `\`)
	for strings.Contains(s[min(len(s), 1):], `\\`) {
		s = s[:min(len(s), 1)] + strings.ReplaceAll(s[min(len(s), 1):], `\\`, `\`)
	}
	return strings.TrimRight(s, `\`)
}

func dirOf(p string) string {
	p = strings.ReplaceAll(p, "/", `\`)
	if i := strings.LastIndexByte(p, '\\'); i >= 0 {
		return p[:i]
	}
	return ""
}

func baseOf(p string) string {
	p = strings.ReplaceAll(p, "/", `\`)
	return p[strings.LastIndexByte(p, '\\')+1:]
}

// userDataDir extracts the value of --user-data-dir from a command line.
// The value may be quoted, unquoted, or the whole argument may be quoted.
func userDataDir(cmd string) (string, bool) {
	const key = "--user-data-dir="
	i := indexFoldASCII(cmd, key)
	if i < 0 {
		return "", false
	}
	rest := cmd[i+len(key):]
	switch {
	case strings.HasPrefix(rest, `"`):
		rest = rest[1:]
		if j := strings.IndexByte(rest, '"'); j >= 0 {
			rest = rest[:j]
		}
	case i > 0 && cmd[i-1] == '"': // "--user-data-dir=C:\a b"
		if j := strings.IndexByte(rest, '"'); j >= 0 {
			rest = rest[:j]
		}
	default:
		if j := strings.IndexAny(rest, " \t"); j >= 0 {
			rest = rest[:j]
		}
	}
	return rest, rest != ""
}

// hasDirAfterKey is a fail-safe for an unquoted value that contains spaces:
// the text right after --user-data-dir= starts with our folder.
func hasDirAfterKey(cmd, dir string) bool {
	const key = "--user-data-dir="
	i := indexFoldASCII(cmd, key)
	if i < 0 {
		return false
	}
	rest := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(cmd[i+len(key):], `"`), "/", `\`))
	d := normPath(dir)
	if d == "" || !strings.HasPrefix(rest, d) {
		return false
	}
	tail := rest[len(d):]
	return tail == "" || strings.ContainsAny(tail[:1], " \t\\\"")
}

// linked reports whether parent really is the parent of child: its creation
// time is known and not later (a reused PID gives a later one). An equal
// time counts: Windows creation times are coarse, and a parent that starts
// a child at once (cmd /c, an npm .cmd shim, a launcher stub) often shares
// its timestamp (final review I5). A PID reused within the same tick by a
// process the child still names is not realistic.
func linked(parent, child ptable.Proc) bool {
	return !parent.ID.Created.IsZero() && !parent.ID.Created.After(child.ID.Created)
}

// indexFoldASCII finds an ASCII key in s ignoring ASCII case and returns a
// byte offset into s itself. strings.ToLower is not used: some letters
// change byte length when lowered, which would shift the offset.
func indexFoldASCII(s, key string) int {
	for i := 0; i+len(key) <= len(s); i++ {
		if asciiEqualFold(s[i:i+len(key)], key) {
			return i
		}
	}
	return -1
}

func asciiEqualFold(a, b string) bool {
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// Descendants returns, in snapshot order, the processes of procs that are
// one of roots (same PID and creation time) or a descendant of one (linked
// by parent PID with a parent created no later than the child), minus
// own processes. It is how an ad-hoc "zatvor run" group follows the tree of
// the process the CLI registered: a root that is gone drops out, but its
// children stay reachable while they are themselves roots.
func Descendants(procs []ptable.Proc, roots []sysapi.ProcID, own Own) []ptable.Proc {
	byPID := map[int]int{}
	children := map[int][]int{}
	for i, p := range procs {
		byPID[p.ID.PID] = i
	}
	for i, p := range procs {
		if pi, ok := byPID[p.PPID]; ok && pi != i && linked(procs[pi], p) {
			children[pi] = append(children[pi], i)
		}
	}
	in := make([]bool, len(procs))
	var stack []int
	for _, r := range roots {
		if i, ok := byPID[r.PID]; ok && !r.Created.IsZero() && procs[i].ID.Created.Equal(r.Created) && !in[i] {
			in[i] = true
			stack = append(stack, i)
		}
	}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range children[n] {
			if !in[c] {
				in[c] = true
				stack = append(stack, c)
			}
		}
	}
	var out []ptable.Proc
	for i, p := range procs {
		if in[i] && !own.IsOwn(p) {
			out = append(out, p)
		}
	}
	return out
}

// Seen is a process an ad-hoc run has held: its identity and when a scan
// last saw it alive.
type Seen struct {
	ID sysapi.ProcID `json:"id"`
	At time.Time     `json:"at"`
}

// Exit is a tracked process the daemon holds a handle of that has exited,
// with the exit time the OS recorded.
type Exit struct {
	ID sysapi.ProcID
	At time.Time
}

// Held returns the processes of procs that belong to an ad-hoc run that has
// seen the processes in seen: every alive one of them, every descendant of
// those, and every process whose parent is one of exited (a launcher that
// died between two scans) and that was created after that parent and before
// it exited. The caller holds a handle on each exited process until then,
// so its PID cannot have been reused: a process naming that PID as parent
// and created within the parent's lifetime is certainly its child, and one
// created after the exit is not. Own processes are left out (the walk still
// passes through them).
func Held(procs []ptable.Proc, seen []Seen, exited []Exit, own Own) []ptable.Proc {
	byPID := map[int]int{}
	children := map[int][]int{}
	for i, p := range procs {
		byPID[p.ID.PID] = i
	}
	for i, p := range procs {
		if pi, ok := byPID[p.PPID]; ok && pi != i && linked(procs[pi], p) {
			children[pi] = append(children[pi], i)
		}
	}
	in := make([]bool, len(procs))
	var stack []int
	push := func(i int) {
		if !in[i] {
			in[i] = true
			stack = append(stack, i)
		}
	}
	alive := map[sysapi.ProcID]bool{}
	for _, s := range seen {
		if i, ok := byPID[s.ID.PID]; ok && !s.ID.Created.IsZero() && procs[i].ID.Created.Equal(s.ID.Created) {
			alive[s.ID] = true
			push(i)
		}
	}
	for _, e := range exited {
		if alive[e.ID] || e.ID.Created.IsZero() || e.At.IsZero() {
			continue
		}
		for i, p := range procs {
			// Same-tick times count on both ends (I5): the held handle keeps
			// the PID from being reused before the exit.
			if p.PPID == e.ID.PID && !p.ID.Created.Before(e.ID.Created) && !p.ID.Created.After(e.At) {
				push(i)
			}
		}
	}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range children[n] {
			push(c)
		}
	}
	var out []ptable.Proc
	for i, p := range procs {
		if in[i] && !own.IsOwn(p) {
			out = append(out, p)
		}
	}
	return out
}
