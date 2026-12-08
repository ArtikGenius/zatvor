package main

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// dirOwner is the owner the helper gives its directories: SYSTEM when it
// runs as SYSTEM (the service), else Administrators (an elevated console
// run may not make SYSTEM the owner).
func dirOwner() string {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err == nil && u.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		return "SY"
	}
	return "BA"
}

// secureDir makes dir a directory that only SYSTEM and Administrators can
// have created or changed, with the DACL of dirSDDL.
//
// A new directory is created with that security descriptor
// (CreateDirectory with SECURITY_ATTRIBUTES), so it is never open to users,
// not even for a moment. An existing one is used only if it is a plain
// directory (a reparse point is refused) whose owner and DACL are trusted
// (dirSecurity.trusted); its DACL is then set again. An untrusted one (a
// user may pre-create folders in %ProgramData% and keep handles to them or
// plant links in them) is moved aside to a random name and recreated; its
// contents are then deleted without following links. If it cannot be
// moved aside, the helper refuses to start.
func secureDir(dir string, usersRead bool, logf func(string, ...any)) error {
	sd, err := windows.SecurityDescriptorFromString(dirSDDL(dirOwner(), usersRead))
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	p16, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		err := windows.CreateDirectory(p16, sa)
		if err == nil {
			return nil
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
		why, err := checkExisting(p16, dir, sd, usersRead)
		if err != nil {
			return err
		}
		if why == nil {
			return nil
		}
		if attempt > 0 {
			return fmt.Errorf("%s: still untrusted after moving it aside: %v", dir, why)
		}
		aside := asideName(dir)
		a16, err := windows.UTF16PtrFromString(aside)
		if err != nil {
			return err
		}
		if err := windows.MoveFileEx(p16, a16, 0); err != nil {
			return fmt.Errorf("%s is untrusted (%v) and cannot be moved aside: %w", dir, why, err)
		}
		logf("helper: %s was untrusted (%v); moved it to %s", dir, why, aside)
		if err := removeTree(aside); err != nil {
			logf("helper: deleting %s: %v", aside, err)
		}
	}
}

// checkExisting looks at an existing dir through a handle that does not
// follow reparse points. It returns why the directory is untrusted (nil if
// it is trusted, and then its DACL is set again), or an error to refuse
// the start.
func checkExisting(p16 *uint16, dir string, sd *windows.SECURITY_DESCRIPTOR, usersRead bool) (why error, err error) {
	h, err := windows.CreateFile(p16, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, fmt.Errorf("%s is a reparse point (a link someone planted?): refusing to use it", dir)
	}
	cur, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, fmt.Errorf("%s: reading its security: %w", dir, err)
	}
	sec, err := readDirSecurity(cur)
	if err != nil {
		return err, nil
	}
	if why := sec.trusted(usersRead); why != nil {
		return why, nil
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return nil, fmt.Errorf("%s: setting its DACL: %w", dir, err)
	}
	return nil, nil
}

func kindOf(s *windows.SID) sidKind {
	switch {
	case s == nil:
		return sidOther
	case s.IsWellKnown(windows.WinLocalSystemSid):
		return sidSystem
	case s.IsWellKnown(windows.WinBuiltinAdministratorsSid):
		return sidAdmins
	case s.IsWellKnown(windows.WinBuiltinUsersSid):
		return sidUsers
	}
	return sidOther
}

func readDirSecurity(sd *windows.SECURITY_DESCRIPTOR) (dirSecurity, error) {
	var d dirSecurity
	owner, _, err := sd.Owner()
	if err != nil {
		return d, fmt.Errorf("owner: %w", err)
	}
	d.owner = kindOf(owner)
	ctl, _, err := sd.Control()
	if err != nil {
		return d, err
	}
	d.protected = ctl&windows.SE_DACL_PROTECTED != 0
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return d, nil // no DACL: untrusted
	}
	d.hasDACL = true
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return d, err
		}
		a := aceInfo{mask: uint32(ace.Mask), sid: kindOf((*windows.SID)(unsafe.Pointer(&ace.SidStart)))}
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			a.allow = true
		case windows.ACCESS_DENIED_ACE_TYPE:
		default:
			a.other = true
		}
		d.aces = append(d.aces, a)
	}
	return d, nil
}

// Deleting a tree that a user may still change: every entry is opened
// relative to its parent's handle with FILE_OPEN_REPARSE_POINT, so a link
// (or a directory swapped for one) is deleted itself, never followed.

const maxTreeDepth = 64

type fileDispositionInfoEx struct{ Flags uint32 }
type fileDispositionInfo struct{ DeleteFile bool }

// removeTree deletes path and everything under it, best effort.
func removeTree(path string) error {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p16, windows.DELETE|windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return removeHandle(h, 0)
}

func removeHandle(h windows.Handle, depth int) error {
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return err
	}
	var errs []error
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		if depth >= maxTreeDepth {
			return errors.New("directory tree too deep")
		}
		names, err := listDir(h)
		if err != nil {
			return err
		}
		for _, name := range names {
			ch, err := openRelative(h, name)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
				continue
			}
			if err := removeHandle(ch, depth+1); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
			windows.CloseHandle(ch)
		}
	}
	if err := deleteHandle(h); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// listDir lists the names in the directory of h (FILE_LIST_DIRECTORY).
func listDir(h windows.Handle) ([]string, error) {
	buf := make([]uint64, 8<<10) // 64 KiB, 8-byte aligned
	var names []string
	for {
		err := windows.GetFileInformationByHandleEx(h, windows.FileFullDirectoryInfo, (*byte)(unsafe.Pointer(&buf[0])), uint32(len(buf)*8))
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return names, nil
		}
		if err != nil {
			return names, err
		}
		// FILE_FULL_DIR_INFO: NextEntryOffset at 0, FileNameLength (bytes)
		// at 60, FileName at 68.
		base := unsafe.Pointer(&buf[0])
		for off := uintptr(0); ; {
			e := unsafe.Add(base, off)
			next := *(*uint32)(e)
			n := *(*uint32)(unsafe.Add(e, 60)) / 2
			name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Add(e, 68)), n))
			if name != "." && name != ".." {
				names = append(names, name)
			}
			if next == 0 {
				break
			}
			off += uintptr(next)
		}
	}
}

// openRelative opens name in the directory of dir without following a
// reparse point.
func openRelative(dir windows.Handle, name string) (windows.Handle, error) {
	us, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: dir, ObjectName: us}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var iosb windows.IO_STATUS_BLOCK
	var h windows.Handle
	// Directories need FILE_LIST_DIRECTORY; it is FILE_READ_DATA on a
	// file, which a running image may not share, so files get DELETE only.
	for _, access := range []uint32{windows.DELETE | windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES, windows.DELETE | windows.FILE_READ_ATTRIBUTES} {
		err = windows.NtCreateFile(&h, access|windows.SYNCHRONIZE, &oa, &iosb, nil, 0,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
			windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_FOR_BACKUP_INTENT, 0, 0)
		if err == nil {
			return h, nil
		}
	}
	return 0, err
}

// deleteHandle deletes the file or (empty) directory of h: POSIX semantics
// where the system has them, so the name is gone at once.
func deleteHandle(h windows.Handle) error {
	ex := fileDispositionInfoEx{Flags: windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE}
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&ex)), uint32(unsafe.Sizeof(ex))); err == nil {
		return nil
	}
	d := fileDispositionInfo{DeleteFile: true}
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, (*byte)(unsafe.Pointer(&d)), uint32(unsafe.Sizeof(d)))
}
