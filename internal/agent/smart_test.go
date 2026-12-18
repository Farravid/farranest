package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "smart", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The disks of a sample host (NVMe, SATA SSD and two HDDs), read by smartctl 7.5.
func TestParseSmartctlHost(t *testing.T) {
	cases := []struct {
		file, typ, model string
		temp, hours      int64
		counters         map[string]int64
		rpm              int
	}{
		{"host-sda.json", "sat", "Generic SATA SSD 1TB", 33, 9412, map[string]int64{"reallocated": 0, "reportedUncorrect": 0, "crc": 1}, 0},
		{"host-sdb.json", "sat", "Generic Desktop HDD 4TB", 33, 8034, map[string]int64{"reallocated": 0, "pending": 0, "uncorrectable": 0, "crc": 0}, 5400},
		{"host-sdc.json", "sat", "Generic NAS HDD 8TB", 39, 21890, map[string]int64{"reallocated": 0, "pending": 0, "uncorrectable": 0, "crc": 0}, 7200},
		{"host-nvme0n1.json", "nvme", "Generic NVMe SSD 2TB", 34, 2210, map[string]int64{"criticalWarning": 0, "spare": 100, "spareThreshold": 10, "percentUsed": 6, "mediaErrors": 0, "errorLog": 0, "unsafeShutdowns": 41}, -1},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			dev := "/dev/" + strings.TrimSuffix(strings.TrimPrefix(c.file, "host-"), ".json")
			d, skip, err := ParseSmartctl(fixture(t, c.file), dev, c.typ)
			if err != nil || skip {
				t.Fatalf("err %v skip %v", err, skip)
			}
			if d.Model != c.model || d.Health != "ok" || len(d.Warnings) != 0 {
				t.Fatalf("model %q health %q warnings %v", d.Model, d.Health, d.Warnings)
			}
			if d.TempC == nil || int64(*d.TempC) != c.temp || d.PowerOnHours == nil || *d.PowerOnHours != c.hours {
				t.Fatalf("temp %v hours %v", d.TempC, d.PowerOnHours)
			}
			for k, v := range c.counters {
				if got, ok := d.Counters[k]; !ok || got != v {
					t.Errorf("counter %s = %d (%v), want %d", k, got, ok, v)
				}
			}
			if c.rpm >= 0 && (d.RotationRPM == nil || *d.RotationRPM != c.rpm) {
				t.Errorf("rpm %v, want %d", d.RotationRPM, c.rpm)
			}
			if d.ID == "" || strings.ContainsAny(d.ID, " /") || !strings.Contains(d.ID, "SERIAL") {
				t.Errorf("id %q", d.ID)
			}
			if len(d.Attributes) == 0 || d.CapacityBytes == 0 || d.Firmware == "" {
				t.Errorf("attrs %d cap %d fw %q", len(d.Attributes), d.CapacityBytes, d.Firmware)
			}
			// Only the HDD and the NVMe have run a self-test.
			if hasTest := c.typ == "nvme" || c.rpm > 0; (d.SelfTest != nil) != hasTest || hasTest && !d.SelfTest.Passed {
				t.Errorf("selftest %+v", d.SelfTest)
			}
		})
	}
}

func TestParseSmartctlNVMeWarnings(t *testing.T) {
	// The temperature bit alone (a known firmware bug on some NVMe drives) is a warning.
	d, _, err := ParseSmartctl(fixture(t, "nvme-temp-warning.json"), "/dev/nvme0n1", "nvme")
	if err != nil || d.Health != "ok" || !slices.Equal(d.Warnings, []string{"temperature"}) {
		t.Fatalf("temp bit: health %q warnings %v err %v", d.Health, d.Warnings, err)
	}
	// Any other bit is a failing disk.
	d, _, err = ParseSmartctl(fixture(t, "nvme-spare-failed.json"), "/dev/nvme0n1", "nvme")
	if err != nil || d.Health != "failed" || d.Counters["spare"] != 5 {
		t.Fatalf("spare bit: health %q counters %v err %v", d.Health, d.Counters, err)
	}
}

func TestParseSmartctlSkipsAndErrors(t *testing.T) {
	if _, skip, err := ParseSmartctl(fixture(t, "vm-qemu-sda.json"), "/dev/sda", "scsi"); !skip || err != nil {
		t.Fatalf("virtual disk: skip %v err %v", skip, err)
	}
	if _, skip, err := ParseSmartctl(fixture(t, "sdc-standby.json"), "/dev/sdc", "sat"); !skip || !errors.Is(err, ErrAsleep) {
		t.Fatalf("standby: skip %v err %v", skip, err)
	}
	// Read as SCSI without CAP_SYS_RAWIO, a SATA disk gives nothing (seen on the host).
	if _, skip, err := ParseSmartctl(fixture(t, "sat-as-scsi-nocaps.json"), "/dev/sda", "scsi"); !skip || !errors.Is(err, ErrUnidentified) {
		t.Fatalf("unidentified: skip %v err %v", skip, err)
	}
	_, _, err := ParseSmartctl(fixture(t, "nvme-denied.json"), "/dev/nvme0n1", "nvme")
	if err == nil || !strings.Contains(err.Error(), "--smart") {
		t.Fatalf("denied: %v", err)
	}
}

