//go:build !windows

package protect

import "os"

// UserEnv reads a variable of this process's environment.
func UserEnv(key string) string { return os.Getenv(key) }
