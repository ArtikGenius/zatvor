//go:build systemtest && windows

package connreset_test

import (
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/helper/connreset"
	"github.com/ArtikGenius/zatvor/internal/helper/nettest"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

func TestMain(m *testing.M) { systest.Main(m) }

// trickle is a listener that answers every connection with an endless,
// slow HTTP body and records when a connection's write fails.
type trickle struct {
	url   string
	conns chan *conn
}

type conn struct {
	closedAt atomic.Int64 // unix nanos of the first failed write; 0 while open
}

func (c *conn) closed() bool { return c.closedAt.Load() != 0 }

func serveTrickle(t *testing.T, addr netip.Addr) *trickle {
	t.Helper()
	ln, err := net.Listen("tcp", netip.AddrPortFrom(addr, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	tr := &trickle{url: "http://" + ln.Addr().String() + "/", conns: make(chan *conn, 8)}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			c := &conn{}
			tr.conns <- c
			go func() {
				defer nc.Close()
				buf := make([]byte, 1024)
				_, _ = nc.Read(buf) // the request
				if _, err := fmt.Fprint(nc, "HTTP/1.1 200 OK\r\nContent-Length: 1000000000\r\n\r\n"); err != nil {
					c.closedAt.Store(time.Now().UnixNano())
					return
				}
				for {
					if _, err := nc.Write([]byte{'x'}); err != nil {
						c.closedAt.Store(time.Now().UnixNano())
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
			}()
		}
	}()
	return tr
}

// download starts exe downloading url forever and returns the process and
// the server side of its connection.
func download(t *testing.T, exe string, tr *trickle) (*exec.Cmd, *conn) {
	t.Helper()
	cmd := exec.Command(exe, "-s", "-o", "NUL", "--noproxy", "*", tr.url)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	select {
	case c := <-tr.conns:
		time.Sleep(200 * time.Millisecond) // the connection is established on both sides
		return cmd, c
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never connected to %s", exe, tr.url)
	}
	return nil, nil
}

// TestResetKillsEstablished: Reset ends the copy's connection to the
// primary IPv4 listener within 1 s, and touches neither another process's
// connection nor a loopback connection of a process it was given.
func TestResetKillsEstablished(t *testing.T) {
	systest.Require(t)
	exe := nettest.CopyCurl(t)
	lan := serveTrickle(t, nettest.PrimaryIPv4(t))
	lo := serveTrickle(t, netip.MustParseAddr("127.0.0.1"))

	target, cTarget := download(t, exe, lan)
	_, cOther := download(t, exe, lan) // another pid: not given to Reset
	loop, cLoop := download(t, exe, lo)

	start := time.Now()
	n, err := connreset.Reset([]int{target.Process.Pid, loop.Process.Pid})
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if n != 1 {
		t.Fatalf("Reset reset %d connections, want 1", n)
	}
	if !nettest.WaitFor(time.Second, cTarget.closed) {
		t.Fatalf("the server did not see the connection closed within 1 s")
	}
	t.Logf("closed after %s", time.Duration(cTarget.closedAt.Load()-start.UnixNano()))
	time.Sleep(time.Second)
	if cOther.closed() {
		t.Fatal("another process's connection was reset")
	}
	if cLoop.closed() {
		t.Fatal("a loopback connection was reset")
	}
}
