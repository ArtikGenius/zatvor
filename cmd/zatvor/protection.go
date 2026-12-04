package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/settings"
)

// ---- allow ----

const allowUsage = `usage: zatvor allow list [--group NAME]
       zatvor allow add VALUE [--group NAME]
       zatvor allow remove VALUE [--group NAME]
VALUE is a two-letter country (NL), an IP address (192.0.2.7, 2001:db8::1) or a CIDR (192.0.2.0/24).`

// cmdAllow lists and edits the allowed exit addresses of a protection
// group. The change goes through PUT /v1/protection, so the daemon
// validates it (a bad value is 422 bad_rule) and keeps it for undo.
func cmdAllow(args []string, env func(string) string, stdout, stderr io.Writer) int {
	var group *string
	dirs, rest, err := commonFlagsArgs("allow", args, env, stderr, func(fs *flag.FlagSet) {
		group = fs.String("group", "", "the protection group (id or name); optional when there is only one")
	})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	usageErr := func() int { fmt.Fprintln(stderr, allowUsage); return exitUnknown }
	if len(rest) == 0 {
		return usageErr()
	}
	op, vals := rest[0], rest[1:]
	switch {
	case op == "list" && len(vals) == 0:
	case (op == "add" || op == "remove") && len(vals) == 1:
	default:
		return usageErr()
	}
	var val allowValue
	if op != "list" {
		if val, err = parseAllow(vals[0]); err != nil {
			fmt.Fprintf(stderr, "zatvor allow: %v\n", err)
			return exitUnknown
		}
	}
	c, err := connect(dirs, shortTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	var cur struct {
		Protection settings.Protection `json:"protection"`
	}
	if err := c.getJSON("GET", "/v1/settings", &cur); err != nil {
		return failCode(err, stderr, exitError)
	}
	p := cur.Protection
	gi, err := pickGroup(p, *group)
	if err != nil {
		fmt.Fprintf(stderr, "zatvor allow: %v\n", err)
		return exitUnknown
	}
	g := &p.Groups[gi]
	switch op {
	case "list":
		printRule(stdout, *g)
		return exitOK
	case "add":
		if !addTo(&g.Rule, val) {
			fmt.Fprintf(stdout, "%s is already allowed for %s\n", val.text, g.Name)
			return exitOK
		}
	case "remove":
		if !removeFrom(&g.Rule, val) {
			fmt.Fprintf(stderr, "zatvor allow: %s is not in the allowed list of %s\n", val.text, g.Name)
			return exitError
		}
	}
	if err := c.callJSON("PUT", "/v1/protection", p, &protect.View{}); err != nil {
		return failCode(err, stderr, exitError)
	}
	if op == "add" {
		fmt.Fprintf(stdout, "allowed %s for %s\n", val.text, g.Name)
	} else {
		fmt.Fprintf(stdout, "removed %s from %s\n", val.text, g.Name)
	}
	return exitOK
}

// allowValue is a country or an address/CIDR as typed.
type allowValue struct {
	country string // upper case, or ""
	prefix  netip.Prefix
	text    string
}

// parseAllow reads a country (two letters), an address (IPv4 or IPv6, a
// single host) or a CIDR. A country adds a country only; it never adds
// addresses, IPv6 included: an IPv6 address is allowed only when it is
// typed here explicitly.
func parseAllow(s string) (allowValue, error) {
	s = strings.TrimSpace(s)
	if len(s) == 2 && isLetters(s) {
		return allowValue{country: strings.ToUpper(s), text: strings.ToUpper(s)}, nil
	}
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap()
		return allowValue{prefix: netip.PrefixFrom(a, a.BitLen()), text: a.String()}, nil
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return allowValue{prefix: p, text: p.String()}, nil
	}
	return allowValue{}, fmt.Errorf("%q is not a two-letter country, an IP address or a CIDR", s)
}

