package instance

import (
	"os"
	"strings"
)

// TestInstanceEnv names a test-only instance: when it is set (and valid) the
// Windows lock name is "ZatvorTest-<value>" instead of "Zatvor", so test
// packages that start real daemons in parallel do not collide on the
// per-user mutex. The product never sets it and nothing reads it for any
// other purpose; unset, Name is exactly what it always was.
const TestInstanceEnv = "ZATVOR_TEST_INSTANCE"

// testName is the lock name for TestInstanceEnv, or "" when it is unset or
// not made of letters, digits, '-' and '_' (at most 64 of them).
func testName() string {
	v := os.Getenv(TestInstanceEnv)
	if v == "" || len(v) > 64 || strings.Trim(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		return ""
	}
	return "ZatvorTest-" + v
}
