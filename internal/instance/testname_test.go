package instance

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/appdir"
)

// The product's lock name does not change: with the test variable unset it
// is the same as ever.
func TestDefaultNameUnchanged(t *testing.T) {
	t.Setenv(TestInstanceEnv, "")
	dirs := appdir.Layout(filepath.Join(t.TempDir(), "d"))
	want := filepath.Join(dirs.Run, "instance.lock")
	if runtime.GOOS == "windows" {
		want = "Zatvor"
	}
	if got := Name(dirs); got != want {
		t.Fatalf("Name = %q, want %q", got, want)
	}
}

func TestTestInstanceNameIsHonouredOnlyWhenValid(t *testing.T) {
	dirs := appdir.Layout(filepath.Join(t.TempDir(), "d"))
	t.Setenv(TestInstanceEnv, "pkg-1234_x")
	if got := testName(); got != "ZatvorTest-pkg-1234_x" {
		t.Fatalf("testName = %q", got)
	}
	if runtime.GOOS == "windows" && Name(dirs) != "ZatvorTest-pkg-1234_x" {
		t.Fatalf("Name = %q, want the test name", Name(dirs))
	}
	for _, bad := range []string{`a\b`, "a b", "x/y", "naïve"} {
		t.Setenv(TestInstanceEnv, bad)
		if testName() != "" {
			t.Errorf("%q accepted", bad)
		}
	}
	t.Setenv(TestInstanceEnv, "")
	if testName() != "" {
		t.Error("an empty value is a name")
	}
}
