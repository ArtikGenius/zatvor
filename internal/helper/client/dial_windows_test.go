//go:build windows

package client

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestProcessUserSIDOwn(t *testing.T) {
	sid, err := processUserSID(uint32(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if sid != u.User.Sid.String() {
		t.Fatalf("sid %s, want %s", sid, u.User.Sid)
	}
}
