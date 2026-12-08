package server

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tokenStatistics is TOKEN_STATISTICS.
type tokenStatistics struct {
	TokenID            windows.LUID
	AuthenticationID   windows.LUID
	ExpirationTime     int64
	TokenType          uint32
	ImpersonationLevel uint32
	DynamicCharged     uint32
	DynamicAvailable   uint32
	GroupCount         uint32
	PrivilegeCount     uint32
	ModifiedID         windows.LUID
}

// LogonKey is the hex form of a logon session LUID used in owner keys and
// by Deps.Sessions.
func LogonKey(l windows.LUID) string {
	return fmt.Sprintf("%08x%08x", uint32(l.HighPart), l.LowPart)
}

func tokenSID(t windows.Token) (string, error) {
	u, err := t.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("token user: %w", err)
	}
	return u.User.Sid.String(), nil
}

func tokenSession(t windows.Token) (uint32, error) {
	var s, n uint32
	if err := windows.GetTokenInformation(t, windows.TokenSessionId, (*byte)(unsafe.Pointer(&s)), uint32(unsafe.Sizeof(s)), &n); err != nil {
		return 0, fmt.Errorf("token session: %w", err)
	}
	return s, nil
}

func tokenLogon(t windows.Token) (string, error) {
	var st tokenStatistics
	var n uint32
	if err := windows.GetTokenInformation(t, windows.TokenStatistics, (*byte)(unsafe.Pointer(&st)), uint32(unsafe.Sizeof(st)), &n); err != nil {
		return "", fmt.Errorf("token statistics: %w", err)
	}
	return LogonKey(st.AuthenticationID), nil
}

// processToken returns the user SID and session of the process of h
// (which needs PROCESS_QUERY_LIMITED_INFORMATION).
func processToken(h windows.Handle) (sid string, session uint32, err error) {
	var t windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t); err != nil {
		return "", 0, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer t.Close()
	if sid, err = tokenSID(t); err != nil {
		return "", 0, err
	}
	if session, err = tokenSession(t); err != nil {
		return "", 0, err
	}
	return sid, session, nil
}

// tokenIntegrity is the RID of the token's mandatory integrity label.
func tokenIntegrity(t windows.Token) (uint32, error) {
	var n uint32
	_ = windows.GetTokenInformation(t, windows.TokenIntegrityLevel, nil, 0, &n)
	if n < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) {
		return 0, fmt.Errorf("token integrity: size %d", n)
	}
	buf := make([]byte, n)
	if err := windows.GetTokenInformation(t, windows.TokenIntegrityLevel, &buf[0], n, &n); err != nil {
		return 0, fmt.Errorf("token integrity: %w", err)
	}
	sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])).Label.Sid
	c := sid.SubAuthorityCount()
	if c == 0 {
		return 0, fmt.Errorf("token integrity: label %s has no RID", sid)
	}
	return sid.SubAuthority(uint32(c - 1)), nil
}
