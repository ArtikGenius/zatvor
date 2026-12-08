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

// CallerCheck is the real Deps.Admit and Deps.Verify: a client is served
// only if its process image is Dir\zatvord.exe (Full) or Dir\zatvor.exe
// (CLI). The client's raw image path (QueryFullProcessImageName), with
// only its 8.3 short names expanded (GetLongPathName), is compared
// case-insensitively with the trusted file's GetFinalPathNameByHandle
// path; the client's path is never opened or resolved through links,
// because the client may control the directories on it (a junction swapped
// in after start would resolve to the trusted file). The
// owner is the impersonated client token's user SID and logon LUID; its
// session is the token's session. The process token must have the same
// SID and session as the impersonation token.
type CallerCheck struct {
	Dir string // the helper's own directory, or a test's
}

// Admit checks the client's image right after accept; it needs nothing
// from the client.
func (cc CallerCheck) Admit(c Conn) error {
	pc, ok := c.(PipeConn)
	if !ok {
		return errors.New("not a pipe connection")
	}
	_, h, _, err := cc.client(pc)
	if err != nil {
		return err
	}
	windows.CloseHandle(h)
	return nil
}

// client opens the client process and matches its image.
func (cc CallerCheck) client(pc PipeConn) (pid uint32, h windows.Handle, full bool, err error) {
	pid, err = pc.ClientPID()
	if err != nil {
		return 0, 0, false, err
	}
	h, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, 0, false, fmt.Errorf("client pid %d: OpenProcess: %w", pid, err)
	}
	image, err := processImage(h)
	if err == nil {
		full, err = cc.match(image)
	}
	if err != nil {
		windows.CloseHandle(h)
		return 0, 0, false, fmt.Errorf("client pid %d: %w", pid, err)
	}
	return pid, h, full, nil
}

func (cc CallerCheck) Verify(c Conn) (Client, error) {
	pc, ok := c.(PipeConn)
	if !ok {
		return Client{}, errors.New("not a pipe connection")
	}
	pid, h, full, err := cc.client(pc)
	if err != nil {
		return Client{}, err
	}
	defer windows.CloseHandle(h)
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

// match reports whether the raw image path is the trusted daemon (true) or
// CLI (false); anything else is an error. The client's path only has its
// 8.3 names expanded (longPath); only the trusted side is resolved.
func (cc CallerCheck) match(image string) (full bool, err error) {
	if cc.Dir == "" {
		return false, errors.New("no trusted directory")
	}
	return matchImage(image, longPath, func(name string) (string, error) {
		return finalPath(filepath.Join(cc.Dir, name))
	})
}

// longPath is GetLongPathName: 8.3 short components expanded to their long
// names. It looks each component up in its parent directory and returns
// the entry's own long name, so a junction or symbolic link on the path
// stays as named and is never replaced by its target (unlike
// GetFinalPathNameByHandle, which must never see a client's path).
func longPath(p string) (string, error) {
	p16, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(p16, &buf[0], uint32(len(buf)))
	if err != nil {
		return "", fmt.Errorf("GetLongPathName: %w", err)
	}
	if n == 0 || int(n) >= len(buf) {
		return "", errors.New("GetLongPathName: path too long")
	}
	return windows.UTF16ToString(buf[:n]), nil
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
