//go:build systemtest && windows

// Package nettest has the helpers of the WFP and connection-reset system
// tests: a copy of curl.exe under a unique name (the only executable those
// tests ever block), local listeners and the runner's primary IPv4 address.
// Nothing here needs the internet.
package nettest

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// SystemCurl is Windows' own curl.exe.
func SystemCurl(t testing.TB) string {
	t.Helper()
	p := filepath.Join(os.Getenv("SystemRoot"), "System32", "curl.exe")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("system curl: %v", err)
	}
	return p
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CopyCurl copies curl.exe to %TEMP%\zatvor-wfp-<rand>\c<rand>.exe and
// removes the directory when the test ends.
func CopyCurl(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(os.TempDir(), "zatvor-wfp-"+randHex(6))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dst := filepath.Join(dir, "c"+randHex(6)+".exe")
	b, err := os.ReadFile(SystemCurl(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o700); err != nil {
		t.Fatal(err)
	}
	return dst
}

// PrimaryIPv4 is the runner's own IPv4 address on its main interface (the
// source address of its default route), not loopback.
func PrimaryIPv4(t testing.TB) netip.Addr {
	t.Helper()
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil { // no packet is sent
		a := c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
		c.Close()
		if a.Is4() && !a.IsLoopback() && !a.IsUnspecified() {
			return a
		}
	}
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := ifc.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok {
					ip = ip.Unmap()
					if ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
						return ip
					}
				}
			}
		}
	}
	t.Fatal("no primary IPv4 address")
	return netip.Addr{}
}

// Server is a local HTTP listener that counts the connections it accepted.
type Server struct {
	URL      string
	Port     uint16
	Accepted atomic.Int64
}

// Serve listens on addr:0 and answers "ok" until the test ends.
func Serve(t testing.TB, addr netip.Addr) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", netip.AddrPortFrom(addr, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	ap := ln.Addr().(*net.TCPAddr).AddrPort()
	s.Port = ap.Port()
	s.URL = "http://" + ap.String() + "/"
	hs := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }),
		ConnState: func(_ net.Conn, st http.ConnState) {
			if st == http.StateNew {
				s.Accepted.Add(1)
			}
		},
	}
	go hs.Serve(ln)
	t.Cleanup(func() { _ = hs.Close() })
	return s
}

// Curl runs exe (a curl) against url and returns its exit code: 0 is a
// connection that worked; 7 (cannot connect) and 28 (timeout) are blocks.
func Curl(t testing.TB, exe, url string) int {
	t.Helper()
	code, err := TryCurl(exe, url)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// TryCurl is Curl for goroutines other than the test's: it returns an error
// instead of failing the test.
func TryCurl(exe, url string) (int, error) {
	cmd := exec.Command(exe, "-s", "-o", "NUL", "--noproxy", "*", "--max-time", "3", url)
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		return ee.ExitCode(), nil
	}
	return -1, fmt.Errorf("running %s: %w", exe, err)
}

// SyncBuffer is an io.Writer safe to read while a process writes to it.
type SyncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *SyncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *SyncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Blocked reports whether a curl exit code is a refused or timed-out connect.
func Blocked(code int) bool { return code == 7 || code == 28 }

// WaitFor polls cond every 20 ms until it is true or d passes.
func WaitFor(d time.Duration, cond func() bool) bool {
	end := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
