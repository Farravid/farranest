package agent

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Linux reads /proc and /sys.
type Linux struct {
	AMD    *AMD
	NVIDIA *NVIDIA

	mu       sync.Mutex
	prevAt   time.Time
	prevCPU  [2]uint64 // busy, total
	prevDisk map[string][2]uint64
	prevNet  [2]uint64
	// prevStall is the kernel's count of microseconds waiting for memory, at
	// stallAt; stallPct is what was reported then.
	prevStall *uint64
	stallAt   time.Time
	stallPct  float64
}

func NewSystem() System {
	return &Linux{AMD: &AMD{Root: "/sys", Reader: &SafeReader{}}, NVIDIA: &NVIDIA{}}
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// chassisLinux maps SMBIOS chassis types (DMI chassis_type) to Farranest's words.
func chassisLinux() string {
	if v := readFile("/sys/class/dmi/id/sys_vendor") + " " + readFile("/sys/class/dmi/id/product_name"); strings.Contains(strings.ToLower(v), "virtual") ||
		strings.Contains(strings.ToLower(v), "kvm") || strings.Contains(strings.ToLower(v), "qemu") || strings.Contains(v, "VMware") {
		return "vm"
	}
	n, _ := strconv.Atoi(readFile("/sys/class/dmi/id/chassis_type"))
	switch n {
	case 3, 4, 5, 6, 7, 13, 15, 16, 24:
		return "desktop"
	case 8, 9, 10, 14, 30, 31, 32:
		return "laptop"
	case 35, 36:
		return "mini-pc"
	case 17, 23, 25, 28, 29:
		return "server"
	}
	return "unknown"
}

func osRelease() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return "Linux"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "Linux"
}

func (l *Linux) Inventory() agentproto.Inventory {
	host, _ := os.Hostname()
	ch := chassisLinux()
	return agentproto.Inventory{Hostname: host, OS: "linux", OSVersion: osRelease(), Arch: runtime.GOARCH, Chassis: ch, Power: PowerFor(ch)}
}

func (l *Linux) Sample() agentproto.Metrics {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	dt := now.Sub(l.prevAt).Seconds()
	first := l.prevAt.IsZero()
	l.prevAt = now
	m := agentproto.Metrics{At: now.UnixMilli(), Disks: []agentproto.Disk{}, GPUs: []agentproto.GPU{}}
	m.CPU.Cores = runtime.NumCPU()

	if busy, total, ok := procStat(); ok {
		if !first && total > l.prevCPU[1] {
			m.CPU.Pct = f64(100 * float64(busy-l.prevCPU[0]) / float64(total-l.prevCPU[1]))
		}
		l.prevCPU = [2]uint64{busy, total}
	}
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) > 0 {
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			m.CPU.Load1 = &v
		}
	}
	m.CPU.TempC = cpuTemp()
	if f := strings.Fields(readFile("/proc/uptime")); len(f) > 0 {
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			u := int64(v)
			m.UptimeSeconds = &u
		}
	}
	mi := meminfo()
	if t := mi["MemTotal"]; t > 0 {
		used := t - mi["MemAvailable"]
		m.Mem = agentproto.Mem{UsedBytes: used, TotalBytes: t, Pct: f64(100 * float64(used) / float64(t))}
	}
	if t := mi["SwapTotal"]; t > 0 {
		used := t - mi["SwapFree"]
		m.Swap = agentproto.Mem{UsedBytes: used, TotalBytes: t, Pct: f64(100 * float64(used) / float64(t))}
	}
	m.MemPressurePct = l.pressure(readFile("/proc/pressure/memory"), now)

	io := diskIO()
	if l.prevDisk == nil {
		l.prevDisk = map[string][2]uint64{}
	}
	for _, d := range mounts() {
		var st syscall.Statfs_t
		if syscall.Statfs(d.mount, &st) != nil || st.Blocks == 0 {
			continue
		}
		total := st.Blocks * uint64(st.Bsize)
		used := (st.Blocks - st.Bfree) * uint64(st.Bsize)
		avail := st.Bavail * uint64(st.Bsize)
		disk := agentproto.Disk{Mount: d.mount, UsedBytes: used, TotalBytes: total}
		// Like df: percentage of what a normal user can use.
		if used+avail > 0 {
			disk.Pct = 100 * float64(used) / float64(used+avail)
		}
		if cur, ok := io[d.dev]; ok {
			if p, ok := l.prevDisk[d.dev]; ok && !first && dt > 0 && cur[0] >= p[0] && cur[1] >= p[1] {
				disk.ReadBps = f64(float64(cur[0]-p[0]) * 512 / dt)
				disk.WriteBps = f64(float64(cur[1]-p[1]) * 512 / dt)
			}
			l.prevDisk[d.dev] = cur
		}
		m.Disks = append(m.Disks, disk)
	}
	if rx, tx, ok := netTotals(); ok {
		if !first && dt > 0 && rx >= l.prevNet[0] && tx >= l.prevNet[1] {
			m.Net.RxBps = f64(float64(rx-l.prevNet[0]) / dt)
			m.Net.TxBps = f64(float64(tx-l.prevNet[1]) / dt)
		}
		l.prevNet = [2]uint64{rx, tx}
	}
	for i, card := range l.AMD.Cards() {
		m.GPUs = append(m.GPUs, l.AMD.Sample(i, card))
	}
	m.GPUs = append(m.GPUs, l.NVIDIA.Sample(len(m.GPUs))...)
	return m
}

