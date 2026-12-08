package server

import "testing"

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
