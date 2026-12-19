package agent

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// --- gpu_metrics ---

func metricsBuf(size int, format, content uint8) []byte {
	b := make([]byte, size)
	binary.LittleEndian.PutUint16(b, uint16(size))
	b[2], b[3] = format, content
	return b
}

func put16(b []byte, off int, v uint16) { binary.LittleEndian.PutUint16(b[off:], v) }

func approx(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: nil, want %g", name, want)
	}
	if d := *got - want; d > 0.001 || d < -0.001 {
		t.Fatalf("%s: %g, want %g", name, *got, want)
	}
}

func TestParseGPUMetricsV1(t *testing.T) {
	b := metricsBuf(96, 1, 0) // v1.0 dGPU
	put16(b, 16, 65)
	put16(b, 28, 42)
	put16(b, 34, 180)
	m, ok := ParseGPUMetrics(b)
	if !ok || m.Format != 1 || m.Content != 0 {
		t.Fatalf("v1.0 header: %+v %v", m, ok)
	}
	approx(t, "temp", m.TempC, 65)
	approx(t, "busy", m.BusyPct, 42)
	approx(t, "power", m.PowerW, 180)

	b = metricsBuf(96, 1, 1) // v1.1
	put16(b, 4, 70)
	put16(b, 16, 99)
	put16(b, 22, 250)
	m, _ = ParseGPUMetrics(b)
	approx(t, "temp", m.TempC, 70)
	approx(t, "busy", m.BusyPct, 99)
	approx(t, "power", m.PowerW, 250)

	if _, ok := ParseGPUMetrics(metricsBuf(96, 1, 4)); ok {
		t.Fatal("v1.4 (MI300 layout) must not be read with the v1.1 offsets")
	}
}

func TestParseGPUMetricsV2APU(t *testing.T) {
	b := metricsBuf(96, 2, 0) // v2.0
	put16(b, 16, 5500)        // centi-°C
	put16(b, 40, 30)
	put16(b, 44, 25000) // mW
	m, ok := ParseGPUMetrics(b)
	if !ok {
		t.Fatal("v2.0 refused")
	}
	approx(t, "temp", m.TempC, 55)
	approx(t, "busy", m.BusyPct, 30)
	approx(t, "power", m.PowerW, 25)

	b = metricsBuf(120, 2, 1) // v2.1+: u64 clock at 32, power at 40
	put16(b, 4, 6100)
	put16(b, 28, 12)
	binary.LittleEndian.PutUint64(b[32:], 0x0000_1234_5678_9abc) // timestamp, not power
	put16(b, 40, 35000)
	m, _ = ParseGPUMetrics(b)
	approx(t, "temp", m.TempC, 61)
	approx(t, "busy", m.BusyPct, 12)
	approx(t, "power", m.PowerW, 35)
}

func TestParseGPUMetricsV3APU(t *testing.T) {
	b := metricsBuf(264, 3, 0)
	put16(b, 4, 6150)
	put16(b, 42, 37)
	binary.LittleEndian.PutUint32(b[112:], 48000)
	m, ok := ParseGPUMetrics(b)
	if !ok || m.Format != 3 {
		t.Fatalf("v3.0: %+v %v", m, ok)
	}
	approx(t, "temp", m.TempC, 61.5)
	approx(t, "busy", m.BusyPct, 37)
	approx(t, "power", m.PowerW, 48)

	// Unsupported sensors read 0xFFFF / 0xFFFFFFFF: absent, never 655 °C.
	put16(b, 4, 0xFFFF)
	put16(b, 42, 0xFFFF)
	binary.LittleEndian.PutUint32(b[112:], 0xFFFFFFFF)
	m, _ = ParseGPUMetrics(b)
	if m.TempC != nil || m.BusyPct != nil || m.PowerW != nil {
		t.Fatalf("unsupported values reported: %+v", m)
	}
}

func TestParseGPUMetricsRejectsBadBuffers(t *testing.T) {
	full := metricsBuf(264, 3, 0)
	cases := map[string][]byte{
		"empty":     nil,
		"tiny":      {1, 2},
		"truncated": full[:100], // header says 264
		"size<4":    {3, 0, 3, 0, 0, 0, 0, 0},
		"format 9":  metricsBuf(96, 9, 0),
	}
	for name, b := range cases {
		if _, ok := ParseGPUMetrics(b); ok {
			t.Fatalf("%s accepted", name)
		}
	}
}

