//go:build systemtest && windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/systest"
)

func TestMain(m *testing.M) { systest.Main(m) }

func dirSec(t *testing.T, dir string) dirSecurity {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", dir, sd)
	d, err := readDirSecurity(sd)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(fa, fb)
}

func junction(t *testing.T, link, target string) {
	t.Helper()
	if o, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, o)
	}
}

func TestSecureDirNewAndTrusted(t *testing.T) {
	systest.Require(t)
	dir := filepath.Join(t.TempDir(), "new")
	if err := secureDir(dir, true, t.Logf); err != nil {
		t.Fatal(err)
	}
	if err := dirSec(t, dir).trusted(true); err != nil {
		t.Fatalf("a directory we created is untrusted: %v", err)
	}
	if err := dirSec(t, dir).trusted(false); err == nil {
		t.Fatal("Users read ACE missing")
	}
	before, _ := os.Stat(dir)
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A trusted directory is kept as it is.
	if err := secureDir(dir, true, t.Logf); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(dir)
	if !os.SameFile(before, after) {
		t.Fatal("a trusted directory was replaced")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep")); err != nil {
		t.Fatalf("a trusted directory lost its files: %v", err)
	}
}

// TestSecureDirUntrustedMovedAside: a pre-existing directory with an
// inherited (user-writable) DACL, holding a file, a subdirectory and a
// junction to a victim directory, is moved aside and recreated; a handle
// opened before keeps pointing at the old one; the junction's target is
// untouched.
func TestSecureDirUntrustedMovedAside(t *testing.T) {
	systest.Require(t)
	base := t.TempDir()
	dir := filepath.Join(base, "pre")
	victim := filepath.Join(base, "victim")
	for _, d := range []string{filepath.Join(dir, "sub"), victim} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(dir, "planted"), filepath.Join(dir, "sub", "f"), filepath.Join(victim, "precious")} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	junction(t, filepath.Join(dir, "link"), victim)
	if dirSec(t, dir).trusted(false) == nil {
		t.Fatal("test setup: the pre-created directory is trusted")
	}
	// A user's handle, opened before, that allows the move.
	held := openDir(t, dir, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	heldID := fileID(t, held)

	if err := secureDir(dir, false, t.Logf); err != nil {
		windows.CloseHandle(held)
		t.Fatal(err)
	}
	if err := dirSec(t, dir).trusted(false); err != nil {
		t.Fatalf("recreated directory untrusted: %v", err)
	}
	now := openDir(t, dir, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	same := fileID(t, now) == heldID
	windows.CloseHandle(now)
	windows.CloseHandle(held)
	if same {
		t.Fatal("the untrusted directory was kept: the old handle reaches the new one")
	}
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 0 {
		t.Fatalf("recreated directory has %d entries (%v)", len(ents), err)
	}
	if _, err := os.Stat(filepath.Join(victim, "precious")); err != nil {
		t.Fatalf("the junction's target was deleted: %v", err)
	}
	ents, _ := os.ReadDir(base)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "pre.untrusted-") {
			t.Errorf("the moved-aside directory %s was not deleted", e.Name())
		}
	}
}

// TestSecureDirRefusesWhenCannotMoveAside: an untrusted directory that
// cannot be moved aside (a handle without FILE_SHARE_DELETE is open) makes
// the start fail; it is not used.
func TestSecureDirRefusesWhenCannotMoveAside(t *testing.T) {
	systest.Require(t)
	dir := filepath.Join(t.TempDir(), "pinned")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h := openDir(t, dir, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	defer windows.CloseHandle(h)
	if err := secureDir(dir, false, t.Logf); err == nil {
		t.Fatal("secureDir used an untrusted directory it could not move aside")
	} else {
		t.Logf("refused: %v", err)
	}
	if dirSec(t, dir).trusted(false) == nil {
		t.Fatal("the untrusted directory got our DACL")
	}
}

func openDir(t *testing.T, dir string, share uint32) windows.Handle {
	t.Helper()
	p, _ := windows.UTF16PtrFromString(dir)
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES, share, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func fileID(t *testing.T, h windows.Handle) uint64 {
	t.Helper()
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		t.Fatal(err)
	}
	return uint64(fi.FileIndexHigh)<<32 | uint64(fi.FileIndexLow)
}

func TestSecureDirRefusesReparsePoint(t *testing.T) {
	systest.Require(t)
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	junction(t, link, target)
	if err := secureDir(link, false, t.Logf); err == nil {
		t.Fatal("secureDir accepted a junction")
	}
	if !sameDir(t, link, target) {
		t.Fatal("the junction was changed")
	}
	if dirSec(t, target).trusted(false) == nil {
		t.Fatal("the junction's target got our DACL")
	}
}

func TestRemoveTreeDoesNotFollowLinks(t *testing.T) {
	systest.Require(t)
	base := t.TempDir()
	tree := filepath.Join(base, "tree")
	victim := filepath.Join(base, "victim")
	for _, d := range []string{filepath.Join(tree, "a", "b"), victim} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(victim, "precious"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "a", "b", "ro"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(tree, "a", "j"), victim)
	if err := os.Link(filepath.Join(victim, "precious"), filepath.Join(tree, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := removeTree(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("tree still there: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(victim, "precious")); err != nil || string(b) != "x" {
		t.Fatalf("victim damaged: %q %v", b, err)
	}
}
