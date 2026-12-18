//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// A fake /proc: two containers share one network namespace (a client behind
// gluetun), a third has its own and talks only to the LAN.
func TestEgressSampleAttributesSharedNamespace(t *testing.T) {
	root := t.TempDir()
	idA := "aaaa000000000000000000000000000000000000000000000000000000000001"
	idB := "bbbb000000000000000000000000000000000000000000000000000000000002"
	idC := "cccc000000000000000000000000000000000000000000000000000000000003"
	shared := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   1: 0B12A8C0:A1B2 2A2A468E:01BB 01 00000000:00000000 00:00000000 00000000     0        0 2001 1 0 20 4 30 10 -1
   2: 0B12A8C0:A1B3 08080808:0035 01 00000000:00000000 00:00000000 00000000     0        0 2002 1 0 20 4 30 10 -1
`
	lan := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   1: 0B12A8C0:A1B2 9612A8C0:01BB 01 00000000:00000000 00:00000000 00000000     0        0 3001 1 0 20 4 30 10 -1
`
	mk := func(pid, ns, cid, table string, socks ...string) {
		d := filepath.Join(root, pid)
		for _, sub := range []string{"ns", "net", "fd"} {
			if err := os.MkdirAll(filepath.Join(d, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		os.Symlink("net:["+ns+"]", filepath.Join(d, "ns", "net"))
		os.WriteFile(filepath.Join(d, "net", "tcp"), []byte(table), 0o644)
		os.WriteFile(filepath.Join(d, "cgroup"), []byte("0::/system.slice/docker-"+cid+".scope\n"), 0o644)
		for i, s := range socks {
			os.Symlink("socket:["+s+"]", filepath.Join(d, "fd", string(rune('3'+i))))
		}
		os.Symlink("/dev/null", filepath.Join(d, "fd", "0"))
	}
	mk("100", "1", idA, shared, "2001")
	mk("200", "1", idB, shared, "2002")
	mk("300", "2", idC, lan, "3001")

	w := &EgressWatcher{Proc: root}
	got := w.sample()
	if len(got[owner{container: idA}]) != 1 || got[owner{container: idA}][0].remote.String() != "142.70.42.42:443" {
		t.Fatalf("A: %+v", got)
	}
	if len(got[owner{container: idB}]) != 1 || got[owner{container: idB}][0].remote.String() != "8.8.8.8:53" {
		t.Fatalf("B: %+v", got)
	}
	if len(got[owner{container: idC}]) != 0 {
		t.Fatalf("C talks only to the LAN: %+v", got[owner{container: idC}])
	}
}
