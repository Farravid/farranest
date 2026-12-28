package agent

import (
	"testing"
	"time"
)

func TestPressure(t *testing.T) {
	const full = "\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=5"
	var l Linux
	start := time.Now()
	for _, c := range []struct {
		name, text string
		at         time.Duration
		want       *float64
	}{
		{"the first sample takes the kernel's minute", "some avg10=9.00 avg60=2.50 avg300=0.10 total=1000000" + full, 0, f64(2.5)},
		{"then the wait since the last one", "some avg10=9.00 avg60=2.50 avg300=0.10 total=4000000" + full, 30 * time.Second, f64(10)},
		{"one right after repeats it", "some avg10=9.00 avg60=2.50 avg300=0.10 total=4900000" + full, 31 * time.Second, f64(10)},
		{"and the next one counts all since the good one", "some avg10=9.00 avg60=2.50 avg300=0.10 total=10000000" + full, 60 * time.Second, f64(20)},
		{"no more than all the time", "some avg10=9.00 avg60=2.50 avg300=0.10 total=94000000" + full, 90 * time.Second, f64(100)},
		{"a kernel without PSI", "", 120 * time.Second, nil},
		{"back again, from scratch", "some avg10=0.00 avg60=0.00 avg300=0.00 total=95000000" + full, 150 * time.Second, f64(0)},
	} {
		got := l.pressure(c.text, start.Add(c.at))
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSampleMeasuresPressure(t *testing.T) {
	if readFile("/proc/pressure/memory") == "" {
		t.Skip("this kernel has no PSI")
	}
	if NewSystem().Sample().MemPressurePct == nil {
		t.Error("the report has no memory pressure")
	}
}