func procStat() (busy, total uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, 0, false
	}
	fs := strings.Fields(sc.Text())
	if len(fs) < 5 || fs[0] != "cpu" {
		return 0, 0, false
	}
	var vals []uint64
	for _, s := range fs[1:] {
		v, _ := strconv.ParseUint(s, 10, 64)
		vals = append(vals, v)
	}
	// user nice system idle iowait irq softirq steal (guest is inside user)
	for i, v := range vals {
		if i >= 8 {
			break
		}
		total += v
		if i != 3 && i != 4 {
			busy += v
		}
	}
	return busy, total, true
}

// pressure is the share of the time since the last sample in which some task was
// stalled on memory, from the text of /proc/pressure/memory (nothing without
// PSI). The "some" line, not "full": that one only counts when every task is
// stalled, too late for a warning. The first sample has nothing to compare with
// and takes the kernel's own average of the last minute. One right after another
// repeats it: a single short stall would fill so little time.
func (l *Linux) pressure(text string, now time.Time) *float64 {
	var pct float64
	var total uint64
	if n, _ := fmt.Sscanf(text, "some avg10=%f avg60=%f avg300=%f total=%d", new(float64), &pct, new(float64), &total); n != 4 {
		l.prevStall = nil
		return nil
	}
	if p := l.prevStall; p != nil && total >= *p {
		dt := now.Sub(l.stallAt).Seconds()
		if dt < 2 {
			return f64(l.stallPct)
		}
		pct = min(100*float64(total-*p)/1e6/dt, 100)
	}
	l.prevStall, l.stallAt, l.stallPct = &total, now, pct
	return &pct
}

func meminfo() map[string]uint64 {
	out := map[string]uint64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(v)
		if len(fs) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(fs[0], 10, 64)
		out[k] = n * 1024
	}
	return out
}

// cpuTemp reads the CPU package sensor from hwmon (k10temp Tctl, coretemp
// Package, zenpower), in °C.
func cpuTemp() *float64 {
	ents, _ := os.ReadDir("/sys/class/hwmon")
	for _, e := range ents {
		dir := "/sys/class/hwmon/" + e.Name()
		switch readFile(dir + "/name") {
		case "k10temp", "coretemp", "zenpower", "cpu_thermal":
			if v, err := strconv.ParseFloat(readFile(dir+"/temp1_input"), 64); err == nil && v > 0 {
				return f64(v / 1000)
			}
		}
	}
	return nil
}

type mountInfo struct{ dev, mount string }

var realFS = map[string]bool{"ext4": true, "ext3": true, "xfs": true, "btrfs": true, "zfs": true, "f2fs": true, "vfat": true, "exfat": true, "ntfs3": true, "ntfs": true, "fuseblk": true, "bcachefs": true}

// mounts lists real filesystems once per device (bind mounts and container
// overlays are left out).
func mounts() []mountInfo {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var out []mountInfo
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 3 || !realFS[fs[2]] {
			continue
		}
		mnt := strings.ReplaceAll(fs[1], `\040`, " ")
		if strings.HasPrefix(mnt, "/var/lib/docker") || strings.HasPrefix(mnt, "/snap/") || strings.HasPrefix(mnt, "/boot/efi") {
			continue
		}
		dev := fs[0]
		if seen[dev] {
			continue
		}
		seen[dev] = true
		// /dev/mapper/vg-root → /dev/dm-0, the name /proc/diskstats uses.
		real := dev
		if r, err := filepath.EvalSymlinks(dev); err == nil {
			real = r
		}
		name := filepath.Base(real)
		out = append(out, mountInfo{dev: name, mount: mnt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mount < out[j].mount })
	return out
}

// diskIO reads sectors read/written per device from /proc/diskstats.
func diskIO() map[string][2]uint64 {
	out := map[string][2]uint64{}
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 10 {
			continue
		}
		r, _ := strconv.ParseUint(fs[5], 10, 64)
		w, _ := strconv.ParseUint(fs[9], 10, 64)
		out[fs[2]] = [2]uint64{r, w}
	}
	return out
}

func netTotals() (rx, tx uint64, ok bool) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	return sumNetDev(f, func(name string) bool {
		_, err := os.Stat("/sys/class/net/" + name + "/device")
		return err == nil
	})
}

// sumNetDev adds up the interfaces backed by a device (a NIC, a virtio card,
// Wi-Fi). Bridges, taps, VPN tunnels and veths carry traffic that also
// crosses one of those: on a Proxmox host a VM's traffic goes through its
// tap, the firewall veths and the NIC, and counting them all repeats it.
// With no such interface (an LXC container) it falls back to all but
// loopback, Docker and virtual bridges.
func sumNetDev(r io.Reader, physical func(name string) bool) (rx, tx uint64, ok bool) {
	type iface struct {
		name   string
		rx, tx uint64
	}
	var all []iface
	anyPhysical := false
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		name, rest, found := strings.Cut(sc.Text(), ":")
		if !found {
			continue
		}
		name = strings.TrimSpace(name)
		fs := strings.Fields(rest)
		if len(fs) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(fs[0], 10, 64)
		t, _ := strconv.ParseUint(fs[8], 10, 64)
		all = append(all, iface{name, r, t})
		anyPhysical = anyPhysical || physical(name)
	}
	for _, i := range all {
		if anyPhysical && !physical(i.name) {
			continue
		}
		if !anyPhysical && (i.name == "lo" || strings.HasPrefix(i.name, "docker") || strings.HasPrefix(i.name, "veth") || strings.HasPrefix(i.name, "br-") || strings.HasPrefix(i.name, "virbr")) {
			continue
		}
		rx += i.rx
		tx += i.tx
		ok = true
	}
	return
}
