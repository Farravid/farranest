package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/farravid/farranest/internal/agentproto"
)

// procTree writes a /proc.
func procTree(t *testing.T, files map[string]string, links map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, s := range files {
		f := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for p, to := range links {
		f := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.Symlink(to, f); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func stat(pid int, name, state string, ticks, rssPages int) string {
	return fmt.Sprintf("%d (%s) %s 1 1 1 0 -1 0 0 0 0 0 %d 0 0 0 20 0 1 0 500 1000 %d 0 0", pid, name, state, ticks, rssPages)
}

func TestLookProcesses(t *testing.T) {
	id := strings.Repeat("c", 64)
	root := procTree(t, map[string]string{
		"stat": "cpu 1\nbtime 1700000000\n", "meminfo": "MemTotal:       2048 kB\n",
		"10/stat": stat(10, "my (odd) app", "S", 100, 50), "10/cmdline": "/usr/bin/app\x00--password\x00hunter22\x00", "10/cgroup": "0::/system.slice/app.service",
		"11/stat": stat(11, "db", "D", 100, 500), "11/cmdline": "", "11/cgroup": "0::/system.slice/docker-" + id + ".scope",
		"12/stat": "garbage", "self/stat": "x",
	}, nil)
	a := lookAgent()
	a.look.Proc = root
	go func() {
		time.Sleep(300 * time.Millisecond)
		os.WriteFile(filepath.Join(root, "10/stat"), []byte(stat(10, "my (odd) app", "R", 150, 50)), 0o644)
	}()
	var out agentproto.LookProcesses
	if err := ask(t, a, "look.processes", nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 2 || out.MemBytes != 2<<20 || len(out.ByCPU) != 1 || len(out.ByMemory) != 2 || len(out.Blocked) != 1 {
		t.Fatalf("%+v", out)
	}
	p := out.ByCPU[0]
	if p.Name != "my (odd) app" || p.CPUPct < 20 || p.CPUPct > 51 || p.Unit != "app.service" || p.Started != 1700000005000 || p.Command != "/usr/bin/app --password ‹hidden›" {
		t.Errorf("%+v", p)
	}
	if b := out.Blocked[0]; b.PID != 11 || b.Container != id || out.ByMemory[0].PID != 11 {
		t.Errorf("%+v", b)
	}
}

const mountinfo = `1 0 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
2 1 0:5 / /proc rw - proc proc rw
3 1 0:40 / /mnt/nas rw - nfs4 nas.home.arpa:/data rw
4 1 0:41 / /mnt/lazy rw - autofs systemd-1 rw
5 1 8:1 /srv /srv/bind rw - ext4 /dev/sda1 rw
6 1 8:2 / /mnt/my\040disk ro - xfs /dev/sdb1 rw
7 1 0:50 / /var/lib/docker/overlay2/x/merged rw - overlay overlay rw
8 1 0:51 / /mnt/share rw - cifs //user:hunter22@nas/share rw
`

func TestLookDiskWithADeadMount(t *testing.T) {
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": mountinfo,
		"fstab": "# x\n/dev/sda1 / ext4 defaults 0 1\nUUID=1 /mnt/gone/ ext4 defaults 0 2\n/dev/sr0 /cdrom udf noauto 0 0\nUUID=2 none swap sw 0 0\nnas:/data /mnt/lazy nfs x-systemd.automount 0 0\n"}, nil)
	a.look.sys.fstab = filepath.Join(a.look.Proc, "fstab")
	a.look.sys.wait = 50 * time.Millisecond
	dead := make(chan struct{})
	defer close(dead)
	calls := make(chan string, 100)
	a.look.sys.statfs = func(p string, st *unix.Statfs_t) error {
		calls <- p
		switch p {
		case "/mnt/nas":
			<-dead
		case "/mnt/share":
			return syscall.EHOSTDOWN
		}
		*st = unix.Statfs_t{Bsize: 4096, Frsize: 4096, Blocks: 100, Bfree: 40, Bavail: 30, Files: 1000, Ffree: 0}
		return nil
	}
	for round := range 2 {
		start := time.Now()
		var out agentproto.LookDisk
		if err := ask(t, a, "look.disk", nil, &out); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("the dead mount held the answer %v", d)
		}
		got := map[string]string{}
		for _, f := range out.Filesystems {
			got[f.Mount] = f.State
			if strings.Contains(f.Device, "hunter") {
				t.Errorf("a password in %q", f.Device)
			}
			if f.Mount == "/" && (f.UsedBytes != 60*4096 || f.FreeBytes != 30*4096 || f.Inodes != 1000 || f.InodesUsed != 1000) {
				t.Errorf("%+v", f)
			}
			if f.Mount == "/mnt/my disk" && !f.ReadOnly {
				t.Error("read-only mount not told")
			}
		}
		want := map[string]string{"/": "ok", "/mnt/nas": "timeout", "/mnt/lazy": "idle", "/mnt/my disk": "ok", "/mnt/share": "error", "/mnt/gone": "unmounted"}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("round %d: %v", round, got)
		}
	}
	n := 0
	for range len(calls) { // not closed: the stuck call is still running
		if <-calls == "/mnt/nas" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the dead mount was asked %d times", n)
	}
}

