package agent

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
)

// GPUMetrics holds what Farranest reads from amdgpu's gpu_metrics table. Every
// field is optional: unsupported sensors read 0xFFFF.
type GPUMetrics struct {
	Format, Content uint8
	TempC           *float64
	BusyPct         *float64
	PowerW          *float64
}

// ParseGPUMetrics reads the header and the fields Farranest uses from the binary
// gpu_metrics file. Offsets follow kgd_pp_interface.h:
//
//	v1.4+ (MI300 accelerators) use another layout and are not read.
//	v1.0  dGPU: u64 clock at 8; temperature_edge at 16 (°C); average_gfx_activity at 28; average_socket_power at 34 (W)
//	v1.1+ dGPU: temperature_edge at 4 (°C); average_gfx_activity at 16; average_socket_power at 22 (W)
//	v2.0  APU:  u64 clock at 8; temperature_gfx at 16 (c°C); average_gfx_activity at 40; average_socket_power at 44 (mW)
//	v2.1+ APU:  temperature_gfx at 4 (c°C); average_gfx_activity at 28; u64 clock at 32; average_socket_power at 40 (mW)
//	v3.0  APU (Phoenix, Strix and later): temperature_gfx at 4 (c°C); average_gfx_activity at 42; average_socket_power u32 at 112 (mW)
//
// Values outside sane ranges are dropped rather than shown.
func ParseGPUMetrics(b []byte) (GPUMetrics, bool) {
	var m GPUMetrics
	if len(b) < 4 {
		return m, false
	}
	size := int(binary.LittleEndian.Uint16(b[0:2]))
	m.Format, m.Content = b[2], b[3]
	// A short read (the file is read in one go, but a hung SMU can hand back
	// part of it) would put fields at the wrong offsets: refuse it.
	if size < 4 || size > len(b) {
		return m, false
	}
	b = b[:size]
	u16 := func(off int) (float64, bool) {
		if off+2 > len(b) {
			return 0, false
		}
		v := binary.LittleEndian.Uint16(b[off:])
		return float64(v), v != 0xFFFF
	}
	u32 := func(off int) (float64, bool) {
		if off+4 > len(b) {
			return 0, false
		}
		v := binary.LittleEndian.Uint32(b[off:])
		return float64(v), v != 0xFFFFFFFF
	}
	var tempOff, busyOff, powOff int
	var tempDiv, powDiv float64
	pow32 := false
	switch m.Format {
	case 1:
		if m.Content >= 4 {
			return m, false
		}
		tempDiv, powDiv = 1, 1
		if m.Content == 0 {
			tempOff, busyOff, powOff = 16, 28, 34
		} else {
			tempOff, busyOff, powOff = 4, 16, 22
		}
	case 2:
		tempDiv, powDiv = 100, 1000
		if m.Content == 0 {
			tempOff, busyOff, powOff = 16, 40, 44
		} else {
			tempOff, busyOff, powOff = 4, 28, 40
		}
	case 3:
		tempDiv, powDiv, pow32 = 100, 1000, true
		tempOff, busyOff, powOff = 4, 42, 112
	default:
		return m, false
	}
	if v, ok := u16(tempOff); ok {
		if t := v / tempDiv; t > 0 && t < 150 {
			m.TempC = &t
		}
	}
	if v, ok := u16(busyOff); ok && v <= 100 {
		m.BusyPct = &v
	}
	var p float64
	var ok bool
	if pow32 {
		p, ok = u32(powOff)
	} else {
		p, ok = u16(powOff)
	}
	if ok {
		if w := p / powDiv; w >= 0 && w < 2000 {
			m.PowerW = &w
		}
	}
	return m, true
}

// AMD reads amdgpu cards from sysfs. Root is "/sys" in production and a fake
// tree in tests; every read goes through the SafeReader.
type AMD struct {
	Root   string
	Reader *SafeReader
}

func (a *AMD) path(parts ...string) string {
	return filepath.Join(append([]string{a.Root}, parts...)...)
}