func TestSmartCollect(t *testing.T) {
	dev := t.TempDir()
	os.Mkdir(filepath.Join(dev, "dev"), 0o755)
	os.WriteFile(filepath.Join(dev, "dev", "nvme0n1"), nil, 0o644)
	caps := true
	s := &Smart{SysBlock: t.TempDir(), DevRoot: dev, Now: time.Now, HasCaps: func() bool { return caps }, Exec: func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "--scan-open" {
			return os.ReadFile("testdata/smart/host-scan.json")
		}
		dev := args[len(args)-1]
		if dev == "/dev/sdc" {
			return os.ReadFile("testdata/smart/sdc-standby.json")
		}
		return os.ReadFile("testdata/smart/host-" + strings.TrimPrefix(dev, "/dev/") + ".json")
	}}
	r := s.Collect(context.Background())
	var devs []string
	for _, d := range r.Disks {
		devs = append(devs, d.Device)
	}
	// The scan names the NVMe controller; the namespace is read instead.
	if len(r.Errors) != 0 {
		t.Fatalf("errors %v", r.Errors)
	}
	if !slices.Equal(devs, []string{"/dev/sda", "/dev/sdb", "/dev/nvme0n1"}) {
		t.Fatalf("disks %v (sdc asleep is left out)", devs)
	}
	// Without the capabilities smartctl calls every SATA disk asleep (seen on
	// the host): that is reported as a missing permission, not skipped.
	caps = false
	r = s.Collect(context.Background())
	if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "/dev/sdc") || !strings.Contains(r.Errors[0], "--smart") {
		t.Fatalf("without caps: %v", r.Errors)
	}
}

// A VM's disks are skipped by what the kernel says, before smartctl: without
// privileges smartctl could not tell them from a physical disk.
func TestSmartSkipsVirtualDisks(t *testing.T) {
	sys := t.TempDir()
	os.MkdirAll(filepath.Join(sys, "sda", "device"), 0o755)
	os.WriteFile(filepath.Join(sys, "sda", "device", "vendor"), []byte("QEMU    \n"), 0o644)
	os.WriteFile(filepath.Join(sys, "sda", "device", "model"), []byte("QEMU HARDDISK   \n"), 0o644)
	read := 0
	s := &Smart{SysBlock: sys, Now: time.Now, HasCaps: func() bool { return false }, Exec: func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "--scan-open" {
			return []byte(`{"devices":[{"name":"/dev/sda","type":"scsi"}]}`), nil
		}
		read++
		return os.ReadFile("testdata/smart/sat-as-scsi-nocaps.json")
	}}
	if r := s.Collect(context.Background()); len(r.Disks) != 0 || len(r.Errors) != 0 || read != 0 {
		t.Fatalf("virtual disk: %+v, smartctl calls %d", r, read)
	}
	// The same answer from a physical disk is a missing permission.
	os.RemoveAll(filepath.Join(sys, "sda"))
	if r := s.Collect(context.Background()); len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "--smart") {
		t.Fatalf("physical disk without caps: %+v", r)
	}
}

func TestSmartWithoutSmartctl(t *testing.T) {
	caps := false
	s := &Smart{SysBlock: t.TempDir(), Now: time.Now, HasCaps: func() bool { return caps }, Exec: func(context.Context, ...string) ([]byte, error) { return nil, errNoSmartctl }}
	if r := s.Collect(context.Background()); len(r.Errors) != 0 {
		t.Fatalf("without smartctl and without --smart nothing is an error: %v", r.Errors)
	}
	caps = true
	if r := s.Collect(context.Background()); len(r.Errors) != 1 {
		t.Fatalf("installed with --smart, a missing smartctl is said: %v", r.Errors)
	}
	if !capRawIO("Name:\tx\nCapEff:\t0000000000220004\n") || capRawIO("CapEff:\t0000000000000004\n") {
		t.Fatal("CAP_SYS_RAWIO is bit 17 of CapEff")
	}
}

func TestSmartMMC(t *testing.T) {
	s := &Smart{SysBlock: "testdata/smart/mini-sys", Now: time.Now, Exec: func(context.Context, ...string) ([]byte, error) { return nil, errors.New("x") }}
	ds := s.mmc()
	if len(ds) != 1 {
		t.Fatalf("want only mmcblk0, got %d", len(ds))
	}
	d := ds[0]
	if d.Model != "Micron MMC32G" || d.Device != "/dev/mmcblk0" || d.Type != "mmc" || d.Health != "ok" || d.CapacityBytes != 61071360*512 {
		t.Fatalf("%+v", d)
	}
	if d.Counters["lifeTimeA"] != 2 || d.Counters["lifeTimeB"] != 1 || d.Counters["preEOL"] != 1 {
		t.Fatalf("counters %v", d.Counters)
	}
	if d.Attributes[0].Raw != "10–20 %" || d.Attributes[1].Raw != "0–10 %" {
		t.Fatalf("attrs %+v", d.Attributes)
	}
}
