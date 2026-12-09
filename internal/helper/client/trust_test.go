package client

import "testing"

func TestCheckSystemSID(t *testing.T) {
	if err := checkSystemSID(SystemSID); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"", "S-1-5-19", "S-1-5-21-1-2-3-1001", "s-1-5-18"} {
		if checkSystemSID(sid) == nil {
			t.Errorf("%q accepted", sid)
		}
	}
}
