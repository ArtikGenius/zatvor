package client

import "fmt"

// SystemSID is LocalSystem, the account the helper service runs as.
const SystemSID = "S-1-5-18"

// checkSystemSID is the pure part of the server check (R3-2): the pipe
// server's token user must be LocalSystem.
func checkSystemSID(sid string) error {
	if sid != SystemSID {
		return fmt.Errorf("pipe server runs as %s, not LocalSystem", sid)
	}
	return nil
}