func TestLookUsage(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 3<<20)
	for i := range big {
		big[i] = byte(i)
	}
	for _, p := range []string{"a/b/c/d/big.bin", "nas/never.bin", "small/x.bin"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), big, 0o644)
	}
	os.Link(filepath.Join(dir, "small/x.bin"), filepath.Join(dir, "small/same.bin"))
	os.Symlink("/etc", filepath.Join(dir, "link"))
	f, _ := os.Create(filepath.Join(dir, "gone.log"))
	defer f.Close()
	for range 5 {
		f.Write(big)
	}
	f.Sync()
	os.Remove(f.Name())
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{
		"1/mountinfo": "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 0:40 / " + dir + "/nas rw - nfs4 nas:/x rw\n", "20/comm": "logger\n"}, nil)
	a.look.sys.statfs = func(string, *unix.Statfs_t) error { return nil }
	var out agentproto.LookUsage
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: dir}, &out); err != nil {
		t.Fatal(err)
	}
	sizes := map[string]uint64{}
	for _, x := range append(out.Folders, out.Files...) {
		sizes[strings.TrimPrefix(x.Path, dir)] = x.Bytes
	}
	if out.Mount != "/" || out.Truncated || sizes["/a/b/c"] < 3<<20 || sizes["/a"] < 3<<20 || sizes["/small"] < 3<<20 || sizes["/small"] > 4<<20 {
		t.Errorf("%+v", out)
	}
	for p := range sizes {
		if strings.HasPrefix(p, "/nas") || strings.HasPrefix(p, "/link") || p == "/a/b/c/d" {
			t.Errorf("it went into %s", p)
		}
	}
	// The real /proc: this very process keeps the deleted file.
	rows, _ := a.look.mountTable()
	real := &Look{}
	if !slices.ContainsFunc(real.deleted(context.Background(), rows), func(d agentproto.LookDeleted) bool { return d.PID == os.Getpid() && d.Path == f.Name() }) {
		t.Error("the deleted file still open was not found")
	}
	for _, p := range []string{dir + "/nas", dir + "/nas/deep", dir + "/link", dir + "/link/ssh", dir + "/missing", dir + "/small/x.bin"} {
		if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: p}, nil); err == nil {
			t.Errorf("%s was walked", p)
		}
	}
	a.look.sys.budget = 3
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: dir}, &out); err != nil || !out.Truncated {
		t.Errorf("no limit: %+v %v", out, err)
	}
}

func TestLookPorts(t *testing.T) {
	head := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	row := func(local, rem, st, inode string) string {
		return "   0: " + local + " " + rem + " " + st + " 00000000:00000000 00:00000000 00000000     0        0 " + inode + " 1\n"
	}
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{
		"net/tcp":   head + row("0100007F:1F90", "00000000:0000", "0A", "101") + row("0100007F:1F91", "0100007F:0050", "01", "102") + row("00000000:0801", "00000000:0000", "0A", "0"),
		"net/udp":   head + row("00000000:0035", "00000000:0000", "07", "103") + row("00000000:0036", "0100007F:0050", "01", "104"),
		"30/comm":   "app\n",
		"30/cgroup": "0::/system.slice/app.service",
		"31/comm":   "app\n",
	}, map[string]string{"30/fd/3": "socket:[101]", "30/fd/4": "socket:[103]", "30/fd/5": "socket:[102]", "31/fd/3": "socket:[101]"})
	var out agentproto.LookPorts
	if err := ask(t, a, "look.ports", nil, &out); err != nil {
		t.Fatal(err)
	}
	want := []agentproto.LookPort{
		{Proto: "udp", Address: "0.0.0.0", Port: 53, PID: 30, Process: "app", Unit: "app.service"},
		{Proto: "tcp", Address: "0.0.0.0", Port: 2049},
		{Proto: "tcp", Address: "127.0.0.1", Port: 8080, PID: 30, Process: "app", Unit: "app.service"},
	}
	if !slices.Equal(out.Ports, want) {
		t.Errorf("%+v", out.Ports)
	}
}

