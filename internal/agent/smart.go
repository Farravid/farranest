package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// SmartInterval is how often the disks are read: often enough for a
// temperature chart, slower than metrics because smartctl can take seconds
// per disk. A disk in standby is not woken up (-n standby).
const SmartInterval = 5 * time.Minute

// Smart reads the health of the machine's physical disks: smartctl for SATA,
// SAS and NVMe, sysfs for eMMC (no privileges needed). smartctl needs
// CAP_SYS_RAWIO (SATA) and CAP_SYS_ADMIN (NVMe), which the unit only gets
// with install.sh --smart; without them each disk is reported as an error.
type Smart struct {
	// Exec runs smartctl with these arguments and returns its stdout. It is
	// never a shell: the arguments are fixed flags and a /dev path.
	Exec     func(ctx context.Context, args ...string) ([]byte, error)
	SysBlock string // /sys/block
	DevRoot  string // "" in production; tests put a fake /dev under it
	Now      func() time.Time
	// HasCaps: the agent runs with install.sh --smart's capabilities.
	HasCaps func() bool

	mu   sync.Mutex
	last *agentproto.SmartReport
	ver  int
}

// NewSmart returns nil where there is nothing to read (not Linux).
func NewSmart() *Smart {
	if runtime.GOOS != "linux" {
		return nil
	}
	return &Smart{Exec: runSmartctl, SysBlock: "/sys/block", Now: time.Now, HasCaps: procCaps}
}

func smartctlPath() string {
	for _, p := range []string{"/usr/sbin/smartctl", "/sbin/smartctl", "/usr/local/sbin/smartctl"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p, _ := exec.LookPath("smartctl")
	return p
}

var errNoSmartctl = errors.New("smartctl is not installed (smartmontools package)")

func runSmartctl(ctx context.Context, args ...string) ([]byte, error) {
	p := smartctlPath()
	if p == "" {
		return nil, errNoSmartctl
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, p, args...).Output()
	// smartctl's exit status is a bit mask that also flags disk problems; the
	// JSON says what happened, so a non-zero exit with output is not an error.
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(out) > 0 {
		err = nil
	}
	return out, err
}

// Run reads the disks now and then every SmartInterval.
func (s *Smart) Run(ctx context.Context) {
	for {
		r := s.Collect(ctx)
		s.mu.Lock()
		s.last = &r
		s.ver++
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(SmartInterval):
		}
	}
}

// Latest is the last reading and a version that changes with each one.
func (s *Smart) Latest() (*agentproto.SmartReport, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last, s.ver
}

// Collect reads every physical disk once.
func (s *Smart) Collect(ctx context.Context) agentproto.SmartReport {
	r := agentproto.SmartReport{At: s.Now().UnixMilli(), Disks: []agentproto.SmartDisk{}}
	r.Disks = append(r.Disks, s.mmc()...)
	devs, err := s.scan(ctx)
	if err != nil {
		// Without smartmontools there is nothing to say, unless the agent was
		// installed to read SMART (install.sh --smart): then it is missing.
		if !errors.Is(err, errNoSmartctl) || s.HasCaps() {
			r.Errors = append(r.Errors, err.Error())
		}
		return r
	}
	for _, d := range devs {
		if s.virtual(d.name) {
			continue
		}
		disk, skip, err := s.read(ctx, d.name, d.typ)
		switch {
		case err != nil:
			r.Errors = append(r.Errors, d.name+": "+err.Error())
		case !skip:
			r.Disks = append(r.Disks, disk)
		}
	}
	return r
}

// ErrAsleep: the disk is in standby and was not woken up (ParseSmartctl
// returns it with skip true).
var ErrAsleep = errors.New("the disk is asleep")

// ErrUnidentified: smartctl could not even read the disk's model.
// Without CAP_SYS_RAWIO that is what a SATA disk read as SCSI gives.
var ErrUnidentified = errors.New("smartctl got nothing from the disk")

// virtual: a disk of a virtual machine, by the vendor and model the kernel
// shows (readable without privileges; smartctl without them can't tell).
func (s *Smart) virtual(dev string) bool {
	base := filepath.Join(s.SysBlock, strings.TrimPrefix(dev, "/dev/"), "device")
	v, _ := os.ReadFile(filepath.Join(base, "vendor"))
	m, _ := os.ReadFile(filepath.Join(base, "model"))
	return virtualDisk.Match(v) || virtualDisk.Match(m)
}

