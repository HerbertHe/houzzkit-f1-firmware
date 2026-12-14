//go:build !linux

package daemon

import "net"

func isPeer(net.Conn, uint32) bool { return false }
