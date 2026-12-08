package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
)

// The helper's directories under %ProgramData%: %ProgramData%\Zatvor gives
// Users read and traverse, the helper directory gives them nothing. The
// owner is SYSTEM when the helper runs as the service (an elevated console
// run, which may not set SYSTEM as owner, uses Administrators).

// usersReadMask is FILE_GENERIC_READ | FILE_TRAVERSE (0x1200a9).
const usersReadMask = 0x1200a9

// dirSDDL is the security descriptor a directory is created with.
func dirSDDL(owner string, usersRead bool) string {
	s := "O:" + owner + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	if usersRead {
		s += fmt.Sprintf("(A;OICI;%#x;;;BU)", usersReadMask)
	}
	return s
}

type sidKind int

const (
	sidOther sidKind = iota
	sidSystem
	sidAdmins
	sidUsers
)

// aceInfo is one DACL entry, reduced to what the trust check needs.
type aceInfo struct {
	allow bool    // ACCESS_ALLOWED_ACE; false is ACCESS_DENIED_ACE
	other bool    // any other ACE type
	sid   sidKind // whose
	mask  uint32
}

// dirSecurity is an existing directory's owner and DACL.
type dirSecurity struct {
	owner     sidKind
	hasDACL   bool
	protected bool
	aces      []aceInfo
}

// trusted says whether an existing directory can only have been created or
// changed by SYSTEM or Administrators: owner SYSTEM or Administrators, a
// protected DACL that allows only SYSTEM and Administrators (and Users
// read, where usersRead). Anything else may have been open to a user, who
// could still hold a handle or have planted links in it.
func (d dirSecurity) trusted(usersRead bool) error {
	switch {
	case d.owner != sidSystem && d.owner != sidAdmins:
		return errors.New("owner is not SYSTEM or Administrators")
	case !d.hasDACL:
		return errors.New("no DACL")
	case !d.protected:
		return errors.New("the DACL inherits")
	}
	for i, a := range d.aces {
		switch {
		case a.other:
			return fmt.Errorf("ACE %d: not an allow or deny ACE", i)
		case !a.allow:
			// A deny ACE takes access away.
		case a.sid == sidSystem || a.sid == sidAdmins:
		case a.sid == sidUsers && usersRead && a.mask&^usersReadMask == 0:
		default:
			return fmt.Errorf("ACE %d allows %#x to someone other than SYSTEM or Administrators", i, a.mask)
		}
	}
	return nil
}

// asideName is where an untrusted directory is moved before it is
// recreated: dir.untrusted-<16 random hex digits>.
func asideName(dir string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return dir + ".untrusted-" + hex.EncodeToString(b)
}
