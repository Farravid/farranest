package agent

import (
	"strings"
	"testing"
)

const procNetDev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 900 1 0 0 0 0 0 0 900 1 0 0 0 0 0 0
enp3s0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0
 vmbr0: 300 1 0 0 0 0 0 0 300 1 0 0 0 0 0 0
tap101i0: 700 1 0 0 0 0 0 0 1500 1 0 0 0 0 0 0
fwpr101p0: 700 1 0 0 0 0 0 0 1500 1 0 0 0 0 0 0
tailscale0: 50 1 0 0 0 0 0 0 50 1 0 0 0 0 0 0
`

// On a Proxmox host a VM's traffic crosses its tap, the firewall veths and
// the NIC: only the NIC counts.
func TestNetTotalsOnlyDeviceBacked(t *testing.T) {
	rx, tx, ok := sumNetDev(strings.NewReader(procNetDev), func(n string) bool { return n == "enp3s0" })
	if !ok || rx != 1000 || tx != 2000 {
		t.Fatalf("rx %d tx %d ok %v, want only enp3s0 (1000, 2000)", rx, tx, ok)
	}
	// Nothing backed by a device (a container): all but loopback.
	rx, _, ok = sumNetDev(strings.NewReader(procNetDev), func(string) bool { return false })
	if !ok || rx != 1000+300+700+700+50 {
		t.Fatalf("fallback rx %d ok %v", rx, ok)
	}
}
