// Package atomicfile is the one place that replaces a file safely: a temp
// file in the same directory, written, fsynced, closed, then renamed over the
// target, and the directory fsynced where the OS allows. A crash or an error
// at any step leaves the old file intact and no temp file behind.
package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// ErrRefuseEmpty is returned by Write and WriteWithBackup when data is empty
// and the file to replace is not: that is almost always a bug upstream
// (a failed read or an unset value), not an intent to wipe the file.
var ErrRefuseEmpty = errors.New("atomicfile: refusing to replace a non-empty file with empty data")

// Options tunes Replace for callers with extra needs. The zero value writes a
// 0600 file through a temp file named ".<base>.*.tmp".
type Options struct {
	// Perm is the file mode; zero means 0600. Where chmod is unsupported
	// (Windows) it is skipped.
	Perm fs.FileMode
	// Pattern is the os.CreateTemp pattern for the temp file; empty means
	// "." + base + ".*.tmp".
	Pattern string
	// Prepare runs on the closed temp file before the rename (for example to
	// restrict its ACL). An error aborts the write.
	Prepare func(tmp string) error
	// BeforeRename runs last, after the temp file is complete. An error
	// aborts the write and the temp file is removed.
	BeforeRename func() error
}

// Write replaces path with data. Empty data over a non-empty file is
// ErrRefuseEmpty.
func Write(path string, data []byte, perm fs.FileMode) error {
	return write(path, data, Options{Perm: perm})
}

// WriteWithBackup is Write, after copying the current file (if any) to bak.
// The backup is itself written atomically. The refusal of empty data is
// checked before the backup is touched, so a refused write keeps the last
// good backup.
func WriteWithBackup(path string, data []byte, perm fs.FileMode, bak string) error {
	cur, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(data) == 0 && len(cur) > 0 {
			return ErrRefuseEmpty
		}
		if err := Replace(bak, cur, Options{Perm: perm}); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return write(path, data, Options{Perm: perm})
}

func write(path string, data []byte, o Options) error {
	if len(data) == 0 {
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			return ErrRefuseEmpty
		}
	}
	return Replace(path, data, o)
}

// Replace is Write without the empty-data refusal and with Options.
func Replace(path string, data []byte, o Options) (err error) {
	perm := o.Perm
	if perm == 0 {
		perm = 0o600
	}
	pattern := o.Pattern
	if pattern == "" {
		pattern = "." + filepath.Base(path) + ".*.tmp"
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	closed := false
	defer func() {
		if err != nil {
			if !closed {
				f.Close()
			}
			os.Remove(tmp)
		}
	}()
	if err = f.Chmod(perm); err != nil {
		if !errors.Is(err, errors.ErrUnsupported) && runtime.GOOS != "windows" {
			return err
		}
		err = nil
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	closed = true
	if err = f.Close(); err != nil {
		return err
	}
	if o.Prepare != nil {
		if err = o.Prepare(tmp); err != nil {
			return err
		}
	}
	if o.BeforeRename != nil {
		if err = o.BeforeRename(); err != nil {
			return err
		}
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	SyncDir(dir)
	return nil
}

// SyncDir flushes a directory's entries, best effort. Windows cannot fsync a
// directory; there a rename is durable once it returns.
func SyncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}