func isLetters(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

func pickGroup(p settings.Protection, name string) (int, error) {
	if name = strings.TrimSpace(name); name != "" {
		for i, g := range p.Groups {
			if g.ID == name || strings.EqualFold(g.Name, name) {
				return i, nil
			}
		}
		return 0, fmt.Errorf("no protection group %q", name)
	}
	switch len(p.Groups) {
	case 0:
		return 0, fmt.Errorf("there are no protection groups yet")
	case 1:
		return 0, nil
	}
	return 0, fmt.Errorf("there are several groups; name one with --group")
}

func printRule(w io.Writer, g settings.Group) {
	fmt.Fprintf(w, "group %s (%s)\n", g.Name, g.ID)
	if g.Rule.TunnelOnly {
		fmt.Fprintln(w, "  only through the Zatvor tunnel")
	}
	if len(g.Rule.Countries) == 0 && len(g.Rule.CIDRs) == 0 && !g.Rule.TunnelOnly {
		fmt.Fprintln(w, "  nothing is allowed")
	}
	for _, c := range g.Rule.Countries {
		fmt.Fprintf(w, "  country  %s\n", c)
	}
	for _, c := range g.Rule.CIDRs {
		fmt.Fprintf(w, "  address  %s\n", c)
	}
}

type rule = settings.Rule

func samePrefix(a string, p netip.Prefix) bool {
	if q, err := netip.ParsePrefix(strings.TrimSpace(a)); err == nil {
		return q == p
	}
	if x, err := netip.ParseAddr(strings.TrimSpace(a)); err == nil {
		x = x.Unmap()
		return netip.PrefixFrom(x, x.BitLen()) == p
	}
	return false
}

// addRule and removeRule edit one rule; they report whether it changed.
func addTo(r *rule, v allowValue) bool {
	if v.country != "" {
		if slices.ContainsFunc(r.Countries, func(c string) bool { return strings.EqualFold(c, v.country) }) {
			return false
		}
		r.Countries = append(r.Countries, v.country)
		return true
	}
	if slices.ContainsFunc(r.CIDRs, func(c string) bool { return samePrefix(c, v.prefix) }) {
		return false
	}
	r.CIDRs = append(r.CIDRs, v.prefix.String())
	return true
}

func removeFrom(r *rule, v allowValue) bool {
	n := len(r.Countries) + len(r.CIDRs)
	if v.country != "" {
		r.Countries = slices.DeleteFunc(r.Countries, func(c string) bool { return strings.EqualFold(c, v.country) })
	} else {
		r.CIDRs = slices.DeleteFunc(r.CIDRs, func(c string) bool { return samePrefix(c, v.prefix) })
	}
	return len(r.Countries)+len(r.CIDRs) != n
}

// ---- protection ----

const protectionUsage = `usage: zatvor protection status [--json]
       zatvor protection pause 15m|1h [--yes]
       zatvor protection resume`

// pauseWarning is the confirmation text of D2 (Russian, as in the UI).
const pauseWarning = "Программы будут выходить в сеть без проверки адреса. Продолжить? [y/N]"

func cmdProtection(args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	var asJSON, yes *bool
	dirs, rest, err := commonFlagsArgs("protection", args, env, stderr, func(fs *flag.FlagSet) {
		asJSON = fs.Bool("json", false, "status: print the API's state as JSON")
		yes = fs.Bool("yes", false, "pause: do not ask for confirmation")
	})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	usageErr := func() int { fmt.Fprintln(stderr, protectionUsage); return exitUnknown }
	if len(rest) == 0 {
		return usageErr()
	}
	switch {
	case rest[0] == "status" && len(rest) == 1:
	case rest[0] == "resume" && len(rest) == 1:
	case rest[0] == "pause" && len(rest) == 2:
	default:
		return usageErr()
	}
	minutes := 0
	if rest[0] == "pause" {
		switch rest[1] {
		case "15m":
			minutes = 15
		case "1h":
			minutes = 60
		default:
			fmt.Fprintln(stderr, "zatvor protection: a pause is 15m or 1h")
			return exitUnknown
		}
		if !*yes {
			fmt.Fprint(stdout, pauseWarning+" ")
			line, _ := bufio.NewReader(io.LimitReader(stdin, 64)).ReadString('\n')
			if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
				fmt.Fprintln(stdout, "cancelled: protection stays on")
				return exitError
			}
		}
	}
	c, err := connect(dirs, shortTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	var v protect.View
	switch rest[0] {
	case "status":
		if err := c.getJSON("GET", "/v1/protection", &v); err != nil {
			return failCode(err, stderr, exitError)
		}
		if *asJSON {
			printJSON(stdout, v)
		} else {
			printProtection(stdout, v)
		}
	case "pause":
		if err := c.callJSON("POST", "/v1/protection/pause", map[string]int{"minutes": minutes}, &v); err != nil {
			return failCode(err, stderr, exitError)
		}
		fmt.Fprintf(stdout, "protection is paused until %s\n", v.PausedUntil.Local().Format(time.TimeOnly))
	case "resume":
		if err := c.callJSON("POST", "/v1/protection/resume", nil, &v); err != nil {
			return failCode(err, stderr, exitError)
		}
		fmt.Fprintln(stdout, "protection is on")
	}
	return exitOK
}

func printProtection(w io.Writer, v protect.View) {
	state := "off"
	if v.Enabled {
		state = "on"
	}
	fmt.Fprintf(w, "protection: %s (mode %s)\n", state, v.Mode)
	if v.PausedUntil != nil {
		fmt.Fprintf(w, "paused:     until %s\n", v.PausedUntil.Local().Format(time.TimeOnly))
	}
	if v.Trusted {
		fmt.Fprintln(w, "network:    trusted, protection stands down")
	}
	for _, g := range v.Groups {
		fmt.Fprintf(w, "group %s: %s", g.Name, g.State)
		if g.Reason != "" {
			fmt.Fprintf(w, " (%s)", g.Reason)
		}
		fmt.Fprintln(w)
		for _, a := range g.Apps {
			fmt.Fprintf(w, "  %s: %s, %d processes\n", a.Name, a.Status, a.Procs)
		}
	}
	for _, x := range v.Warnings {
		fmt.Fprintf(w, "warning:    %s\n", x)
	}
}
