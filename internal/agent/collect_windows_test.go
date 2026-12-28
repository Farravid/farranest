package agent

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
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