// --- SafeReader ---

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestSafeReaderTimeoutSingleFlightAndBackoff(t *testing.T) {
	clk := &clock{t: time.Unix(1_700_000_000, 0)}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var started atomic.Int32
	r := &SafeReader{Timeout: 50 * time.Millisecond, Now: clk.now, Read: func(p string) ([]byte, error) {
		if strings.HasSuffix(p, "stuck") {
			started.Add(1)
			<-release
		}
		return []byte("1"), nil
	}}

	begin := time.Now()
	if _, ok := r.Get("/sys/stuck"); ok {
		t.Fatal("a hung read returned ok")
	}
	if took := time.Since(begin); took > time.Second {
		t.Fatalf("Get waited %v for a hung read", took)
	}
	if got := r.Backoff("/sys/stuck").Sub(clk.now()); got != 10*time.Second {
		t.Fatalf("first backoff %v, want 10s", got)
	}
	// Still hanging, and even once the backoff is over: no second goroutine.
	r.Get("/sys/stuck")
	clk.add(time.Hour)
	if _, ok := r.Get("/sys/stuck"); ok {
		t.Fatal("ok while the previous read is still stuck")
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("%d reads in flight for one file, want 1", n)
	}
	// Other files are unaffected.
	if b, ok := r.Get("/sys/fine"); !ok || string(b) != "1" {
		t.Fatal("a stuck file blocked another one")
	}
}

func TestSafeReaderExponentialBackoffCapped(t *testing.T) {
	clk := &clock{t: time.Unix(1_700_000_000, 0)}
	fail := true
	r := &SafeReader{Now: clk.now, After: func(string, time.Duration) <-chan time.Time { return nil }, Read: func(string) ([]byte, error) {
		if fail {
			return nil, errors.New("EIO")
		}
		return []byte("ok"), nil
	}}
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 320 * time.Second, 10 * time.Minute, 10 * time.Minute}
	for i, w := range want {
		if _, ok := r.Get("f"); ok {
			t.Fatal("failing read returned ok")
		}
		if got := r.Backoff("f").Sub(clk.now()); got != w {
			t.Fatalf("failure %d: backoff %v, want %v", i+1, got, w)
		}
		if _, ok := r.Get("f"); ok {
			t.Fatal("read during backoff")
		}
		clk.add(w)
	}
	fail = false
	if b, ok := r.Get("f"); !ok || string(b) != "ok" {
		t.Fatal("no recovery after the backoff")
	}
	if !r.Backoff("f").IsZero() {
		t.Fatal("backoff not reset after a good read")
	}
}

// --- AMD collector on a fake sysfs ---

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fakeSysfs(t *testing.T, withMetrics bool) (root, dev string) {
	t.Helper()
	root = t.TempDir()
	dev = filepath.Join(root, "devices", "pci0000:00", "0000:c5:00.0")
	os.MkdirAll(filepath.Join(root, "bus", "pci", "drivers", "amdgpu"), 0o755)
	os.MkdirAll(dev, 0o755)
	os.Symlink(filepath.Join(root, "bus", "pci", "drivers", "amdgpu"), filepath.Join(dev, "driver"))
	os.MkdirAll(filepath.Join(root, "class", "drm", "card1"), 0o755)
	os.Symlink(dev, filepath.Join(root, "class", "drm", "card1", "device"))
	os.MkdirAll(filepath.Join(root, "class", "drm", "card1-eDP-1"), 0o755)
	writeFile(t, filepath.Join(dev, "device"), "0x150e\n")
	writeFile(t, filepath.Join(dev, "gpu_busy_percent"), "37\n")
	writeFile(t, filepath.Join(dev, "mem_info_vram_used"), "440401920\n")
	writeFile(t, filepath.Join(dev, "mem_info_vram_total"), "536870912\n")
	writeFile(t, filepath.Join(dev, "mem_info_gtt_used"), "41446522880\n")
	writeFile(t, filepath.Join(dev, "mem_info_gtt_total"), "118111600640\n")
	writeFile(t, filepath.Join(dev, "hwmon", "hwmon5", "power1_input"), "48000000\n")
	writeFile(t, filepath.Join(dev, "hwmon", "hwmon5", "temp1_input"), "61000\n")
	if withMetrics {
		b := metricsBuf(264, 3, 0)
		put16(b, 4, 6150)
		put16(b, 42, 40)
		binary.LittleEndian.PutUint32(b[112:], 47000)
		writeFile(t, filepath.Join(dev, "gpu_metrics"), string(b))
	}
	return root, dev
}

