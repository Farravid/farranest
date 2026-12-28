package agent

import (
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsMeasures(t *testing.T) {
	s := NewSystem()
	inv := s.Inventory()
	if inv.Hostname == "" || inv.OS != "windows" || !strings.HasPrefix(inv.OSVersion, "Windows ") || inv.Chassis == "unknown" {
		t.Errorf("inventory: %+v", inv)
	}
	s.Sample()
	time.Sleep(1200 * time.Millisecond)
	m := s.Sample()
	t.Logf("%+v %+v", inv, m)
	if m.CPU.Pct == nil || *m.CPU.Pct < 0 || *m.CPU.Pct > 100 || m.CPU.Cores == 0 {
		t.Errorf("cpu: %+v", m.CPU)
	}
	if m.CPU.TempC != nil {
		t.Error("the CPU's temperature is not measured on Windows")
	}
	if m.Mem.TotalBytes == 0 || m.Mem.UsedBytes == 0 || m.Mem.UsedBytes > m.Mem.TotalBytes {
		t.Errorf("mem: %+v", m.Mem)
	}
	if m.UptimeSeconds == nil || *m.UptimeSeconds <= 0 {
		t.Error("no uptime")
	}
	system := false
	for _, d := range m.Disks {
		system = system || d.Mount == `C:\` && d.UsedBytes > 0 && d.UsedBytes < d.TotalBytes
	}
	if !system {
		t.Errorf("no C: in %+v", m.Disks)
	}
	if m.Net.RxBps == nil || m.Net.TxBps == nil {
		t.Error("no network")
	}
}

func TestWindowsPaths(t *testing.T) {
	c := &Config{}
	c.applyDefaults()
	if filepath.Dir(c.StateDir) != filepath.Dir(DefaultPath()) || !filepath.IsAbs(c.StateDir) || c.Socket != "" {
		t.Errorf("config %q, state %q, socket %q", DefaultPath(), c.StateDir, c.Socket)
	}
}

// The swap is what the page files hold, as WMI tells it, not the memory
// promised to programs.
func TestWindowsSwap(t *testing.T) {
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		`$p = @(Get-CimInstance Win32_PageFileUsage); "$(($p | Measure-Object AllocatedBaseSize -Sum).Sum) $(($p | Measure-Object CurrentUsage -Sum).Sum)"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	var total, used float64 // MiB
	if _, err := fmt.Sscan(string(out), &total, &used); err != nil {
		t.Skipf("no page file: %q", out)
	}
	// Memory promised and never touched is not in the page file.
	const promised = 4 << 30
	if p, err := windows.VirtualAlloc(0, promised, windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_READWRITE); err == nil {
		defer windows.VirtualFree(p, 0, windows.MEM_RELEASE)
	} else {
		t.Logf("could not commit %d bytes: %v", promised, err)
	}
	m := NewSystem().Sample().Swap
	t.Logf("WMI %g/%g MiB, agent %+v", used, total, m)
	if math.Abs(float64(m.TotalBytes)/(1<<20)-total) > 1 || math.Abs(float64(m.UsedBytes)/(1<<20)-used) > 64 {
		t.Errorf("swap: %d/%d bytes, WMI says %g/%g MiB", m.UsedBytes, m.TotalBytes, used, total)
	}
}
