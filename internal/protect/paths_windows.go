//go:build windows

package protect

import (
	"os"

	"golang.org/x/sys/windows/registry"
)

// UserEnv reads a variable of the user's environment as a new terminal
// would see it: HKCU\Environment first (read only), else this process's
// environment.
func UserEnv(key string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		if v, _, err := k.GetStringValue(key); err == nil && v != "" {
			return v
		}
	}
	return os.Getenv(key)
}