// stuckReader hangs on files whose name is in hang, like an SMU that stops answering.
// The reader it returns times a hung file out as soon as its read has started, and
// never times out a healthy file, so the outcome does not depend on how long a
// read takes on a busy machine.
func stuckReader(t *testing.T, hang ...string) *SafeReader {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var mu sync.Mutex
	entered := map[string]chan struct{}{} // by full path: two files may share a name
	hangs := func(p string) bool {
		for _, h := range hang {
			if filepath.Base(p) == h {
				return true
			}
		}
		return false
	}
	started := func(p string) chan struct{} {
		mu.Lock()
		defer mu.Unlock()
		if entered[p] == nil {
			entered[p] = make(chan struct{})
		}
		return entered[p]
	}
	return &SafeReader{
		Read: func(p string) ([]byte, error) {
			if hangs(p) {
				close(started(p))
				<-release
			}
			return os.ReadFile(p)
		},
		After: func(p string, _ time.Duration) <-chan time.Time {
			if !hangs(p) {
				return nil
			}
			c := started(p)
			fire := make(chan time.Time, 1)
			go func() {
				select {
				case <-c:
					fire <- time.Time{}
				case <-time.After(30 * time.Second):
				}
			}()
			return fire
		},
	}
}

// patientReader never times a read out: a healthy read takes as long as the machine needs.
func patientReader() *SafeReader {
	return &SafeReader{After: func(string, time.Duration) <-chan time.Time { return nil }}
}

// sampleOf runs Sample off the test goroutine, so a read that blocks it fails the test instead of hanging it.
func sampleOf(t *testing.T, a *AMD) agentproto.GPU {
	t.Helper()
	done := make(chan agentproto.GPU, 1)
	go func() { done <- a.Sample(0, "card1") }()
	select {
	case g := <-done:
		return g
	case <-time.After(30 * time.Second):
		t.Fatal("a hung sysfs read blocked the sample")
		return agentproto.GPU{}
	}
}

func TestAMDSampleAPU(t *testing.T) {
	root, _ := fakeSysfs(t, false)
	a := &AMD{Root: root, Reader: patientReader()}
	cards := a.Cards()
	if len(cards) != 1 || cards[0] != "card1" {
		t.Fatalf("cards %v (connectors must be ignored)", cards)
	}
	g := a.Sample(0, "card1")
	if g.Name != "AMD Radeon 890M (gfx1150)" || g.Vendor != "amd" || g.Stale {
		t.Fatalf("sample: %+v", g)
	}
	approx(t, "busy", g.BusyPct, 37)
	approx(t, "power", g.PowerW, 48)
	approx(t, "temp", g.TempC, 61)
	if g.VRAMTotal == nil || *g.VRAMTotal != 536870912 || g.GTTUsed == nil || *g.GTTUsed != 41446522880 {
		t.Fatalf("memory: %+v", g)
	}
}

func TestAMDSampleHungReadIsNullAndStale(t *testing.T) {
	root, _ := fakeSysfs(t, false)
	a := &AMD{Root: root, Reader: stuckReader(t, "gpu_busy_percent")}
	g := sampleOf(t, a)
	if g.BusyPct != nil {
		t.Fatalf("busy should be nil (no reading), got %v", *g.BusyPct)
	}
	if !g.Stale {
		t.Fatal("stale not set")
	}
	approx(t, "power", g.PowerW, 48)
	approx(t, "temp", g.TempC, 61)
	if g.VRAMUsed == nil || g.GTTTotal == nil {
		t.Fatalf("other metrics lost: %+v", g)
	}
	// Next sample: the file is backing off, still null, still stale, no new goroutine needed.
	g = sampleOf(t, a)
	if g.BusyPct != nil || !g.Stale {
		t.Fatalf("second sample: %+v", g)
	}
}

func TestAMDSampleFallsBackToGPUMetrics(t *testing.T) {
	root, dev := fakeSysfs(t, true)
	os.RemoveAll(filepath.Join(dev, "hwmon")) // APUs often lack power1_*
	a := &AMD{Root: root, Reader: patientReader()}
	g := a.Sample(0, "card1")
	approx(t, "power", g.PowerW, 47)
	approx(t, "temp", g.TempC, 61.5)
	approx(t, "busy", g.BusyPct, 37) // gpu_busy_percent wins over gpu_metrics
	if g.Stale {
		t.Fatal("stale without a failed read")
	}
}

func TestAMDSampleHungMetricsAndHwmon(t *testing.T) {
	root, _ := fakeSysfs(t, true)
	a := &AMD{Root: root, Reader: stuckReader(t, "power1_input", "gpu_metrics")}
	g := sampleOf(t, a)
	if g.PowerW != nil || !g.Stale {
		t.Fatalf("power must be null and stale when every source hangs: %+v", g)
	}
	approx(t, "temp", g.TempC, 61)
	approx(t, "busy", g.BusyPct, 37)
}

// A Get right after another one returned reads again: the finished read must
// not still count as in flight.
func TestSafeReaderBackToBack(t *testing.T) {
	r := &SafeReader{Read: func(string) ([]byte, error) { return []byte("1"), nil }}
	for i := 0; i < 5000; i++ {
		if _, ok := r.Get("f"); !ok {
			t.Fatalf("read %d refused right after the previous one", i+1)
		}
	}
}
