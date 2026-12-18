package scanner

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
)

var broadcast = net.HardwareAddr{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// ARPRequest builds an Ethernet frame asking who has target, from (srcMAC, srcIP).
func ARPRequest(srcMAC net.HardwareAddr, srcIP, target net.IP) []byte {
	b := make([]byte, 42)
	copy(b[0:6], broadcast)
	copy(b[6:12], srcMAC)
	binary.BigEndian.PutUint16(b[12:14], 0x0806) // ARP
	binary.BigEndian.PutUint16(b[14:16], 1)      // Ethernet
	binary.BigEndian.PutUint16(b[16:18], 0x0800) // IPv4
	b[18], b[19] = 6, 4
	binary.BigEndian.PutUint16(b[20:22], 1) // request
	copy(b[22:28], srcMAC)
	copy(b[28:32], srcIP.To4())
	// target hardware address stays zero
	copy(b[38:42], target.To4())
	return b
}

var errNotReply = errors.New("not an ARP reply")

// ParseARPReply reads an Ethernet frame and returns the sender of an ARP reply.
func ParseARPReply(frame []byte) (net.IP, net.HardwareAddr, error) {
	if len(frame) < 42 || binary.BigEndian.Uint16(frame[12:14]) != 0x0806 {
		return nil, nil, errNotReply
	}
	a := frame[14:]
	if binary.BigEndian.Uint16(a[0:2]) != 1 || binary.BigEndian.Uint16(a[2:4]) != 0x0800 || a[4] != 6 || a[5] != 4 || binary.BigEndian.Uint16(a[6:8]) != 2 {
		return nil, nil, errNotReply
	}
	mac := net.HardwareAddr(bytes.Clone(a[8:14]))
	ip := net.IP(bytes.Clone(a[14:18]))
	if bytes.Equal(mac, make([]byte, 6)) {
		return nil, nil, errNotReply
	}
	return ip, mac, nil
}
