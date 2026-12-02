package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/ArtikGenius/zatvor/internal/api"
	"github.com/ArtikGenius/zatvor/internal/engine"
)

// ---- profiles ----

func cmdProfiles(args []string, env func(string) string, stdout, stderr io.Writer) int {
	var asJSON *bool
	dirs, err := commonFlags("profiles", args, env, stderr, func(fs *flag.FlagSet) {
		asJSON = fs.Bool("json", false, "print the API's profile list as JSON")
	})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	c, err := connect(dirs, shortTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	var pl struct {
		Profiles []api.ProfileInfo `json:"profiles"`
	}
	if err := c.getJSON("GET", "/v1/profiles", &pl); err != nil {
		return failCode(err, stderr, exitError)
	}
	if *asJSON {
		if pl.Profiles == nil {
			pl.Profiles = []api.ProfileInfo{}
		}
		printJSON(stdout, pl)
		return exitOK
	}
	// The subscription column shows the title (else the host); a failure
	// to list them only leaves the ID.
	var sl struct {
		Subscriptions []api.SubscriptionInfo `json:"subscriptions"`
	}
	_ = c.getJSON("GET", "/v1/subscriptions", &sl)
	names := map[string]string{}
	for _, s := range sl.Subscriptions {
		names[s.ID] = s.Title
		if s.Title == "" {
			names[s.ID] = s.Host
		}
	}
	if len(pl.Profiles) == 0 {
		fmt.Fprintln(stdout, "no profiles yet; add a subscription with: zatvor add")
		return exitOK
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tPROTOCOL\tSUBSCRIPTION")
	for _, p := range pl.Profiles {
		proto := p.Protocol
		if proto == "" {
			proto = p.Kind // a JSON profile has no link scheme
		}
		if p.Disabled {
			proto += " (disabled)"
		}
		sub := names[p.Subscription]
		if sub == "" {
			sub = p.Subscription
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.ID, p.Name, proto, sub)
	}
	tw.Flush()
	return exitOK
}

// ---- add ----

// maxAddLine caps what add reads: the API refuses more anyway (api.MaxBody).
const maxAddLine = api.MaxBody

func cmdAdd(args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	dirs, rest, err := commonFlagsArgs("add", args, env, stderr, func(*flag.FlagSet) {})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	if len(rest) > 0 {
		// Never echo the argument: it may be the link itself.
		fmt.Fprintln(stderr, "zatvor add: the link is read from standard input, never from the command line")
		return exitUnknown
	}
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprint(stderr, "Paste the link and press Enter: ")
		}
	}
	line, err := bufio.NewReaderSize(io.LimitReader(stdin, maxAddLine+1), 4096).ReadString('\n')
	if err != nil && err != io.EOF {
		fmt.Fprintf(stderr, "zatvor add: cannot read standard input: %v\n", err)
		return exitError
	}
	line = strings.TrimSpace(line)
	if line == "" || len(line) > maxAddLine {
		fmt.Fprintln(stderr, "zatvor add: expected one link on standard input")
		return exitUnknown
	}
	c, err := connect(dirs, longTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	var res struct {
		Kind         string `json:"kind"`
		Subscription struct {
			ID       string `json:"id"`
			Host     string `json:"host"`
			Title    string `json:"title"`
			Profiles int    `json:"profiles"`
		} `json:"subscription"`
		Diff struct {
			Added []string `json:"added"`
		} `json:"diff"`
	}
	if err := c.callJSON("POST", "/v1/import", map[string]string{"text": line}, &res); err != nil {
		return failCode(err, stderr, exitError)
	}
	name := res.Subscription.Title
	if name == "" {
		name = res.Subscription.Host
	}
	if name == "" {
		name = "manual list"
	}
	fmt.Fprintf(stdout, "added (%s): %s, %d profiles, %d new\n", res.Kind, name, res.Subscription.Profiles, len(res.Diff.Added))
	return exitOK
}

// ---- connect, disconnect, quit ----

func cmdConnect(args []string, env func(string) string, stdout, stderr io.Writer) int {
	dirs, rest, err := commonFlagsArgs("connect", args, env, stderr, func(*flag.FlagSet) {})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	if len(rest) != 1 {
		fmt.Fprintln(stderr, "zatvor connect: exactly one profile id is needed (see: zatvor profiles)")
		return exitUnknown
	}
	c, err := connect(dirs, longTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	var st engine.State
	if err := c.callJSON("POST", "/v1/connect", map[string]string{"profile": rest[0]}, &st); err != nil {
		return failCode(err, stderr, exitError)
	}
	printStatus(stdout, statusOf(st, nil))
	return exitOK
}

func cmdDisconnect(args []string, env func(string) string, stdout, stderr io.Writer) int {
	dirs, err := commonFlags("disconnect", args, env, stderr, func(*flag.FlagSet) {})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	c, err := connect(dirs, longTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	var st engine.State
	if err := c.callJSON("POST", "/v1/disconnect", nil, &st); err != nil {
		return failCode(err, stderr, exitError)
	}
	printStatus(stdout, statusOf(st, nil))
	return exitOK
}

func cmdQuit(args []string, env func(string) string, stdout, stderr io.Writer) int {
	dirs, err := commonFlags("quit", args, env, stderr, func(*flag.FlagSet) {})
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	c, err := connect(dirs, shortTimeout)
	if err != nil {
		return failCode(err, stderr, exitError)
	}
	if _, _, err := c.do("POST", "/v1/quit"); err != nil {
		return failCode(err, stderr, exitError)
	}
	fmt.Fprintln(stdout, "the daemon is stopping: it disconnects, restores the system proxy and exits")
	return exitOK
}
