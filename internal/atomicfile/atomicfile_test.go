package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestWriteReplaces(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	for _, want := range []string{"one", "second"} {
		if err := Write(p, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(p); string(got) != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
	if n := names(t, filepath.Dir(p)); len(n) != 1 {
		t.Fatalf("leftovers: %v", n)
	}
}

func TestWriteRefusesEmptyOverData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := Write(p, nil, 0o600); err != nil { // empty over absent is fine
		t.Fatal(err)
	}
	if err := Write(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(p, nil, 0o600); !errors.Is(err, ErrRefuseEmpty) {
		t.Fatalf("err = %v, want ErrRefuseEmpty", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "x" {
		t.Fatalf("file changed: %q", got)
	}
	// Replace is the caller's explicit choice to allow it.
	if err := Replace(p, nil, Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestCrashBeforeRenameKeepsOld(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := Write(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err := Replace(p, []byte("new"), Options{BeforeRename: func() error { return boom }})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "old" {
		t.Fatalf("got %q, want old", got)
	}
	if n := names(t, filepath.Dir(p)); len(n) != 1 {
		t.Fatalf("temp file left: %v", n)
	}
	err = Replace(p, []byte("new"), Options{Prepare: func(string) error { return boom }})
	if !errors.Is(err, boom) || len(names(t, filepath.Dir(p))) != 1 {
		t.Fatalf("prepare failure: %v %v", err, names(t, filepath.Dir(p)))
	}
}

func TestBackupKeptBeforeReplace(t *testing.T) {
	dir := t.TempDir()
	p, bak := filepath.Join(dir, "f"), filepath.Join(dir, "f.bak")
	if err := WriteWithBackup(p, []byte("one"), 0o600, bak); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bak); !os.IsNotExist(err) {
		t.Fatalf("backup of a missing file: %v", err)
	}
	if err := WriteWithBackup(p, []byte("two"), 0o600, bak); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bak); string(got) != "one" {
		t.Fatalf("bak = %q", got)
	}
	// A refused write leaves both files as they were.
	if err := WriteWithBackup(p, nil, 0o600, bak); !errors.Is(err, ErrRefuseEmpty) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(bak); string(got) != "one" {
		t.Fatalf("bak clobbered: %q", got)
	}
	if got, _ := os.ReadFile(p); string(got) != "two" {
		t.Fatalf("file changed: %q", got)
	}
}
