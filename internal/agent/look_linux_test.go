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

	"github.com/godbus/dbus/v5"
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
	gone, _ := real.deleted(context.Background(), rows)
	if !slices.ContainsFunc(gone, func(d agentproto.LookDeleted) bool { return d.PID == os.Getpid() && d.Path == f.Name() }) {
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

// The agent's unit hides /home, /root and /tmp from it: they must not look empty.
func TestLookUsageOfWhatTheUnitCloses(t *testing.T) {
	a := lookAgent()
	a.look.sys.statfs = func(string, *unix.Statfs_t) error { return nil }
	machine := "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": machine, "1/root/home/sam/big.bin": strings.Repeat("x", 3<<20), "1/root/tmp/a/b.bin": strings.Repeat("x", 2<<20)}, nil)
	var out agentproto.LookUsage
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: "/home"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Path != "/home" || out.Bytes < 3<<20 || len(out.Files) != 1 || out.Files[0].Path != "/home/sam/big.bin" || len(out.Folders) != 1 || out.Folders[0].Path != "/home/sam" {
		t.Errorf("%+v", out)
	}
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: "/tmp"}, &out); err != nil || len(out.Files) != 1 || out.Files[0].Path != "/tmp/a/b.bin" {
		t.Errorf("%v %+v", err, out)
	}
	// Without a way in, it says so instead of measuring what the unit put there.
	own := machine + "2 1 0:9 /systemd/inaccessible/dir /home ro - tmpfs tmpfs rw\n3 1 8:1 /var/tmp/systemd-private-x/tmp /tmp rw - ext4 /dev/sda1 rw\n4 1 8:1 /var /var rw - ext4 /dev/sda1 rw\n"
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": machine, "self/mountinfo": own}, nil)
	for _, p := range []string{"/home", "/tmp"} {
		if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: p}, nil); err == nil || !strings.Contains(err.Error(), "systemd unit") {
			t.Errorf("%s: %v", p, err)
		}
	}
	a.look.sys.budget = 5
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: "/"}, &out); err != nil || !strings.Contains(out.Note, "/home, /tmp") {
		t.Errorf("%v %q", err, out.Note)
	}
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: "/var"}, nil); err != nil {
		t.Errorf("a folder mounted on itself: %v", err)
	}
}

func TestTwoReadsOfTheDisksAtOnce(t *testing.T) {
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": "3 1 0:40 / /mnt/nas rw - nfs4 nas.home.arpa:/data rw\n"}, nil)
	a.look.sys.fstab = "/nonexistent"
	calls := make(chan int, 10)
	a.look.sys.statfs = func(p string, st *unix.Statfs_t) error {
		calls <- 1
		time.Sleep(300 * time.Millisecond)
		*st = unix.Statfs_t{Bsize: 4096, Blocks: 100}
		return nil
	}
	states := make(chan string, 2)
	for range 2 {
		go func() {
			d, err := a.look.disk(context.Background())
			if err != nil {
				states <- err.Error()
				return
			}
			states <- fmt.Sprint(d.Filesystems[0].State, d.Filesystems[0].TotalBytes)
		}()
		time.Sleep(50 * time.Millisecond)
	}
	for range 2 {
		if s := <-states; s != "ok 409600" && s != "ok409600" {
			t.Errorf("a mount that works: %s", s)
		}
	}
	if len(calls) != 1 {
		t.Errorf("asked %d times", len(calls))
	}
}

func TestLookProcessesThatDoNotAnswer(t *testing.T) {
	files := map[string]string{}
	const n = 30
	for i := range n {
		files[fmt.Sprintf("%d/stat", 100+i)] = stat(100+i, "stuck", "D", 100, 50)
	}
	a := lookAgent()
	a.look.sys.wait = 20 * time.Millisecond
	a.look.Proc = procTree(t, files, nil)
	for i := range n { // reading them never ends
		p := filepath.Join(a.look.Proc, fmt.Sprint(100+i), "cmdline")
		if err := unix.Mkfifo(p, 0o644); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if fd, err := unix.Open(p, unix.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
				unix.Close(fd)
			}
		}()
	}
	start := time.Now()
	var out agentproto.LookProcesses
	if err := ask(t, a, "look.processes", nil, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Blocked) != 25 || len(out.ByMemory) != 25 || time.Since(start) > 10*time.Second {
		t.Errorf("%d blocked, %d by memory in %v", len(out.Blocked), len(out.ByMemory), time.Since(start))
	}
}

