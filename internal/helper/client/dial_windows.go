//go:build windows

package client

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/helper/pipe"
)

func defaultDial() (Conn, error) {
	c, err := pipe.Dial(pipe.DefaultName, DialTimeout)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// defaultVerify (R3-2): the pipe server must run as LocalSystem, or
// anything that squatted the pipe name would receive our block set.
func defaultVerify(c Conn) error {
	pc, ok := c.(*pipe.Conn)
	if !ok {
		return errors.New("not a pipe connection")
	}
	pid, err := pc.ServerPID()
	if err != nil {
		return err
	}
	sid, err := processUserSID(pid)
	if err != nil {
		return err
	}
	return checkSystemSID(sid)
}

// processUserSID is the token user SID of process pid.
func processUserSID(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	var t windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t); err != nil {
		return "", fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer t.Close()
	u, err := t.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("token user: %w", err)
	}
	return u.User.Sid.String(), nil
}
