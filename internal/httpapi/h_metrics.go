package httpapi

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
)

// Prometheus exposition (text format 0.0.4). Every label takes values from a
// closed set or names something Farranest watches (monitors, machines, disks,
// mounts, backup jobs), so the series grow with the monitors: a container
// appears only through its monitor, and goes when that monitor is archived.
// LAN devices are only counted (ARCHITECTURE.md, "Prometheus").

var monitorStatuses = []uptime.Status{uptime.StatusUp, uptime.StatusDegraded, uptime.StatusDown, uptime.StatusUnknown,
	uptime.StatusMaintenance, uptime.StatusPaused, uptime.StatusOff, uptime.StatusRetired}

var machineStatuses = []string{"up", "degraded", "down", "off"}

// Docker's own container states; anything else counts as "other".
var containerStates = []string{"created", "running", "paused", "restarting", "removing", "exited", "dead"}

type promWriter struct {
	w    io.Writer
	seen map[string]bool
}

// family writes HELP and TYPE once, before the first sample of a metric.
func (p *promWriter) family(name, typ, help string) {
	if p.seen[name] {
		return
	}
	p.seen[name] = true
	fmt.Fprintf(p.w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

func (p *promWriter) sample(name string, v float64, labels ...string) {
	var b strings.Builder
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteByte('{')
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(labels[i])
			b.WriteString(`="`)
			b.WriteString(promEscape(labels[i+1]))
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(promFloat(v))
	b.WriteByte('\n')
	io.WriteString(p.w, b.String())
}

func promEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func promFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, c *req) {
	if !s.Settings.Get().Metrics.Enabled {
		writeErr(w, http.StatusNotFound, "metrics_disabled", "The Prometheus endpoint is off; turn it on in Settings › API & MCP")
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	p := &promWriter{w: w, seen: map[string]bool{}}

	p.family("farranest_build_info", "gauge", "Farranest version; the value is always 1.")
	p.sample("farranest_build_info", 1, "version", s.Version)

	// AGENTS.md: Views() reads the database for every monitor, so once per scrape.
	views := s.Engine.Views()
	s.writeMonitors(p, views)
	if s.Fleet != nil {
		writeMachines(p, s.Fleet.Scrape(views))
	}
	if s.Updates != nil {
		pending := 0
		for _, it := range s.Updates.Items(r.Context(), "") {
			if updatePending(it) {
				pending++
			}
		}
		p.family("farranest_container_updates_pending", "gauge", "Containers with a newer image version not applied yet.")
		p.sample("farranest_container_updates_pending", float64(pending))
	}
	if s.Network != nil {
		if devs, err := s.Network.Devices(r.Context(), "all", ""); err == nil {
			var known, unknown, online float64
			for _, d := range devs {
				if d.Known {
					known++
				} else {
					unknown++
				}
				if d.Online {
					online++
				}
			}
			p.family("farranest_network_devices", "gauge", "Devices the scanner has seen on the LAN, by whether a person marked them as known.")
			p.sample("farranest_network_devices", known, "known", "true")
			p.sample("farranest_network_devices", unknown, "known", "false")
			p.family("farranest_network_devices_online", "gauge", "Devices that answered the last scan.")
			p.sample("farranest_network_devices_online", online)
		}
	}
}

// updatePending counts what the Containers page marks with an arrow (same
// rule as updates.Manager.Widget).
func updatePending(it updates.Item) bool {
	switch it.State {
	case updates.StAvailable, updates.StScheduled, updates.StSkipped, updates.StWaitingAge, updates.StAwaiting:
		return true
	case updates.StFailed:
		return it.Available != nil
	}
	return false
}

func (s *Server) writeMonitors(p *promWriter, views []uptime.View) {
	vs := make([]uptime.View, 0, len(views))
	for _, v := range views {
		if v.ArchivedAt == nil {
			vs = append(vs, v)
		}
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i].ID < vs[j].ID })
	p.family("farranest_monitor_up", "gauge", "1 when the monitor is up or degraded, 0 otherwise; absent while retired or off, which are not outages.")
	for _, v := range vs {
		if v.Status == uptime.StatusRetired || v.Status == uptime.StatusOff {
			continue
		}
		p.sample("farranest_monitor_up", b2f(v.Status == uptime.StatusUp || v.Status == uptime.StatusDegraded), monLabels(v)...)
	}
	p.family("farranest_monitor_status", "gauge", "The monitor's state: 1 for the current one, 0 for the others.")
	for _, v := range vs {
		for _, st := range monitorStatuses {
			p.sample("farranest_monitor_status", b2f(v.Status == st), append(monLabels(v), "status", string(st))...)
		}
	}
	p.family("farranest_monitor_latency_seconds", "gauge", "Latency of the monitor's last check.")
	for _, v := range vs {
		if v.LatencyMs != nil {
			p.sample("farranest_monitor_latency_seconds", *v.LatencyMs/1000, monLabels(v)...)
		}
	}
	p.family("farranest_monitor_uptime_ratio", "gauge", "Share of checks up or degraded over the window (24h or 30d), 0 to 1.")
	for _, v := range vs {
		if v.Uptime24h != nil {
			p.sample("farranest_monitor_uptime_ratio", *v.Uptime24h/100, append(monLabels(v), "window", "24h")...)
		}
		if v.Uptime30d != nil {
			p.sample("farranest_monitor_uptime_ratio", *v.Uptime30d/100, append(monLabels(v), "window", "30d")...)
		}
	}
	p.family("farranest_monitor_tls_expiry_timestamp_seconds", "gauge", "When the monitor's TLS certificate expires, in Unix seconds.")
	for _, v := range vs {
		if v.CertExpiresAt != nil {
			p.sample("farranest_monitor_tls_expiry_timestamp_seconds", float64(v.CertExpiresAt.Unix()), monLabels(v)...)
		}
	}
}

