// Command child is the helper process that testguard.Spawn starts. It
// writes its handshake file, then optionally counts, starts a grandchild
// or holds a TCP connection. It is never run by hand: without
// ZATVOR_TEST_TOKEN and ZATVOR_GUARD_DIR it exits at once.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// grandchildDir is testguard.GrandchildDir: where the grandchild writes its
// handshake, inside this child's own handshake directory.
const grandchildDir = "grandchild"

func main() {
	counter := flag.String("counter", "", "write an incrementing counter to this file every 50 ms")
	spawn := flag.Bool("spawn", false, "start a grandchild (this program again) that lives while this child does")
	gcounter := flag.String("grandchild-counter", "", "the grandchild's -counter")
	dial := flag.String("dial", "", "keep a TCP connection to this host:port open (dialled again when it closes)")
	life := flag.Duration("life", 10*time.Minute, "exit after this long (a backstop in case the parent cannot kill us)")
	window := flag.Bool("window", false, "open a visible top-level window (Windows) and exit when it gets WM_CLOSE; -counter starts once it is up")
	ignoreClose := flag.Bool("window-ignore-close", false, "like -window, but ignore WM_CLOSE (an app waiting on a prompt)")
	flag.Parse()

	token, dir := os.Getenv("ZATVOR_TEST_TOKEN"), os.Getenv("ZATVOR_GUARD_DIR")
	if token == "" || dir == "" {
		fmt.Fprintln(os.Stderr, "child: ZATVOR_TEST_TOKEN or ZATVOR_GUARD_DIR not set; run only via testguard.Spawn")
		os.Exit(2)
	}
	if err := handshake(dir, token); err != nil {
		fmt.Fprintln(os.Stderr, "child: handshake:", err)
		os.Exit(1)
	}

	// Exit when the parent closes stdin or dies.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()

	if *spawn {
		if err := startGrandchild(dir, *gcounter, *life); err != nil {
			fmt.Fprintln(os.Stderr, "child: grandchild:", err)
			os.Exit(1)
		}
	}
	if *dial != "" {
		go hold(*dial)
	}

	if *window || *ignoreClose {
		// The counter starts once the window is up, so a test that sees it
		// advance knows the window is there.
		ready := func() {
			go func() {
				count(*counter, *life)
				os.Exit(0)
			}()
		}
		if err := runWindow(*ignoreClose, ready); err != nil {
			fmt.Fprintln(os.Stderr, "child: window:", err)
			os.Exit(1)
		}
		os.Exit(0) // the window was closed
	}
	count(*counter, *life)
}

// count writes an incrementing counter to path (when not empty) every
// 50 ms until life has passed.
func count(counter string, life time.Duration) {
	deadline := time.Now().Add(life)
	for n := 1; time.Now().Before(deadline); n++ {
		if counter != "" {
			if err := os.WriteFile(counter, []byte(strconv.Itoa(n)+"\n"), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, "child: counter:", err)
				os.Exit(1)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// startGrandchild starts this program again with its handshake directory
// in dir/grandchild. Its stdin is a pipe this child never closes: it exits
// when this child is gone.
func startGrandchild(dir, counter string, life time.Duration) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	gdir := filepath.Join(dir, grandchildDir)
	if err := os.MkdirAll(gdir, 0o700); err != nil {
		return err
	}
	args := []string{"-life", life.String()}
	if counter != "" {
		args = append(args, "-counter", counter)
	}
	cmd := exec.Command(exe, args...)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ZATVOR_GUARD_DIR=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "ZATVOR_GUARD_DIR="+gdir)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	keep = stdin
	go func() { _ = cmd.Wait() }()
	return nil
}

// keep is the grandchild's stdin, never closed while this child lives.
var keep io.Closer

// hold keeps a connection to addr open, dialling again after it closes.
func hold(addr string) {
	for {
		c, err := net.DialTimeout("tcp", addr, 10*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "child: dial:", err)
			time.Sleep(time.Second)
			continue
		}
		_, _ = io.Copy(io.Discard, c) // returns when the peer closes it
		_ = c.Close()
	}
}

// handshake writes the token to <dir>/handshake (the path
// testguard.handshakeFile builds) via a fresh temp file in dir and a rename,
// so a reader never sees a partial token.
func handshake(dir, token string) error {
	f, err := os.CreateTemp(dir, "handshake-*.tmp")
	if err != nil {
		return err
	}
	_, werr := f.WriteString(token + "\n")
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(f.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, "handshake")); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return nil
}
