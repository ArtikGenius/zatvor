//go:build systemtest

// Command testserver is a CI-only local VLESS Reality server for the
// Windows installer test (installer/test-msi.ps1). It reuses the e2e
// package's server setup: a fresh set of keys, an HTTPS target for Reality,
// an HTTP echo and one pinned-Xray Reality + Vision server, all on
// 127.0.0.1 only. It has the build tag systemtest, so a plain
// "go build ./..." and "go test ./..." never see it.
//
// Usage (from the repository root):
//
//	go build -tags systemtest -o testserver.exe ./tools/testserver
//	testserver.exe -xray path\to\xray.exe [-templates testdata/e2e]
//
// Flags:
//
//	-xray       the Xray binary (default: env ZATVOR_XRAY)
//	-templates  the server config templates (default: testdata/e2e)
//
// Stdout, one line each, flushed before the next:
//
//	vless://...      a share link of the server (the only secret; never logged)
//	echo <host:port> the HTTP echo behind it: GET /ip answers the caller's address
//	ready            everything listens
//
// It then serves until killed (interrupt, SIGTERM or stdin closing); the
// servers stop on the way out. It refuses to run unless env CI is "true",
// like the system tests (internal/systest).
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/e2e"
	"github.com/ArtikGenius/zatvor/internal/link"
)

func main() { os.Exit(run()) }

func run() int {
	xray := flag.String("xray", os.Getenv("ZATVOR_XRAY"), "the Xray binary (default: env ZATVOR_XRAY)")
	templates := flag.String("templates", "testdata/e2e", "the server config templates")
	flag.Parse()
	if os.Getenv("CI") != "true" {
		fmt.Fprintln(os.Stderr, "testserver runs only on CI runners (env CI is not \"true\")")
		return 2
	}
	if *xray == "" {
		fmt.Fprintln(os.Stderr, "testserver: -xray or ZATVOR_XRAY is needed")
		return 2
	}
	// The starters run Xray from a temp directory: paths must be absolute.
	var err error
	if *xray, err = filepath.Abs(*xray); err != nil {
		fmt.Fprintln(os.Stderr, "testserver:", err)
		return 2
	}
	if *templates, err = filepath.Abs(*templates); err != nil {
		fmt.Fprintln(os.Stderr, "testserver:", err)
		return 2
	}
	e2e.SetTemplateDir(*templates)

	t := &tb{}
	defer t.runCleanups()
	keys := e2e.NewKeys(t, *xray)
	echo := e2e.StartEcho(t)
	target := e2e.StartTLSEcho(t, keys)
	srv := e2e.StartReality(t, *xray, keys, target.Addr)
	if t.failed {
		return 1
	}
	n := link.Node{
		Scheme:  "vless",
		Remark:  "ci test server",
		Address: "127.0.0.1",
		Port:    srv.Port,
		Params: map[string]string{
			"id":         keys.UUID,
			"encryption": "none",
			"flow":       "xtls-rprx-vision",
			"security":   "reality",
			"sni":        e2e.RealitySNI,
			"fp":         "chrome",
			"pbk":        keys.RealityPublic,
			"sid":        keys.ShortID,
			"type":       "tcp",
		},
	}
	fmt.Println(link.Export(n))
	fmt.Println("echo", echo.Addr)
	fmt.Println("ready")

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() { // the parent closing our stdin ends us as well
		buf := make([]byte, 1)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				stop <- os.Interrupt
				return
			}
		}
	}()
	<-stop
	return 0
}

// tb is the part of testing.TB the e2e starters use, outside a test:
// failures print (never the keys, which the starters do not log) and
// cleanups run in reverse order on exit.
type tb struct {
	testing.TB // nil: any method not below panics
	cleanups   []func()
	failed     bool
}

func (t *tb) Helper() {}

func (t *tb) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }

func (t *tb) TempDir() string {
	dir, err := os.MkdirTemp("", "zatvor-testserver-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func (t *tb) Errorf(format string, a ...any) {
	t.failed = true
	fmt.Fprintf(os.Stderr, "testserver: "+format+"\n", a...)
}

func (t *tb) Fatal(a ...any) {
	t.Errorf("%s", fmt.Sprint(a...))
	t.runCleanups()
	os.Exit(1)
}

func (t *tb) Fatalf(format string, a ...any) {
	t.Errorf(format, a...)
	t.runCleanups()
	os.Exit(1)
}

func (t *tb) runCleanups() {
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
	t.cleanups = nil
}