type fakeBus struct {
	units []unitStatus
	props map[string]map[string]any
}

func (b fakeBus) Units(context.Context) ([]unitStatus, error) { return b.units, nil }
func (b fakeBus) Enabled(context.Context) (map[string]string, error) {
	return map[string]string{"app.service": "enabled", "tpl@.service": "static"}, nil
}
func (b fakeBus) Properties(_ context.Context, u string) (map[string]any, error) {
	if p := b.props[u]; p != nil {
		return p, nil
	}
	return map[string]any{"LoadState": "not-found"}, nil
}

func TestLookUnits(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(dir, "app.service")
	os.WriteFile(unit, []byte("[Service]\nEnvironment=DB_PASSWORD=hunter22\nExecStart=/usr/bin/app\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "shadow"), []byte("hunter22"), 0o600)
	os.Symlink("shadow", filepath.Join(dir, "evil.conf"))
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": mountinfo}, nil)
	a.look.sys.dirs = []string{dir}
	a.look.sys.bus = fakeBus{
		units: []unitStatus{{Name: "app.service", Load: "loaded", Active: "failed", Sub: "failed"}, {Name: "app.timer", Load: "loaded", Active: "active"},
			{Name: "tpl@x.service", Load: "loaded", Active: "active"}, {Name: "gone.service", Load: "not-found", Active: "inactive"}, {Name: "x.slice", Load: "loaded", Active: "active"}},
		props: map[string]map[string]any{
			"app.timer": {"NextElapseUSecRealtime": uint64(1700000000_000000), "LastTriggerUSec": uint64(0), "Unit": "app.service"},
			"app.service": {"LoadState": "loaded", "ActiveState": "failed", "Result": "exit-code", "ExecMainStatus": int32(203), "NRestarts": uint32(5), "MemoryMax": ^uint64(0),
				"InactiveEnterTimestamp": uint64(1700000000_000000), "Requires": []string{"app.timer", "gone.service"}, "FragmentPath": unit, "DropInPaths": []string{filepath.Join(dir, "evil.conf")}},
		}}
	var list agentproto.LookUnits
	if err := ask(t, a, "look.units", agentproto.LookUnitsArgs{}, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Units) != 3 || list.Units[0].Enabled != "enabled" || list.Units[1].Next != 1700000000000 || list.Units[1].Triggers != "app.service" || list.Units[2].Enabled != "static" {
		t.Errorf("%+v", list)
	}
	if err := ask(t, a, "look.units", agentproto.LookUnitsArgs{State: "failed"}, &list); err != nil || len(list.Units) != 1 {
		t.Errorf("%+v %v", list, err)
	}
	var one agentproto.LookUnit
	if err := ask(t, a, "look.unit", agentproto.LookUnitArgs{Unit: "app.service"}, &one); err != nil {
		t.Fatal(err)
	}
	if one.Active != "failed" || one.Properties["ExecMainStatus"] != "203" || one.Properties["InactiveEnterTimestamp"] != "2023-11-14T22:13:20Z" || one.Properties["MemoryMax"] != "" ||
		len(one.Links) != 2 || one.Links[1].Load != "not-found" || len(one.Files) != 2 {
		t.Errorf("%+v", one)
	}
	if c := one.Files[0].Content; !strings.Contains(c, "ExecStart=/usr/bin/app") || strings.Contains(c, "hunter") {
		t.Errorf("%q", c)
	}
	if f := one.Files[1]; f.Content != "" || f.Error == "" {
		t.Errorf("a link out of the unit files was read: %+v", f)
	}
	if err := ask(t, a, "look.unit", agentproto.LookUnitArgs{Unit: "nope.service"}, nil); err == nil {
		t.Error("a unit that does not exist")
	}
}
