package server

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// PipeConn is a pipe connection that can tell who its client is
// (internal/helper/pipe.Conn).
type PipeConn interface {
	Conn
	ClientPID() (uint32, error)
	Impersonate(func(windows.Token) error) error
}

// Executable names the caller check trusts, in the helper's directory.
const (
	DaemonExe = "zatvord.exe" // full access
	CLIExe    = "zatvor.exe"  // hello and status only
)

// CallerCheck is the real Deps.Verify: a client is served only if its
// process image is Dir\zatvord.exe (Full) or Dir\zatvor.exe (CLI),
// compared case-insensitively after GetFinalPathNameByHandle on both. The
// owner is the impersonated client token's user SID and logon LUID; its
// session is the token's session. The process token must have the same
// SID and session as the impersonation token.
type CallerCheck struct {
	Dir string // the helper's own directory, or a test's
}

func (cc CallerCheck) Verify(c Conn) (Client, error) {
	pc, ok := c.(PipeConn)
	if !ok {
		return Client{}, errors.New("not a pipe connection")
	}
	pid, err := pc.ClientPID()
	if err != nil {
		return Client{}, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return Client{}, fmt.Errorf("client pid %d: OpenProcess: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	image, err := processImage(h)
	if err != nil {
		return Client{}, fmt.Errorf("client pid %d: %w", pid, err)
	}
	full, err := cc.match(image)
	if err != nil {
		return Client{}, fmt.Errorf("client pid %d: %w", pid, err)
	}
	psid, psession, err := processToken(h)
	if err != nil {
		return Client{}, fmt.Errorf("client pid %d: %w", pid, err)
	}
	var cl Client
	err = pc.Impersonate(func(t windows.Token) error {
		var err error
		if cl.SID, err = tokenSID(t); err != nil {
			return err
		}
		if cl.Session, err = tokenSession(t); err != nil {
			return err
		}
		logon, err := tokenLogon(t)
		if err != nil {
			return err
		}
		cl.Owner = OwnerKey(cl.SID, logon)
		return nil
	})
	if err != nil {
		return Client{}, fmt.Errorf("client pid %d: impersonation: %w", pid, err)
	}
	if !strings.EqualFold(cl.SID, psid) || cl.Session != psession {
		return Client{}, fmt.Errorf("client pid %d: pipe identity differs from the process token", pid)
	}
	cl.Full = full
	return cl, nil
}

// match reports whether image is the trusted daemon (true) or CLI (false);
// anything else is an error.
func (cc CallerCheck) match(image string) (full bool, err error) {
	if cc.Dir == "" {
		return false, errors.New("no trusted directory")
	}
	got, err := finalPath(image)
	if err != nil {
		return false, fmt.Errorf("client image: %w", err)
	}
	for _, c := range []struct {
		name string
		full bool
	}{{DaemonExe, true}, {CLIExe, false}} {
		want, err := finalPath(filepath.Join(cc.Dir, c.name))
		if err != nil {
			continue // not installed
		}
		if strings.EqualFold(got, want) {
			return c.full, nil
		}
	}
	return false, errors.New("client image is not a trusted Zatvor executable")
}

// GetFinalPathNameByHandle flags.
const (
	fileNameNormalized = 0x0
	volumeNameDOS      = 0x0
)

// processImage is QueryFullProcessImageName (Win32 form).
func processImage(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", fmt.Errorf("QueryFullProcessImageName: %w", err)
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// finalPath resolves p through GetFinalPathNameByHandle (links, junctions,
// 8.3 names and case resolved).
func finalPath(p string) (string, error) {
	p16, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p16, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", fmt.Errorf("open: %w", err)
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalized|volumeNameDOS)
	if err != nil {
		return "", fmt.Errorf("GetFinalPathNameByHandle: %w", err)
	}
	if int(n) >= len(buf) {
		return "", errors.New("GetFinalPathNameByHandle: path too long")
	}
	return windows.UTF16ToString(buf[:n]), nil
}
