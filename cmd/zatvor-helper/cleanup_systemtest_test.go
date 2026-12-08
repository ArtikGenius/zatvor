//go:build systemtest && windows

package main

import (
	"bytes"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/nettest"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/helper/wfp"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

// TestCleanupRemovesOurFilters: --cleanup deletes the filters a block left
// (ruling R3-3), and the blocked copy reaches the network again.
func TestCleanupRemovesOurFilters(t *testing.T) {
	systest.Require(t)
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	exe := nettest.CopyCurl(t)
	lan := nettest.Serve(t, nettest.PrimaryIPv4(t))
	e, err := wfp.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	t.Cleanup(func() { _ = e.Cleanup() })
	rs := rules.Compile("systemtest", u.User.Sid.String(), []rules.GroupBlock{{Group: "g", Paths: []string{exe}, Level: rules.LevelProxyOnly}})
	if err := e.Apply(rs); err != nil {
		t.Fatal(err)
	}
	if c := nettest.Curl(t, exe, lan.URL); !nettest.Blocked(c) {
		t.Fatalf("not blocked before --cleanup (curl exit %d)", c)
	}

	var out, errb bytes.Buffer
	if code := run([]string{"--cleanup"}, func(string) string { return "" }, &out, &errb); code != 0 {
		t.Fatalf("--cleanup exit %d: %s", code, errb.String())
	}
	if n, err := e.Count(); err != nil || n != 0 {
		t.Fatalf("after --cleanup: %d filters of our provider (%v)", n, err)
	}
	if c := nettest.Curl(t, exe, lan.URL); c != 0 {
		t.Fatalf("still blocked after --cleanup (curl exit %d)", c)
	}
}