// procCaps reports whether this process holds CAP_SYS_RAWIO, which only
// install.sh --smart gives the unit.
func procCaps() bool {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	return capRawIO(string(b))
}

func capRawIO(status string) bool {
	const sysRawIO = 17
	for _, l := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(l, "CapEff:"); ok {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
			return err == nil && n&(1<<sysRawIO) != 0
		}
	}
	return false
}

type scanned struct{ name, typ string }

var (
	devPath  = regexp.MustCompile(`^/dev/[A-Za-z0-9/_-]{1,64}$`)
	devType  = regexp.MustCompile(`^[a-z0-9,+]{1,32}$`)
	nvmeCtrl = regexp.MustCompile(`^/dev/nvme[0-9]+$`)
	mmcDisk  = regexp.MustCompile(`^mmcblk[0-9]+$`)
)

func (s *Smart) scan(ctx context.Context) ([]scanned, error) {
	out, err := s.Exec(ctx, "--scan-open", "-j")
	if err != nil {
		return nil, err
	}
	var v struct {
		Devices []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("smartctl --scan-open: %w", err)
	}
	var list []scanned
	for _, d := range v.Devices {
		name := d.Name
		// The namespace, not the controller: it is how the rest of the
		// machine (disks, I/O) names it, and the name must not change.
		if d.Type == "nvme" && nvmeCtrl.MatchString(name) {
			if _, err := os.Stat(s.DevRoot + name + "n1"); err == nil {
				name += "n1"
			}
		}
		if !devPath.MatchString(name) || !devType.MatchString(d.Type) {
			continue
		}
		list = append(list, scanned{name, d.Type})
	}
	return list, nil
}

// read runs smartctl -a on one device. skip: not a disk with SMART (a virtual
// disk, or asleep: it is not woken up).
func (s *Smart) read(ctx context.Context, dev, typ string) (agentproto.SmartDisk, bool, error) {
	out, err := s.Exec(ctx, "-j", "-a", "-n", "standby", "-d", typ, dev)
	if err != nil {
		return agentproto.SmartDisk{}, false, err
	}
	d, skip, err := ParseSmartctl(out, dev, typ)
	if errors.Is(err, ErrAsleep) || errors.Is(err, ErrUnidentified) {
		// Without CAP_SYS_RAWIO smartctl calls a SATA disk asleep, or gets
		// nothing from it: that is a missing permission, not a disk to skip.
		if !s.HasCaps() {
			return d, false, errors.New("no permission to read its SMART data (the agent needs the permissions from install.sh --smart)")
		}
		return d, true, nil
	}
	// A SATA disk behind a SCSI layer answers SCSI commands as vendor «ATA»:
	// its SMART needs the SAT pass-through.
	if err == nil && typ == "scsi" && strings.EqualFold(d.Model, "ATA") {
		return s.read(ctx, dev, "sat")
	}
	return d, skip, err
}