func monLabels(v uptime.View) []string {
	return []string{"monitor_id", strconv.FormatInt(v.ID, 10), "monitor", v.Name, "type", v.Type}
}

func machLabels(m fleet.ScrapeMachine) []string {
	return []string{"machine_id", strconv.FormatInt(m.ID, 10), "machine", m.Name}
}

func writeMachines(p *promWriter, ms []fleet.ScrapeMachine) {
	p.family("farranest_machine_up", "gauge", "1 when the machine's agent is reporting now, 0 otherwise.")
	for _, m := range ms {
		p.sample("farranest_machine_up", b2f(m.Reporting), machLabels(m)...)
	}
	p.family("farranest_machine_status", "gauge", "The machine's state: 1 for the current one, 0 for the others.")
	for _, m := range ms {
		for _, st := range machineStatuses {
			p.sample("farranest_machine_status", b2f(m.Status == st), append(machLabels(m), "status", st)...)
		}
	}
	// Readings of a machine whose agent is quiet or whose monitor is paused are left out, not repeated.
	p.family("farranest_machine_cpu_usage_ratio", "gauge", "CPU in use, 0 to 1.")
	for _, m := range ms {
		if x := m.Metrics; x != nil && x.CPU.Pct != nil {
			p.sample("farranest_machine_cpu_usage_ratio", *x.CPU.Pct/100, machLabels(m)...)
		}
	}
	p.family("farranest_machine_load1", "gauge", "Load average over one minute.")
	for _, m := range ms {
		if x := m.Metrics; x != nil && x.CPU.Load1 != nil {
			p.sample("farranest_machine_load1", *x.CPU.Load1, machLabels(m)...)
		}
	}
	p.family("farranest_machine_cpu_temperature_celsius", "gauge", "CPU temperature.")
	for _, m := range ms {
		if x := m.Metrics; x != nil && x.CPU.TempC != nil {
			p.sample("farranest_machine_cpu_temperature_celsius", *x.CPU.TempC, machLabels(m)...)
		}
	}
	p.family("farranest_machine_memory_used_bytes", "gauge", "Memory in use.")
	for _, m := range ms {
		if x := m.Metrics; x != nil && x.Mem.TotalBytes > 0 {
			p.sample("farranest_machine_memory_used_bytes", float64(x.Mem.UsedBytes), machLabels(m)...)
		}
	}
	p.family("farranest_machine_memory_total_bytes", "gauge", "Total memory.")
	for _, m := range ms {
		if x := m.Metrics; x != nil && x.Mem.TotalBytes > 0 {
			p.sample("farranest_machine_memory_total_bytes", float64(x.Mem.TotalBytes), machLabels(m)...)
		}
	}
	p.family("farranest_machine_memory_pressure_ratio", "gauge", "Share of the time some task waited for memory, 0 to 1.")
	for _, m := range ms {
		if x := m.Metrics; x != nil && x.MemPressurePct != nil {
			p.sample("farranest_machine_memory_pressure_ratio", *x.MemPressurePct/100, machLabels(m)...)
		}
	}
	p.family("farranest_machine_filesystem_used_bytes", "gauge", "Space in use on each mounted filesystem the agent watches.")
	for _, m := range ms {
		if x := m.Metrics; x != nil {
			for _, d := range x.Disks {
				p.sample("farranest_machine_filesystem_used_bytes", float64(d.UsedBytes), append(machLabels(m), "mount", d.Mount)...)
			}
		}
	}
	p.family("farranest_machine_filesystem_size_bytes", "gauge", "Size of each mounted filesystem the agent watches.")
	for _, m := range ms {
		if x := m.Metrics; x != nil {
			for _, d := range x.Disks {
				p.sample("farranest_machine_filesystem_size_bytes", float64(d.TotalBytes), append(machLabels(m), "mount", d.Mount)...)
			}
		}
	}
	p.family("farranest_machine_containers", "gauge", "Containers on the machine by Docker state.")
	for _, m := range ms {
		if m.Metrics == nil {
			continue
		}
		other := 0
		for st, n := range m.Containers {
			if !slices.Contains(containerStates, st) {
				other += n
			}
		}
		for _, st := range containerStates {
			p.sample("farranest_machine_containers", float64(m.Containers[st]), append(machLabels(m), "state", st)...)
		}
		p.sample("farranest_machine_containers", float64(other), append(machLabels(m), "state", "other")...)
	}
	p.family("farranest_machine_packages_pending", "gauge", "System packages with an update available.")
	p.family("farranest_machine_packages_security_pending", "gauge", "Pending system package updates that fix a security issue.")
	p.family("farranest_machine_reboot_required", "gauge", "1 when the system asks for a reboot to finish an update.")
	for _, m := range ms {
		if k := m.Packages; k != nil {
			p.sample("farranest_machine_packages_pending", float64(k.Pending), machLabels(m)...)
			p.sample("farranest_machine_packages_security_pending", float64(k.Security), machLabels(m)...)
			p.sample("farranest_machine_reboot_required", b2f(k.RebootRequired), machLabels(m)...)
		}
	}
	p.family("farranest_disk_smart_healthy", "gauge", "1 when the disk's own SMART verdict is passed, 0 when it reports a failure.")
	p.family("farranest_disk_smart_status", "gauge", "Farranest's judgement of the disk (counters over time included): 1 for the current state, 0 for the others.")
	p.family("farranest_disk_temperature_celsius", "gauge", "Disk temperature from SMART.")
	for _, m := range ms {
		for _, d := range m.Smart {
			// disk_id is model and serial: a swapped disk on the same device
			// is a new series, not a continuation of the old one.
			l := append(machLabels(m), "disk", d.Device, "disk_id", d.ID, "model", d.Model)
			p.sample("farranest_disk_smart_healthy", b2f(d.Health != "failed"), l...)
			for _, st := range []uptime.Status{uptime.StatusUp, uptime.StatusDegraded, uptime.StatusDown, uptime.StatusUnknown} {
				p.sample("farranest_disk_smart_status", b2f(d.Status == st), append(l, "status", string(st))...)
			}
			if d.TempC != nil {
				p.sample("farranest_disk_temperature_celsius", *d.TempC, l...)
			}
		}
	}
	p.family("farranest_backup_last_run_timestamp_seconds", "gauge", "When the backup job's newest finished run ended, in Unix seconds.")
	p.family("farranest_backup_last_run_success", "gauge", "1 when the backup job's newest finished run ended well (ok or warning), 0 when it failed.")
	p.family("farranest_backup_last_success_timestamp_seconds", "gauge", "When the backup job's newest good run ended, in Unix seconds.")
	for _, m := range ms {
		for _, b := range m.Backups {
			l := append(machLabels(m), "plan_id", strconv.FormatInt(b.ID, 10), "plan", b.Plan)
			if b.Last != nil {
				p.sample("farranest_backup_last_run_timestamp_seconds", float64(b.Last.End)/1000, l...)
				p.sample("farranest_backup_last_run_success", b2f(b.Last.Result == "ok" || b.Last.Result == "warning"), l...)
			}
			if b.LastOK != nil {
				p.sample("farranest_backup_last_success_timestamp_seconds", float64(b.LastOK.End)/1000, l...)
			}
		}
	}
}