// A container with a dead mount of its own: what it keeps open cannot be measured.
func TestDeletedFilesOnADeadMount(t *testing.T) {
	links := map[string]string{}
	for pid := 40; pid < 50; pid++ {
		for fd := range 5 {
			links[fmt.Sprintf("%d/fd/%d", pid, fd)] = "/data/x.log (deleted)"
		}
	}
	a := lookAgent()
	dir := realTemp(t)
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"}, links)
	a.look.sys.wait = 20 * time.Millisecond
	a.look.sys.statfs = func(string, *unix.Statfs_t) error { return nil }
	dead := make(chan struct{})
	defer close(dead)
	calls := make(chan string, 100)
	a.look.sys.stat = func(p string) (os.FileInfo, error) { calls <- p; <-dead; return nil, os.ErrNotExist }
	start := time.Now()
	var out agentproto.LookUsage
	if err := ask(t, a, "look.usage", agentproto.LookUsageArgs{Path: dir}, &out); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || time.Since(start) > 8*time.Second || !strings.Contains(out.Note, "deleted") {
		t.Errorf("%d calls in %v: %q", len(calls), time.Since(start), out.Note)
	}
}

func TestPodmanScopes(t *testing.T) {
	id := strings.Repeat("ab", 32)
	for _, s := range []string{"docker-", "libpod-", "libpod-payload-"} {
		if c, _ := ownerOf("0::/machine.slice/" + s + id + ".scope"); c != id {
			t.Errorf("%s: %q", s, c)
		}
		if c, _ := ownerOf("0::/machine.slice/" + s + id + ".scope/container"); c != id {
			t.Errorf("%s/container: %q", s, c)
		}
	}
}

func TestCutListsSaySo(t *testing.T) {
	a := lookAgent()
	var mounts, socks strings.Builder
	socks.WriteString("head\n")
	bus := fakeBus{props: map[string]map[string]any{"app.service": {"LoadState": "loaded"}, "few.service": {"LoadState": "loaded", "After": []string{"a.service"}}, "files.service": {"LoadState": "loaded", "DropInPaths": make([]string, 40)}}}
	var after []string
	for i := range maxLookTotal + 1 {
		fmt.Fprintf(&mounts, "1 0 0:%d / /mnt/%d rw - ext4 /dev/x%d rw\n", i, i, i)
		fmt.Fprintf(&socks, " 0: 0100007F:%04X 00000000:0000 0A 0:0 00:0 0 0 0 %d 1\n", i+1, i+1)
		bus.units = append(bus.units, unitStatus{Name: fmt.Sprintf("u%d.service", i), Load: "loaded", Active: "active"})
		after = append(after, fmt.Sprintf("u%d.service", i))
	}
	bus.props["app.service"]["After"] = after
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": mounts.String(), "net/tcp": socks.String()}, nil)
	a.look.sys.statfs = func(string, *unix.Statfs_t) error { return nil }
	a.look.sys.fstab = "/nonexistent"
	a.look.sys.bus = bus
	for _, c := range []struct {
		name string
		args any
		want bool
	}{{"look.disk", nil, true}, {"look.ports", nil, true}, {"look.units", agentproto.LookUnitsArgs{}, true}, {"look.units", agentproto.LookUnitsArgs{State: "failed"}, false},
		{"look.unit", agentproto.LookUnitArgs{Unit: "app.service"}, true}, {"look.unit", agentproto.LookUnitArgs{Unit: "files.service"}, true}, {"look.unit", agentproto.LookUnitArgs{Unit: "few.service"}, false}} {
		var out struct{ Truncated bool }
		if err := ask(t, a, c.name, c.args, &out); err != nil || out.Truncated != c.want {
			t.Errorf("%s %v: truncated %v %v", c.name, c.args, out.Truncated, err)
		}
	}
}

type brokenBus struct {
	fakeBus
	err error
}

func (b brokenBus) Units(context.Context) ([]unitStatus, error) { return nil, b.err }
func (b brokenBus) Properties(context.Context, string) (map[string]any, error) {
	return nil, b.err
}

func TestSystemdErrorsSayWhatToDo(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&os.PathError{Op: "dial", Path: "/run/dbus/system_bus_socket", Err: syscall.ENOENT}, "does not use systemd"},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}, "does not use systemd"},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Body: []any{"no"}}, "does not let the agent"},
	} {
		a := lookAgent()
		a.look.sys.bus = brokenBus{err: c.err}
		for name, args := range map[string]any{"look.units": agentproto.LookUnitsArgs{}, "look.unit": agentproto.LookUnitArgs{Unit: "a.service"}} {
			if err := ask(t, a, name, args, nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}
