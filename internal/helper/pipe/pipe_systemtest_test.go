//go:build systemtest && windows

package pipe_test

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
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
	lh, err := open(name, windows.GENERIC_READ|windows.GENERIC_WRITE)
	if err != nil {
		t.Fatalf("local open after remote attempts: %v", err)
	}
	windows.CloseHandle(lh)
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
