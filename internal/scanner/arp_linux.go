//go:build linux

package scanner

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// arpSweep asks every target on iface who has it and collects replies until
// wait has passed since the last request. Needs CAP_NET_RAW.
func arpSweep(ctx context.Context, iface *net.Interface, src net.IP, targets []net.IP, wait time.Duration) (map[string]Hit, error) {
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, int(htons(unix.ETH_P_ARP)))
	if err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return nil, ErrNoRawSocket
		}
		return nil, err
	}
	defer unix.Close(fd)
	ll := &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ARP), Ifindex: iface.Index}
	if err := unix.Bind(fd, ll); err != nil {
		return nil, err
	}
	tv := unix.NsecToTimeval((100 * time.Millisecond).Nanoseconds())
	unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	dst := &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ARP), Ifindex: iface.Index, Halen: 6}
	copy(dst.Addr[:], broadcast)
	recv := func(buf []byte) (int, error) {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		return n, err
	}
	send := func(t net.IP) { unix.Sendto(fd, ARPRequest(iface.HardwareAddr, src, t), 0, dst) }
	return sweepARP(ctx, recv, send, targets, wait), nil
}

// neighbors reads the kernel ARP table (/proc/net/arp): devices this host
// already talked to, available without any privilege.
func neighbors() (map[string]string, error) {
	b, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	return ParseProcARP(string(b)), nil
}

// ParseProcARP keeps complete entries (flags 0x2) with a real MAC.
func ParseProcARP(s string) map[string]string {
	out := map[string]string{}
	for i, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 6 || f[2] == "0x0" {
			continue
		}
		if mac := normMAC(f[3]); mac != "" && mac != "00:00:00:00:00:00" {
			out[f[0]] = mac
		}
	}
	return out
}
