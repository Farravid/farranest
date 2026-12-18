package agent

import (
	"strings"
	"testing"
)

func TestParseRoute(t *testing.T) {
	const table = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	0001A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
`
	if got := parseRoute(strings.NewReader(table)); got != "192.168.1.1" {
		t.Fatalf("gateway %q", got)
	}
	if got := parseRoute(strings.NewReader("Iface\tDestination\n")); got != "" {
		t.Fatalf("no default route: %q", got)
	}
}

func TestSkipIface(t *testing.T) {
	for name, skip := range map[string]bool{
		"lo": true, "docker0": true, "br-1a2b": true, "veth12": true, "virbr0": true,
		"eth0": false, "enp3s0": false, "wlp0s20f3": false, "tailscale0": false, "wg0": false, "lowpan0": false,
	} {
		if got := skipIface(name); got != skip {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
