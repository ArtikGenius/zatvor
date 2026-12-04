//go:build !windows

package protect

func tcpConns() []tcpConn { return nil }
