package hostscan

import (
	"bufio"
	"strings"
	"testing"
)

const procNetTCP = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:01BD 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31337 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0CEA 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 4242 1 0000000000000000 100 0 0 10 0
   2: 0A00A8C0:A0D2 0101A8C0:01BB 01 00000000:00000000 00:00000000 00000000  1000        0 999 1 0000000000000000 20 4 30 10 -1
`

func TestParseProcNetTCP(t *testing.T) {
	got := ParseProcNetTCP(bufio.NewScanner(strings.NewReader(procNetTCP)), false)
	if len(got) != 2 {
		t.Fatalf("only LISTEN sockets: %+v", got)
	}
	if p := got["31337"]; p.Port != 445 || p.Address != "0.0.0.0" || p.Loopback() {
		t.Fatalf("samba: %+v", p)
	}
	if p := got["4242"]; p.Port != 3306 || p.Address != "127.0.0.1" || !p.Loopback() {
		t.Fatalf("loopback: %+v", p)
	}
}

func TestUnitFromCgroup(t *testing.T) {
	cases := map[string]string{
		"0::/system.slice/smbd.service\n":                                                       "smbd.service",
		"0::/system.slice/docker-0123abcd.scope\n":                                              "",
		"0::/system.slice/containerd.service/kubepods\n":                                        "",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/foo.service\n":              "",
		"12:pids:/system.slice/cockpit.service\n1:name=systemd:/system.slice/cockpit.service\n": "cockpit.service",
	}
	for in, want := range cases {
		if got := UnitFromCgroup(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
