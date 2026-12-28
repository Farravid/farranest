package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Fixtures: apt-get -s dist-upgrade on the host and the mini PC, and apt's
// history.log of a host and a VM.

func TestParseAptSimulateHost(t *testing.T) {
	pkgs := parseAptSimulate(readFixture(t, "packages/host-apt-simulate.txt"))
	if len(pkgs) != 73 {
		t.Fatalf("%d packages; apt-get says 66 upgraded and 7 new", len(pkgs))
	}
	var sec, fresh int
	by := map[string]int{}
	for i, p := range pkgs {
		by[p.Name] = i
		if p.Security {
			sec++
		}
		if p.From == "" {
			fresh++
		}
	}
	if sec != 1 || fresh != 7 {
		t.Errorf("security %d (want 1), new %d (want 7)", sec, fresh)
	}
	u := pkgs[by["uuid-runtime"]]
	if !u.Security || u.To != "2.41.5-0+deb13u1" || u.Origin != "Debian:13.8/stable, Debian-Security:13/stable-security" {
		t.Errorf("uuid-runtime: %+v", u)
	}
	l := pkgs[by["libc6"]]
	if l.From != "2.41-12+deb13u4" || l.To != "2.41-12+deb13u5" || l.Security {
		t.Errorf("libc6: %+v", l)
	}
	n := pkgs[by["nut-server"]]
	if n.To != "2.8.1-5+deb13u1" || n.Origin != "Debian:13.8/stable" {
		t.Errorf("nut-server (with '[]' at the end): %+v", n)
	}
	b := parseAptSimulate(readFixture(t, "packages/mini-apt-simulate.txt"))
	if len(b) != 1 || b[0].Name != "docker-compose-plugin" || b[0].Origin != "Docker CE:trixie" {
		t.Errorf("mini PC: %+v", b)
	}
}

func TestParseAptHistory(t *testing.T) {
	runs := parseAptHistory(bytes.NewReader(readFixture(t, "packages/atlas-history.log")), time.UTC)
	if len(runs) != 1 {
		t.Fatalf("%+v", runs)
	}
	r := runs[0]
	if r.Upgraded != 4 || r.Installed != 0 || !strings.HasPrefix(r.Command, "apt-get -y") ||
		r.Packages[0] != "docker-compose-plugin 5.7.2-1~debian.13~trixie → 5.7.3-1~debian.13~trixie" ||
		time.UnixMilli(r.Start).UTC().Format(time.DateTime) != "2026-11-18 06:12:40" || r.End-r.Start != 44000 {
		t.Errorf("%+v", r)
	}
	h := parseAptHistory(bytes.NewReader(readFixture(t, "packages/host-history.log")), time.UTC)
	if len(h) != 1 || h[0].Removed != 1 || h[0].RequestedBy != "admin (1000)" || h[0].Packages[0] != "telegraf 1.36.2-1 → —" {
		t.Errorf("purge: %+v", h)
	}
}

// Two kernels installed side by side for two machines are not newer than each other.
func TestRebootComparesOneKernelFlavour(t *testing.T) {
	for _, c := range []struct {
		running   string
		installed []string
		reboot    bool
	}{
		{"6.12.25+rpt-rpi-2712", []string{"6.12.25+rpt-rpi-2712", "6.12.25+rpt-rpi-v8"}, false},
		{"6.12.25+rpt-rpi-2712", []string{"6.12.25+rpt-rpi-2712", "6.12.34+rpt-rpi-2712", "6.12.25+rpt-rpi-v8"}, true},
		{"6.1.0-25-amd64", []string{"6.1.0-25-amd64", "6.1.0-25-cloud-amd64"}, false},
		{"6.1.0-25-cloud-amd64", []string{"6.1.0-25-cloud-amd64", "6.1.0-27-cloud-amd64"}, true},
		{"7.0.14-20-pve", []string{"6.8.0-49-generic"}, false},
	} {
		root := t.TempDir()
		os.MkdirAll(filepath.Join(root, "proc/sys/kernel"), 0o755)
		os.MkdirAll(filepath.Join(root, "boot"), 0o755)
		os.WriteFile(filepath.Join(root, "proc/sys/kernel/osrelease"), []byte(c.running+"\n"), 0o644)
		for _, k := range c.installed {
			os.WriteFile(filepath.Join(root, "boot/vmlinuz-"+k), nil, 0o644)
		}
		p := &Packages{Root: root, Now: time.Now, Exec: func(context.Context, ...string) ([]byte, error) { return nil, nil }}
		if r := p.Collect(context.Background()); r.RebootRequired != c.reboot {
			t.Errorf("%s with %v: reboot %v, newest %q", c.running, c.installed, r.RebootRequired, r.Kernel.Newest)
		}
	}
}

func TestPackagesCollect(t *testing.T) {
	root := t.TempDir()
	put := func(p string, b []byte) {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		if err := os.WriteFile(filepath.Join(root, p), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("/var/log/apt/history.log", readFixture(t, "packages/host-history.log"))
	put("/var/log/apt/history.log.1.gz", readFixture(t, "packages/host-history.log.1.gz"))
	put("/proc/sys/kernel/osrelease", []byte("7.0.14-20-pve\n"))
	for _, k := range []string{"6.17.13-21-pve", "7.0.14-20-pve", "7.0.14-29-pve"} {
		put("/boot/vmlinuz-"+k, nil)
	}
	put("/var/lib/apt/lists/deb.debian.org_debian_dists_trixie_InRelease", nil)
	p := &Packages{Root: root, Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Exec: func(_ context.Context, args ...string) ([]byte, error) {
			if strings.Join(args, " ") != "-s -o Debug::NoLocking=1 dist-upgrade" {
				t.Errorf("argumentos: %v", args)
			}
			return readFixture(t, "packages/host-apt-simulate.txt"), nil
		}}
	r := p.Collect(context.Background())
	if len(r.Pending) != 73 || r.Kernel.Running != "7.0.14-20-pve" || r.Kernel.Newest != "7.0.14-29-pve" || !r.RebootRequired || r.ListsAt == 0 {
		t.Errorf("%+v", r)
	}
	// history.log.1.gz has 13 runs; history.log one more.
	if len(r.History) != 14 || r.History[len(r.History)-1].Removed != 1 {
		t.Errorf("%d history entries", len(r.History))
	}
	for i := 1; i < len(r.History); i++ {
		if r.History[i].Start < r.History[i-1].Start {
			t.Fatal("history runs from oldest to newest")
		}
	}
	put("/proc/sys/kernel/osrelease", []byte("7.0.14-29-pve\n"))
	if r := p.Collect(context.Background()); r.RebootRequired {
		t.Error("with the newest kernel running no reboot is needed")
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"6.12.118+deb13-amd64", "6.12.115+deb13.1-amd64", 1},
		{"7.0.14-29-pve", "6.17.13-21-pve", 1},
		{"6.12.96+deb13-amd64", "6.12.101+deb13-amd64", -1},
		{"7.0.14-29-pve", "7.0.14-29-pve", 0},
	} {
		if g := compareVersions(c.a, c.b); (g > 0) != (c.want > 0) || (g < 0) != (c.want < 0) {
			t.Errorf("%s vs %s: %d", c.a, c.b, g)
		}
	}
}
