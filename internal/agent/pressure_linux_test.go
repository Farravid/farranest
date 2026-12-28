package agent

import "testing"

func TestPressure(t *testing.T) {
	const full = "\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=5"
	var l Linux
	for _, c := range []struct {
		name, text string
		dt         float64
		want       *float64
	}{
		{"the first sample takes the kernel's minute", "some avg10=9.00 avg60=2.50 avg300=0.10 total=1000000" + full, 0, f64(2.5)},
		{"then the wait since the last one", "some avg10=9.00 avg60=2.50 avg300=0.10 total=4000000" + full, 30, f64(10)},
		{"no more than all the time", "some avg10=9.00 avg60=2.50 avg300=0.10 total=94000000" + full, 30, f64(100)},
		{"a kernel without PSI", "", 30, nil},
		{"back again, from scratch", "some avg10=0.00 avg60=0.00 avg300=0.00 total=95000000" + full, 30, f64(0)},
	} {
		got := l.pressure(c.text, c.dt)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
