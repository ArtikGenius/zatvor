//go:build systemtest && windows

package pipe_test

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/pipe"
	"github.com/ArtikGenius/zatvor/internal/systest"
)

func TestMain(m *testing.M) { systest.Main(m) }

func uniqueName(t *testing.T) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return `\\.\pipe\zatvor-helper-test-` + hex.EncodeToString(b)
}

// listen starts a listener whose accepted connections are closed at once.
func listen(t *testing.T, name string) (*pipe.Listener, chan error) {
	t.Helper()
	ln, err := pipe.Listen(name, pipe.SDDL)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				done <- err
				return
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return ln, done
}

func open(name string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, access, 0, nil, windows.OPEN_EXISTING, 0, 0)
}

func TestPipeDACLNoRemote(t *testing.T) {
	systest.Require(t)
	name := uniqueName(t)
	listen(t, name)

	// The DACL, read through a client handle.
	h, err := open(name, windows.READ_CONTROL)
	if err != nil {
		t.Fatalf("local open: %v", err)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	windows.CloseHandle(h)
	if err != nil {
		t.Fatalf("GetSecurityInfo: %v", err)
	}
	t.Logf("pipe security descriptor: %s", sd.String())
	ctl, _, err := sd.Control()
	if err != nil || ctl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("DACL not protected (control %#x, %v)", ctl, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("no DACL: %v", err)
	}
	allowed := map[windows.WELL_KNOWN_SID_TYPE]bool{
		windows.WinLocalSystemSid: true, windows.WinBuiltinAdministratorsSid: true, windows.WinInteractiveSid: true,
	}
	const fileCreatePipeInstance = 0x4
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Errorf("ACE %d: type %d", i, ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		var kind windows.WELL_KNOWN_SID_TYPE
		found := false
		for k := range allowed {
			if sid.IsWellKnown(k) {
				kind, found = k, true
			}
		}
		if !found {
			t.Errorf("ACE %d grants %s, not SYSTEM/Administrators/Interactive", i, sid)
			continue
		}
		if kind == windows.WinInteractiveSid {
			for _, bad := range []windows.ACCESS_MASK{fileCreatePipeInstance, windows.WRITE_DAC, windows.WRITE_OWNER, windows.GENERIC_ALL, windows.GENERIC_WRITE} {
				if ace.Mask&bad != 0 {
					t.Errorf("interactive users get %#x (mask %#x)", bad, ace.Mask)
				}
			}
		}
	}

	// Remote clients are rejected: the same pipe through the SMB loopback.
	short := strings.TrimPrefix(name, `\\.\pipe\`)
	for _, host := range []string{"localhost", "127.0.0.1"} {
		rh, err := open(`\\`+host+`\pipe\`+short, windows.GENERIC_READ|windows.GENERIC_WRITE)
		if err == nil {
			windows.CloseHandle(rh)
			t.Fatalf("remote open through %s succeeded", host)
		}
		t.Logf("remote open through %s refused: %v", host, err)
	}
	// And a local client still connects.
	lc, err := pipe.Dial(name, 5*time.Second)
	if err != nil {
		t.Fatalf("local Dial after remote attempts: %v", err)
	}
	lc.Close()
}

func TestListenRefusesTakenName(t *testing.T) {
	systest.Require(t)
	name := uniqueName(t)
	listen(t, name)
	if ln, err := pipe.Listen(name, pipe.SDDL); err == nil {
		ln.Close()
		t.Fatal("a second Listen on a name we hold succeeded")
	}
}

func TestCloseWakesAccept(t *testing.T) {
	systest.Require(t)
	ln, done := listen(t, uniqueName(t))
	time.Sleep(100 * time.Millisecond) // Accept is blocked in ConnectNamedPipe
	ln.Close()
	select {
	case err := <-done:
		if !errors.Is(err, pipe.ErrClosed) {
			t.Fatalf("Accept returned %v, want ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept still blocked after Close")
	}
}

// TestReadDeadline: a silent client cannot hold a server read past the
// deadline, and the connection still works after a timed-out read.
func TestReadDeadline(t *testing.T) {
	systest.Require(t)
	name := uniqueName(t)
	ln, err := pipe.Listen(name, pipe.SDDL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	accepted := make(chan *pipe.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			t.Error(err)
			close(accepted)
			return
		}
		accepted <- c
	}()
	cl, err := pipe.Dial(name, 5*time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()
	sc := <-accepted
	if sc == nil {
		t.FailNow()
	}
	defer sc.Close()
	if pid, err := sc.ClientPID(); err != nil || pid != uint32(os.Getpid()) {
		t.Fatalf("ClientPID = %d, %v", pid, err)
	}
	if pid, err := cl.ServerPID(); err != nil || pid != uint32(os.Getpid()) {
		t.Fatalf("ServerPID = %d, %v", pid, err)
	}
	sc.SetDeadline(time.Now().Add(200 * time.Millisecond))
	start := time.Now()
	buf := make([]byte, 4)
	if _, err := sc.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Read with no data: %v, want os.ErrDeadlineExceeded", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Read returned after %v", d)
	}
	sc.SetDeadline(time.Time{})
	if _, err := cl.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(sc, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("read after timeout: %q %v", buf, err)
	}
	if _, err := sc.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(cl, buf); err != nil || string(buf) != "pong" {
		t.Fatalf("client read: %q %v", buf, err)
	}
	// A closed client ends the server's read with io.EOF.
	cl.Close()
	if _, err := sc.Read(buf); err != io.EOF {
		t.Fatalf("read after client close: %v, want io.EOF", err)
	}
}