// Cards lists DRM cards driven by amdgpu ("card0", "card1"…), ignoring connectors.
func (a *AMD) Cards() []string {
	ents, err := os.ReadDir(a.path("class", "drm"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, "card") || strings.Contains(n, "-") {
			continue
		}
		drv, err := os.Readlink(a.path("class", "drm", n, "device", "driver"))
		if err != nil || filepath.Base(drv) != "amdgpu" {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (a *AMD) num(card, file string) (float64, bool) {
	b, ok := a.Reader.Get(a.path("class", "drm", card, "device", file))
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	return v, err == nil
}

// hwmon returns the card's hwmon directory (device/hwmon/hwmonN).
func (a *AMD) hwmon(card string) string {
	ents, _ := os.ReadDir(a.path("class", "drm", card, "device", "hwmon"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "hwmon") {
			return filepath.Join("class", "drm", card, "device", "hwmon", e.Name())
		}
	}
	return ""
}

func (a *AMD) hwnum(dir, file string) (float64, bool) {
	if dir == "" {
		return 0, false
	}
	b, ok := a.Reader.Get(a.path(dir, file))
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	return v, err == nil
}

func ptrU(v float64) *uint64 { u := uint64(v); return &u }

// Sample reads one card. A value that could not be read is null and marks
// the GPU stale; it is never reported as 0.
func (a *AMD) Sample(index int, card string) agentproto.GPU {
	g := agentproto.GPU{Index: index, Vendor: "amd", Name: a.name(card)}
	stale := false
	read := func(file string) (float64, bool) {
		v, ok := a.num(card, file)
		if !ok && a.exists(card, file) {
			stale = true
		}
		return v, ok
	}
	if v, ok := read("gpu_busy_percent"); ok {
		g.BusyPct = &v
	}
	if v, ok := read("mem_info_vram_used"); ok {
		g.VRAMUsed = ptrU(v)
	}
	if v, ok := read("mem_info_vram_total"); ok {
		g.VRAMTotal = ptrU(v)
	}
	if v, ok := read("mem_info_gtt_used"); ok {
		g.GTTUsed = ptrU(v)
	}
	if v, ok := read("mem_info_gtt_total"); ok {
		g.GTTTotal = ptrU(v)
	}
	hw := a.hwmon(card)
	hwread := func(file string) (float64, bool) {
		v, ok := a.hwnum(hw, file)
		if !ok && hw != "" && fileExists(a.path(hw, file)) {
			stale = true
		}
		return v, ok
	}
	if v, ok := hwread("power1_average"); ok {
		w := v / 1e6
		g.PowerW = &w
	} else if v, ok := hwread("power1_input"); ok {
		w := v / 1e6
		g.PowerW = &w
	}
	if v, ok := hwread("temp1_input"); ok {
		t := v / 1000
		g.TempC = &t
	}
	// gpu_metrics fills what hwmon does not expose (APUs often lack power1_*).
	if g.PowerW == nil || g.TempC == nil || g.BusyPct == nil {
		if b, ok := a.Reader.Get(a.path("class", "drm", card, "device", "gpu_metrics")); ok {
			if m, ok := ParseGPUMetrics(b); ok {
				if g.PowerW == nil {
					g.PowerW = m.PowerW
				}
				if g.TempC == nil {
					g.TempC = m.TempC
				}
				if g.BusyPct == nil {
					g.BusyPct = m.BusyPct
				}
			}
		} else if a.exists(card, "gpu_metrics") {
			stale = true
		}
	}
	g.Stale = stale
	return g
}

func (a *AMD) exists(card, file string) bool {
	return fileExists(a.path("class", "drm", card, "device", file))
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// name tries the marketing name from product_name, then the PCI id.
func (a *AMD) name(card string) string {
	for _, f := range []string{"product_name"} {
		if b, err := os.ReadFile(a.path("class", "drm", card, "device", f)); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	dev, _ := os.ReadFile(a.path("class", "drm", card, "device", "device"))
	switch strings.TrimSpace(string(dev)) {
	case "0x150e":
		return "AMD Radeon 890M (gfx1150)"
	case "0x15bf", "0x15c8":
		return "AMD Radeon 780M (gfx1103)"
	}
	if d := strings.TrimSpace(string(dev)); d != "" {
		return "AMD GPU " + d
	}
	return "AMD GPU"
}
