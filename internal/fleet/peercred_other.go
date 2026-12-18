//go:build !linux

package fleet

import "net"

// peerUID: -1, unknown on this system.
func peerUID(net.Conn) (int, error) { return -1, nil }
