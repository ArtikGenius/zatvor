package server

import (
	"errors"
	"strings"
	"testing"
)

func TestSameImagePath(t *testing.T) {
	trusted := `\\?\C:\Program Files\Zatvor\zatvord.exe`
	for _, tc := range []struct {
		image string
		want  bool
	}{
		{`C:\Program Files\Zatvor\zatvord.exe`, true},
		{`c:\program files\zatvor\ZATVORD.EXE`, true},
		{`\\?\C:\Program Files\Zatvor\zatvord.exe`, true},
		// Never resolved: any other spelling is refused.
		{`C:\Users\u\x\zatvord.exe`, false},
		{`C:\PROGRA~1\Zatvor\zatvord.exe`, false},
		{`C:\Program Files\Zatvor\..\Zatvor\zatvord.exe`, false},
		{`C:\Program Files\Zatvor\zatvord.exe.`, false},
		{`C:\Program Files\Zatvor\zatvord.exe `, false},
		{`C:\Program Files\Zatvor/zatvord.exe`, false},
		{`C:\Program Files\Zatvor\zatvord.exe:ads`, false},
		{`\\?\GLOBALROOT\Device\HarddiskVolume3\Program Files\Zatvor\zatvord.exe`, false},
		{``, false},
	} {
		if got := sameImagePath(tc.image, trusted); got != tc.want {
			t.Errorf("sameImagePath(%q) = %v, want %v", tc.image, got, tc.want)
		}
	}
	// UNC forms: \\?\UNC\server\share is \\server\share.
	if !sameImagePath(`\\srv\share\zatvord.exe`, `\\?\UNC\srv\share\zatvord.exe`) {
		t.Error("UNC long form not matched")
	}
	if sameImagePath(`C:\x\zatvord.exe`, ``) {
		t.Error("empty trusted path matched")
	}
}

// TestMatchImageShortNames: the client's raw image path may carry 8.3
// names (the Windows runner's temp directory is C:\Users\RUNNER~1\...);
// expanding them (GetLongPathName) matches the trusted path, while a
// failed expansion, a junction-named component or another directory is
// refused.
func TestMatchImageShortNames(t *testing.T) {
	const dir = `C:\Users\runneradmin\AppData\Local\Temp\T1\001\trust`
	trusted := func(name string) (string, error) {
		if name == CLIExe {
			return "", errors.New("not installed")
		}
		return `\\?\` + dir + `\` + name, nil
	}
	long := map[string]string{
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\trust\zatvord.exe`:  dir + `\zatvord.exe`,
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\trust\ZATVOR~1.EXE`: dir + `\zatvord.exe`,
		// A junction x -> trust stays x: GetLongPathName never follows it.
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\x\zatvord.exe`:     `C:\Users\runneradmin\AppData\Local\Temp\T1\001\x\zatvord.exe`,
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\other\zatvord.exe`: `C:\Users\runneradmin\AppData\Local\Temp\T1\001\other\zatvord.exe`,
	}
	expand := func(p string) (string, error) {
		if l, ok := long[p]; ok {
			return l, nil
		}
		if strings.Contains(p, "~") {
			return "", errors.New("GetLongPathName: file not found")
		}
		return p, nil
	}
	for image, want := range map[string]bool{
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\trust\zatvord.exe`:  true,
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\trust\ZATVOR~1.EXE`: true,
		dir + `\zatvord.exe`: true,
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\x\zatvord.exe`:     false,
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\other\zatvord.exe`: false,
		`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\gone\zatvord.exe`:  false, // expansion fails
		dir + `\zatvor.exe`: false, // CLI not installed
		``:                  false,
	} {
		full, err := matchImage(image, expand, trusted)
		if got := err == nil; got != want || (got && !full) {
			t.Errorf("matchImage(%q) = %v, %v; want accepted=%v (full)", image, full, err, want)
		}
	}
	// An expansion error refuses even when the raw path is the trusted one.
	fail := func(string) (string, error) { return "", errors.New("access denied") }
	if _, err := matchImage(dir+`\zatvord.exe`, fail, trusted); err == nil {
		t.Error("accepted a client whose image path could not be expanded")
	}
	// The CLI matches as CLI.
	both := func(name string) (string, error) { return dir + `\` + name, nil }
	if full, err := matchImage(`C:\Users\RUNNER~1\AppData\Local\Temp\T1\001\trust\zatvord.exe`, expand, both); err != nil || !full {
		t.Errorf("daemon: %v, %v", full, err)
	}
	if full, err := matchImage(dir+`\zatvor.exe`, expand, both); err != nil || full {
		t.Errorf("CLI: %v, %v; want not full", full, err)
	}
}