type smartctlJSON struct {
	Smartctl struct {
		ExitStatus int `json:"exit_status"`
		Messages   []struct {
			String string `json:"string"`
		} `json:"messages"`
	} `json:"smartctl"`
	ModelName       string `json:"model_name"`
	ScsiVendor      string `json:"scsi_vendor"`
	ScsiProduct     string `json:"scsi_product"`
	SerialNumber    string `json:"serial_number"`
	FirmwareVersion string `json:"firmware_version"`
	ScsiRevision    string `json:"scsi_revision"`
	UserCapacity    struct {
		Bytes uint64 `json:"bytes"`
	} `json:"user_capacity"`
	RotationRate *int `json:"rotation_rate"`
	SmartSupport *struct {
		Available bool `json:"available"`
	} `json:"smart_support"`
	SmartStatus *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	Temperature *struct {
		Current *float64 `json:"current"`
	} `json:"temperature"`
	PowerOnTime *struct {
		Hours *int64 `json:"hours"`
	} `json:"power_on_time"`
	PowerCycleCount *int64 `json:"power_cycle_count"`
	ATAAttributes   *struct {
		Table []struct {
			ID         int    `json:"id"`
			Name       string `json:"name"`
			Value      *int   `json:"value"`
			Worst      *int   `json:"worst"`
			Thresh     *int   `json:"thresh"`
			WhenFailed string `json:"when_failed"`
			Flags      struct {
				Prefailure bool `json:"prefailure"`
			} `json:"flags"`
			Raw struct {
				Value  int64  `json:"value"`
				String string `json:"string"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
	ATAErrorLog *struct {
		Summary struct {
			Count *int64 `json:"count"`
		} `json:"summary"`
	} `json:"ata_smart_error_log"`
	ATASelfTest *struct {
		Standard struct {
			Table []struct {
				Type struct {
					String string `json:"string"`
				} `json:"type"`
				Status struct {
					String string `json:"string"`
					Passed *bool  `json:"passed"`
				} `json:"status"`
				LifetimeHours *int64 `json:"lifetime_hours"`
			} `json:"table"`
		} `json:"standard"`
	} `json:"ata_smart_self_test_log"`
	NVMeLog      json.RawMessage `json:"nvme_smart_health_information_log"`
	NVMeSelfTest *struct {
		Table []struct {
			Code struct {
				String string `json:"string"`
			} `json:"self_test_code"`
			Result struct {
				Value  int    `json:"value"`
				String string `json:"string"`
			} `json:"self_test_result"`
			PowerOnHours *int64 `json:"power_on_hours"`
		} `json:"table"`
	} `json:"nvme_self_test_log"`
}

var virtualDisk = regexp.MustCompile(`(?i)qemu|vbox|virtual|vmware|xen`)

// ATA attributes whose raw value the hub watches over time.
var ataCounters = map[int]string{5: "reallocated", 197: "pending", 198: "uncorrectable", 187: "reportedUncorrect", 199: "crc"}

// NVMe critical warning bit 1: temperature over or under its threshold. Some
// firmwares raise it on false readings, so alone it is a warning; any other
// bit (spare, reliability, read-only, backup) fails.
const nvmeTempWarning = 0x02

// ParseSmartctl turns smartctl -j -a into a SmartDisk (pure, for tests).
func ParseSmartctl(b []byte, dev, typ string) (agentproto.SmartDisk, bool, error) {
	var j smartctlJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return agentproto.SmartDisk{}, false, fmt.Errorf("unreadable smartctl output: %w", err)
	}
	var msgs []string
	for _, m := range j.Smartctl.Messages {
		msgs = append(msgs, m.String)
	}
	msg := strings.Join(msgs, "; ")
	if strings.Contains(msg, "STANDBY") || strings.Contains(msg, "SLEEP") {
		return agentproto.SmartDisk{}, true, ErrAsleep
	}
	denied := strings.Contains(msg, "Permission denied") || strings.Contains(msg, "Operation not permitted")
	model := strings.TrimSpace(j.ModelName)
	if model == "" {
		model = strings.TrimSpace(j.ScsiVendor + " " + j.ScsiProduct)
	}
	if model == "" && !denied {
		return agentproto.SmartDisk{}, true, ErrUnidentified
	}
	if virtualDisk.MatchString(model) || virtualDisk.MatchString(j.ScsiVendor) {
		return agentproto.SmartDisk{}, true, nil
	}
	// Bits 0 and 1: the command line was refused or the device could not be
	// opened. The rest flag the disk's own state and come with data, except
	// a refused command: without CAP_SYS_ADMIN an NVMe answers its identity
	// but not its health log (exit 4), and that is no reading.
	if j.Smartctl.ExitStatus&0x03 != 0 || denied {
		if msg == "" {
			msg = fmt.Sprintf("smartctl exited with status %d", j.Smartctl.ExitStatus)
		}
		if denied {
			msg = fmt.Sprintf("%s (the agent needs the permissions from install.sh --smart)", msg)
		}
		return agentproto.SmartDisk{}, false, errors.New(msg)
	}
	if typ == "scsi" && strings.EqualFold(strings.TrimSpace(j.ScsiVendor), "ATA") {
		return agentproto.SmartDisk{Model: "ATA"}, false, nil
	}
	if j.SmartSupport != nil && !j.SmartSupport.Available && typ != "nvme" {
		return agentproto.SmartDisk{}, true, nil
	}
	fw := j.FirmwareVersion
	if fw == "" {
		fw = j.ScsiRevision
	}
	d := agentproto.SmartDisk{
		Device: dev, Type: typ, Model: model, Serial: strings.TrimSpace(j.SerialNumber), Firmware: strings.TrimSpace(fw),
		CapacityBytes: j.UserCapacity.Bytes, RotationRPM: j.RotationRate, Health: "ok",
		Counters: map[string]int64{}, Attributes: []agentproto.SmartAttr{}, PowerCycles: j.PowerCycleCount,
	}
	d.ID = diskID(d.Model, d.Serial, dev)
	if j.Temperature != nil {
		d.TempC = j.Temperature.Current
	}
	if j.PowerOnTime != nil {
		d.PowerOnHours = j.PowerOnTime.Hours
	}
	if j.ATAAttributes != nil {
		for _, a := range j.ATAAttributes.Table {
			d.Attributes = append(d.Attributes, agentproto.SmartAttr{ID: a.ID, Name: a.Name, Value: a.Value, Worst: a.Worst, Thresh: a.Thresh,
				Raw: a.Raw.String, Failing: failing(a.WhenFailed), Prefail: a.Flags.Prefailure})
			if k, ok := ataCounters[a.ID]; ok {
				d.Counters[k] = rawCount(a.Raw.String, a.Raw.Value)
			}
			switch failing(a.WhenFailed) {
			case "now":
				d.Health = "failed"
			case "past":
				d.Warnings = addWarning(d.Warnings, "prefail_past")
			}
		}
	}
	if j.ATAErrorLog != nil && j.ATAErrorLog.Summary.Count != nil {
		d.Counters["errorLog"] = *j.ATAErrorLog.Summary.Count
	}
	if j.SmartStatus != nil && !j.SmartStatus.Passed && typ != "nvme" {
		d.Health = "failed"
	}
	if len(j.NVMeLog) > 0 && string(j.NVMeLog) != "null" {
		nvmeLog(&d, j.NVMeLog)
	}
	if j.ATASelfTest != nil && len(j.ATASelfTest.Standard.Table) > 0 {
		t := j.ATASelfTest.Standard.Table[0]
		d.SelfTest = &agentproto.SmartSelfTest{Type: t.Type.String, Result: t.Status.String, Passed: t.Status.Passed != nil && *t.Status.Passed, Hours: t.LifetimeHours}
		if t.Status.Passed != nil && !*t.Status.Passed {
			d.Warnings = addWarning(d.Warnings, "selftest_failed")
		}
	}
	if j.NVMeSelfTest != nil && len(j.NVMeSelfTest.Table) > 0 {
		t := j.NVMeSelfTest.Table[0]
		d.SelfTest = &agentproto.SmartSelfTest{Type: t.Code.String, Result: t.Result.String, Passed: t.Result.Value == 0, Hours: t.PowerOnHours}
		if t.Result.Value >= 5 && t.Result.Value <= 7 { // fatal or segment failures; the rest are aborts
			d.Warnings = addWarning(d.Warnings, "selftest_failed")
		}
	}
	return d, false, nil
}

func failing(when string) string {
	switch {
	case when == "now":
		return "now"
	case when == "past":
		return "past"
	}
	return ""
}

func addWarning(ws []string, w string) []string {
	for _, x := range ws {
		if x == w {
			return ws
		}
	}
	return append(ws, w)
}

// rawCount: the first number of smartctl's formatted raw value. Some vendors
// pack several fields into the 48-bit raw value; the formatted string has
// the count first.
func rawCount(s string, v int64) int64 {
	f := strings.Fields(s)
	if len(f) > 0 {
		if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			return n
		}
	}
	return v
}

var idUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func diskID(model, serial, dev string) string {
	if serial == "" {
		serial = strings.TrimPrefix(dev, "/dev/")
	}
	id := strings.Trim(idUnsafe.ReplaceAllString(model+"-"+serial, "_"), "_-")
	if len(id) > 120 {
		id = id[:120]
	}
	return id
}

// NVMe health log keys in smartctl's order, with the counters they feed.
var nvmeFields = []struct{ key, name, counter string }{
	{"critical_warning", "Critical Warning", "criticalWarning"},
	{"temperature", "Temperature", ""},
	{"available_spare", "Available Spare", "spare"},
	{"available_spare_threshold", "Available Spare Threshold", "spareThreshold"},
	{"percentage_used", "Percentage Used", "percentUsed"},
	{"data_units_read", "Data Units Read", ""},
	{"data_units_written", "Data Units Written", ""},
	{"host_reads", "Host Read Commands", ""},
	{"host_writes", "Host Write Commands", ""},
	{"controller_busy_time", "Controller Busy Time", ""},
	{"power_cycles", "Power Cycles", ""},
	{"power_on_hours", "Power On Hours", ""},
	{"unsafe_shutdowns", "Unsafe Shutdowns", "unsafeShutdowns"},
	{"media_errors", "Media and Data Integrity Errors", "mediaErrors"},
	{"num_err_log_entries", "Error Information Log Entries", "errorLog"},
	{"warning_temp_time", "Warning Comp. Temperature Time", ""},
	{"critical_comp_time", "Critical Comp. Temperature Time", ""},
	{"temperature_sensors", "Temperature Sensors", ""},
}

func nvmeLog(d *agentproto.SmartDisk, raw json.RawMessage) {
	var log map[string]json.RawMessage
	if json.Unmarshal(raw, &log) != nil {
		return
	}
	for _, f := range nvmeFields {
		v, ok := log[f.key]
		if !ok {
			continue
		}
		val := strings.Trim(string(v), "[]")
		val = strings.ReplaceAll(val, ",", ", ")
		if f.key == "critical_warning" {
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				val = fmt.Sprintf("0x%02x", n)
			}
		}
		d.Attributes = append(d.Attributes, agentproto.SmartAttr{Name: f.name, Raw: val})
		if f.counter != "" {
			var n int64
			if json.Unmarshal(v, &n) == nil {
				d.Counters[f.counter] = n
			}
		}
	}
	cw, ok := d.Counters["criticalWarning"]
	if ok && cw&^nvmeTempWarning != 0 {
		d.Health = "failed"
	}
	if ok && cw&nvmeTempWarning != 0 {
		d.Warnings = addWarning(d.Warnings, "temperature")
	}
}

// --- eMMC (sysfs) ---

// eMMC manufacturer ids (JEDEC) for a readable model name.
var mmcMakers = map[string]string{"0x000011": "Toshiba", "0x000013": "Micron", "0x000015": "Samsung", "0x000045": "SanDisk", "0x000070": "Kingston", "0x000090": "SK hynix", "0x0000fe": "Micron"}

// mmc reads the eMMC disks' wear from sysfs: life_time (two estimates, in
// steps of 10 % of the rated life) and pre_eol_info (1 normal, 2 warning,
// 3 urgent). SD cards don't report them and are left out.
func (s *Smart) mmc() []agentproto.SmartDisk {
	var out []agentproto.SmartDisk
	paths, _ := filepath.Glob(filepath.Join(s.SysBlock, "mmcblk*"))
	sort.Strings(paths)
	for _, p := range paths {
		name := filepath.Base(p)
		if !mmcDisk.MatchString(name) { // mmcblk0boot0 and the like are hardware partitions of the same chip
			continue
		}
		read := func(f string) string {
			b, _ := os.ReadFile(filepath.Join(p, "device", f))
			return strings.TrimSpace(string(b))
		}
		if read("type") != "MMC" {
			continue
		}
		lt := strings.Fields(read("life_time"))
		eol := read("pre_eol_info")
		if len(lt) == 0 && eol == "" {
			continue
		}
		model := strings.TrimSpace(mmcMakers[read("manfid")] + " " + read("name"))
		d := agentproto.SmartDisk{Device: "/dev/" + name, Type: "mmc", Model: model, Serial: read("serial"), Firmware: read("fwrev"),
			Health: "ok", Counters: map[string]int64{}, Attributes: []agentproto.SmartAttr{}}
		d.ID = diskID(d.Model, d.Serial, d.Device)
		if b, err := os.ReadFile(filepath.Join(p, "size")); err == nil {
			if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil {
				d.CapacityBytes = n * 512
			}
		}
		for i, k := range []string{"lifeTimeA", "lifeTimeB"} {
			if i < len(lt) {
				if n, err := strconv.ParseInt(lt[i], 0, 64); err == nil {
					d.Counters[k] = n
					d.Attributes = append(d.Attributes, agentproto.SmartAttr{Name: "Device Life Time Est. Type " + string(rune('A'+i)), Raw: lifeRange(n)})
				}
			}
		}
		if n, err := strconv.ParseInt(eol, 0, 64); err == nil {
			d.Counters["preEOL"] = n
			d.Attributes = append(d.Attributes, agentproto.SmartAttr{Name: "Pre-EOL Info", Raw: map[int64]string{1: "normal", 2: "warning", 3: "urgent"}[n]})
			switch n {
			case 3:
				d.Health = "failed"
			case 2:
				d.Warnings = addWarning(d.Warnings, "eol_warning")
			}
		}
		out = append(out, d)
	}
	return out
}

// lifeRange: JEDEC life time estimate 0x01–0x0A = 0–10 % … 90–100 % of the
// rated life used, 0x0B = exceeded, 0x00 = not defined.
func lifeRange(n int64) string {
	switch {
	case n >= 1 && n <= 10:
		return fmt.Sprintf("%d–%d %%", (n-1)*10, n*10)
	case n == 11:
		return "> 100 %"
	}
	return "—"
}
