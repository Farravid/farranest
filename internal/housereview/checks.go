package housereview

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/uptime"
)

// Kinds of finding.
const (
	DiskFills        = "disk_fills"
	BackupUntested   = "backup_untested"
	BackupShrunk     = "backup_shrunk"
	CertExpiring     = "cert_expiring"
	Restarts         = "restarts"
	LogErrors        = "log_errors"
	MemoryLimit      = "memory_limit"
	BrokenConnection = "broken_connection"
	MonitorOrphan    = "monitor_orphan"
	NoBackup         = "no_backup"
	NoMonitor        = "no_monitor"
)

const (
	day = 24 * time.Hour
	// A disk or a certificate is told when it has less than this left.
	horizon = 14 * day
	// Under this share of its earlier copies, a backup has shrunk.
	shrunkBelow = 0.5
	memoryNear  = 0.9
	manyRestart = 3
)

// House is what Farranest already knows of the whole house.
type House struct {
	Now        time.Time
	Machines   []fleet.Machine
	Containers []fleet.ContainerView
	Monitors   []uptime.View
	Jobs       []fleet.JobView // the backups
	Stores     []fleet.StoreView
	Repos      []fleet.Repo
	Guests     []proxmox.Guest
	// Routes are those of the reverse proxy that lead nowhere.
	Routes []Route
	// Names are the hosts something else answers for: devices of the network.
	Names []string
	// Unread are the parts that could not be read, as keys of candidates.hold.
	Unread []string
}

// Route is a host name of the reverse proxy whose target Farranest can't find.
type Route struct{ Host, Text string }

// Candidate is something odd the code found, with the facts that prove it.
type Candidate struct {
	Kind, Resource string
	MachineID      int64
	Name, Link     string
	Level          int // 2: a matter of days
	Title, Detail  string
	Proof, Probe   string
	// Container, Unit and MonitorID are what an action could be asked on.
	Container, Unit string
	MonitorID       int64
}

func (c Candidate) id() string { return c.Kind + " " + c.Resource }

// candidates are the odd things of one review and what it could not look at:
// what was found there before stays as it was.
type candidates struct {
	list []Candidate
	held map[string]bool
}

func (cs *candidates) add(c Candidate) {
	if slices.ContainsFunc(cs.list, func(o Candidate) bool { return o.id() == c.id() }) {
		return // the same thing, seen another way
	}
	c.Level = max(c.Level, 1)
	cs.list = append(cs.list, c)
}

// hold keeps a finding open without a new reading: its resource has an open
// incident, which already told the person, or could not be read.
func (cs *candidates) hold(key string) { cs.held[key] = true }

func (cs *candidates) holds(kind, resource string, machine int64) bool {
	return cs.held[kind] || cs.held[resource] || cs.held[kind+" "+resource] || machine != 0 && cs.held[machineKey(machine)]
}

func machineKey(id int64) string     { return fmt.Sprintf("machine:%d", id) }
func containerKey(id string) string  { return "container:" + id }
func monitorKey(id int64) string     { return fmt.Sprintf("monitor:%d", id) }
func machineLink(id int64) string    { return fmt.Sprintf("/infrastructure/machines/%d", id) }
func monitorLink(id int64) string    { return fmt.Sprintf("/uptime/%d", id) }
func containerLink(id string) string { return "/containers/" + url.PathEscape(id) }

func failing(s uptime.Status) bool { return s == uptime.StatusDown || s == uptime.StatusDegraded }

// Answers says whether a machine reports: one with an alert of its own (a full
// disk, a failing one) is degraded, and everything else on it still counts.
// One that has just gone silent is degraded too, until that is confirmed.
func Answers(m fleet.Machine, now time.Time) bool {
	return m.Status == "up" || m.Status == "degraded" && m.LastSeen != nil && now.Sub(*m.LastSeen) < 10*time.Minute
}

// check runs the checks that need nothing but h. open says whether a finding
// is already open; restarts are the counts of an earlier review.
func check(h House, open func(kind, resource string) bool, restarts map[string]int) *candidates {
	cs := &candidates{held: map[string]bool{}}
	for _, k := range h.Unread {
		cs.hold(k)
	}
	mons := map[int64]uptime.View{}
	for _, m := range h.Monitors {
		mons[m.ID] = m
	}
	up := map[int64]fleet.Machine{}
	for _, m := range h.Machines {
		switch {
		case Answers(m, h.Now):
			up[m.ID] = m
		case m.Status != "pending":
			cs.hold(machineKey(m.ID))
		}
	}
	h.containers(cs, up, mons, open, restarts)
	h.connections(cs, up)
	h.backups(cs, up)
	h.watching(cs, up, mons)
	return cs
}

func (h House) containers(cs *candidates, up map[int64]fleet.Machine, mons map[int64]uptime.View, open func(string, string) bool, restarts map[string]int) {
	for _, c := range h.Containers {
		m, ok := up[c.MachineID]
		if !ok || c.State != "running" {
			continue
		}
		id, mon := containerKey(c.ID), int64(0)
		if c.MonitorID != nil {
			mon = *c.MonitorID
		}
		if failing(mons[mon].Status) {
			cs.hold(id)
			continue
		}
		base := Candidate{Resource: id, MachineID: c.MachineID, Name: c.Name, Link: containerLink(c.ID), Container: c.ID, MonitorID: mon}
		if started := parseTime(c.StartedAt); !started.IsZero() && h.Now.Sub(started) < day {
			before, known := restarts[c.ID]
			if !known || before > c.RestartCount {
				before = 0 // recreated: it counts from zero again
			}
			if n := c.RestartCount - before; n >= manyRestart || c.RestartCount > 0 && open(Restarts, id) {
				f := base
				f.Kind, f.Title = Restarts, fmt.Sprintf("%s restarts by itself", c.Name)
				f.Detail = fmt.Sprintf("Docker has restarted it %d times. It last started %s ago", c.RestartCount, ago(h.Now.Sub(started)))
				cs.add(f)
			}
		}
		if c.MemBytes != nil && c.MemLimitBytes != nil && *c.MemLimitBytes > 0 && (m.Mem.TotalBytes == 0 || *c.MemLimitBytes < m.Mem.TotalBytes) {
			if used := float64(*c.MemBytes) / float64(*c.MemLimitBytes); used >= memoryNear {
				f := base
				f.Kind, f.Title = MemoryLimit, fmt.Sprintf("%s is about to run out of its memory", c.Name)
				f.Detail = fmt.Sprintf("It uses %s of its limit of %s (%d%%)", size(*c.MemBytes), size(*c.MemLimitBytes), int(used*100))
				cs.add(f)
			}
		}
	}
}

// namesHost: variables whose value is a host even without a scheme or a port.
// POSTGRES_DB=app or S3_BUCKET=photos are not.
var namesHost = regexp.MustCompile(`(?i)(HOST|HOSTNAME|SERVER|ADDR|ADDRESS|ENDPOINT|UPSTREAM|BROKER)$`)

func (h House) connections(cs *candidates, up map[int64]fleet.Machine) {
	for _, r := range h.Routes {
		cs.add(Candidate{Kind: BrokenConnection, Resource: "route:" + r.Host, Name: r.Host, Link: "/infrastructure/map",
			Title: fmt.Sprintf("The proxy sends %s to something that is not there", r.Host), Detail: r.Text})
	}
	everywhere := map[string]bool{"localhost": true}
	for _, n := range h.Names {
		everywhere[strings.ToLower(n)] = true
	}
	for _, m := range h.Machines {
		everywhere[strings.ToLower(m.Name)], everywhere[strings.ToLower(m.Hostname)] = true, true
	}
	for _, g := range h.Guests {
		everywhere[strings.ToLower(g.Name)] = true
	}
	names := map[int64]map[string]bool{}
	for _, c := range h.Containers {
		if names[c.MachineID] == nil {
			names[c.MachineID] = map[string]bool{}
		}
		here := names[c.MachineID]
		here[strings.ToLower(c.Name)] = true
		if c.ComposeService != nil {
			here[strings.ToLower(*c.ComposeService)] = true
		}
		for _, n := range c.Networks {
			for _, a := range n.Aliases {
				here[strings.ToLower(a)] = true
			}
		}
	}
	for _, c := range h.Containers {
		m, ok := up[c.MachineID]
		if !ok || c.State != "running" {
			continue
		}
		if slices.Contains(m.Truncated, "containers") {
			cs.hold(BrokenConnection + " " + containerKey(c.ID)) // the missing one may be in the part that did not come
			continue
		}
		here := names[c.MachineID]
		f := Candidate{Kind: BrokenConnection, Resource: containerKey(c.ID), MachineID: c.MachineID, Name: c.Name, Link: containerLink(c.ID), Container: c.ID}
		if c.MonitorID != nil {
			f.MonitorID = *c.MonitorID
		}
		if net, ok := strings.CutPrefix(c.NetworkMode, "container:"); ok {
			if !here[strings.ToLower(net)] {
				f.Title, f.Level = fmt.Sprintf("%s uses the network of a container that is gone", c.Name), 2
				f.Detail = fmt.Sprintf("Its network is that of %s, which is not among the containers of %s", net, m.Name)
				cs.add(f)
			}
			continue
		}
		if c.NetworkMode == "host" {
			continue // the machine resolves its names, not Docker
		}
		var lost []string
		for _, e := range c.EnvHints {
			host, sure := hintHost(e.Value)
			host = strings.ToLower(host)
			if host == "" || strings.Contains(host, ".") || net.ParseIP(host) != nil || here[host] || everywhere[host] || !sure && !namesHost.MatchString(e.Key) ||
				e.Key == "HOST" || e.Key == "HOSTNAME" {
				continue
			}
			lost = append(lost, e.Key+"="+e.Value)
		}
		if len(lost) > 0 {
			f.Title = fmt.Sprintf("%s points at something that is not there", c.Name)
			f.Detail = fmt.Sprintf("No container of %s and no machine has the name in %s", m.Name, strings.Join(lost, ", "))
			cs.add(f)
		}
	}
}

// hintHost is the host of an environment value; sure when its shape says that
// it is one (it has a scheme or a port).
func hintHost(v string) (host string, sure bool) {
	if strings.Contains(v, "://") {
		if u, err := url.Parse(v); err == nil {
			return u.Hostname(), true
		}
		return "", false
	}
	if h, _, err := net.SplitHostPort(v); err == nil {
		return h, true
	}
	return v, false
}

func (h House) backups(cs *candidates, up map[int64]fleet.Machine) {
	for _, r := range h.Repos {
		if r.ReadAt == nil || r.Snapshots == 0 {
			continue
		}
		if !slices.ContainsFunc(r.Restores, func(o fleet.RepoOp) bool { return o.State == "done" }) {
			cs.add(Candidate{Kind: BackupUntested, Resource: fmt.Sprintf("repo:%d", r.ID), MachineID: r.MachineID, Name: r.Name,
				Link:  fmt.Sprintf("/automation/backups/repos/%d", r.ID),
				Title: fmt.Sprintf("Nothing has ever been restored from %s", r.Name), Detail: fmt.Sprintf("It keeps %d copies, and Farranest has no restore from it that ended well", r.Snapshots)})
		}
	}
	covered := map[int64]bool{}
	vzdump := false
	for _, j := range h.Jobs {
		covered[j.MachineID] = covered[j.MachineID] || j.Tool != "pbs"
		vzdump = vzdump || j.Tool == "vzdump"
		if failing(j.Status) {
			cs.hold(fmt.Sprintf("job:%d", j.ID))
			continue
		}
		if last, usual, ok := shrunk(j); ok {
			cs.add(Candidate{Kind: BackupShrunk, Resource: fmt.Sprintf("job:%d", j.ID), MachineID: j.MachineID, Name: j.Title, MonitorID: j.MonitorID,
				Link: fmt.Sprintf("/automation/backups/%d", j.ID), Level: 2,
				Title:  fmt.Sprintf("The backup %s saves much less than before", j.Title),
				Detail: fmt.Sprintf("The last copy read %s, and the ones before it about %s", size(uint64(last)), size(uint64(usual)))})
		}
	}
	if len(up) == 0 {
		return
	}
	if len(h.Jobs) == 0 && len(h.Stores) == 0 {
		cs.add(Candidate{Kind: NoBackup, Resource: "house", Name: "house", Link: "/automation/backups",
			Title: "No machine has a backup", Detail: "Farranest knows of no scheduled backup and no backup store"})
		return
	}
	guest := map[int64]proxmox.Guest{}
	for _, g := range h.Guests {
		if g.MachineID != 0 {
			guest[g.MachineID] = g
		}
	}
	for id, m := range up {
		if covered[id] || saved(m, guest[id], vzdump, h.Stores) {
			continue
		}
		if slices.Contains(m.Truncated, "jobs") {
			cs.hold(NoBackup + " " + machineKey(id))
			continue
		}
		cs.add(Candidate{Kind: NoBackup, Resource: machineKey(id), MachineID: id, Name: m.Name, Link: machineLink(id),
			Title: fmt.Sprintf("%s has no backup", m.Name), Detail: "It has no scheduled backup, and no backup store has a copy of it"})
	}
}

// saved: some store or Proxmox backs up the whole machine.
func saved(m fleet.Machine, g proxmox.Guest, vzdump bool, stores []fleet.StoreView) bool {
	if g.VMID != 0 && vzdump {
		return true // which guests a vzdump job takes is not known
	}
	for _, s := range stores {
		for _, b := range s.Groups {
			if b.Type == "host" && (strings.EqualFold(b.ID, m.Name) || strings.EqualFold(b.ID, m.Hostname)) || g.VMID != 0 && b.Type != "host" && b.ID == fmt.Sprint(g.VMID) {
				return true
			}
		}
	}
	return false
}

// shrunk compares the last good copy with the median of those before it.
func shrunk(j fleet.JobView) (last, usual int64, ok bool) {
	var read []int64
	for _, r := range j.Runs {
		if r.End != 0 && (r.Result == "ok" || r.Result == "warning") && r.Restic != nil && r.Restic.ProcessedBytes > 0 {
			read = append(read, r.Restic.ProcessedBytes)
		}
	}
	if len(read) < 4 {
		return 0, 0, false
	}
	last = read[len(read)-1]
	usual = median(read[:len(read)-1])
	return last, usual, float64(last) < shrunkBelow*float64(usual)
}

func (h House) watching(cs *candidates, up map[int64]fleet.Machine, mons map[int64]uptime.View) {
	for _, m := range h.Monitors {
		if m.ArchivedAt != nil {
			continue
		}
		key := monitorKey(m.ID)
		if failing(m.Status) {
			cs.hold(key)
			continue
		}
		f := Candidate{Resource: key, MachineID: m.MachineID, Name: m.Name, Link: monitorLink(m.ID), MonitorID: m.ID}
		if left, soon := certLeft(m, h.Now); soon {
			f.Kind, f.Title = CertExpiring, fmt.Sprintf("The certificate of %s is not being renewed", m.Name)
			f.Detail = fmt.Sprintf("It expires in %d days, on %s", int(left/day), m.CertExpiresAt.UTC().Format("2006-01-02"))
			if left <= 3*day {
				f.Level = 2
			}
			cs.add(f)
			continue
		}
		if m.Status == uptime.StatusRetired || m.Paused && strings.HasPrefix(m.LastMessage, "Paused: ") && strings.HasSuffix(m.LastMessage, "is no longer in Farranest") {
			f.Kind, f.Title, f.Detail = MonitorOrphan, fmt.Sprintf("The monitor %s watches nothing", m.Name), m.LastMessage
			if f.Detail == "" {
				f.Detail = "What it watched is no longer in Farranest"
			}
			cs.add(f)
		}
	}
	for id, m := range up {
		w, has := mons[m.MonitorID]
		if m.MonitorID != 0 && has && !w.Paused {
			continue
		}
		detail := "Nobody is told if it stops answering: it has no monitor"
		if has {
			detail = "Nobody is told if it stops answering: its monitor is paused"
		}
		cs.add(Candidate{Kind: NoMonitor, Resource: machineKey(id), MachineID: id, Name: m.Name, Link: machineLink(id),
			Title: fmt.Sprintf("%s is not watched", m.Name), Detail: detail})
	}
	for _, g := range h.Guests {
		if g.Status == "running" && !g.Template && g.Power == "always" && g.MachineID == 0 && g.MonitorID == 0 {
			cs.add(Candidate{Kind: NoMonitor, Resource: "guest:" + g.Node + "/" + g.Ref, Name: g.Name, Link: "/infrastructure/machines",
				Title: fmt.Sprintf("%s is not watched", g.Name), Detail: fmt.Sprintf("It runs in Proxmox (%s) with no monitor and no Farranest agent", g.Ref)})
		}
	}
}

// certLeft says whether a certificate should have been renewed by now. What
// renews certificates does it with a third of their life left; a tls monitor
// opens an incident at the same point as this.
func certLeft(m uptime.View, now time.Time) (time.Duration, bool) {
	if m.CertExpiresAt == nil || m.Paused {
		return 0, false
	}
	left, limit := m.CertExpiresAt.Sub(now), horizon/2
	if m.CertIssuedAt != nil {
		limit = min(horizon, m.CertExpiresAt.Sub(*m.CertIssuedAt)/6)
	}
	return left, left > 0 && left < limit
}

// disks says which disks of m fill up within the horizon at the pace of the
// last two weeks.
func disks(m fleet.Machine, points []fleet.Point, now time.Time, cs *candidates) {
	for _, d := range m.Disks {
		res := fmt.Sprintf("disk:%d:%s", m.ID, d.Mount)
		if slices.ContainsFunc(m.Thresholds, func(t fleet.Threshold) bool {
			return t.Metric == "disk" && t.Target != nil && *t.Target == d.Mount && failing(t.Status)
		}) {
			cs.hold(res)
			continue
		}
		left, ok := fillsIn(points, "disk:"+d.Mount, d.Pct, now)
		if !ok {
			continue
		}
		c := Candidate{Kind: DiskFills, Resource: res, MachineID: m.ID, Name: d.Mount, Link: machineLink(m.ID),
			Title:  fmt.Sprintf("The disk %s of %s will be full in %d days", d.Mount, m.Name, int(left)),
			Detail: fmt.Sprintf("It is at %.0f%% (%s free) and has kept growing for the last two weeks", d.Pct, size(d.TotalBytes-min(d.UsedBytes, d.TotalBytes)))}
		if left < 3 {
			c.Level = 2
		}
		cs.add(c)
	}
}

// fillsIn is in how many days a series gets to 100. The pace is the median of
// those between every two days, so that one odd day doesn't make it; and the
// last days must grow too: a big file copied a week ago is not a trend.
func fillsIn(points []fleet.Point, key string, current float64, now time.Time) (float64, bool) {
	byDay := map[int][]float64{}
	for _, p := range points {
		age := now.Sub(time.UnixMilli(p.T))
		if v := p.V[key]; v != nil && age >= 0 && age < horizon {
			d := 13 - int(age/day)
			byDay[d] = append(byDay[d], *v)
		}
	}
	var xs []int
	for d := range byDay {
		xs = append(xs, d)
	}
	slices.Sort(xs)
	if len(xs) < 4 {
		return 0, false
	}
	pace := func(xs []int) float64 {
		var s []float64
		for i, a := range xs {
			for _, b := range xs[i+1:] {
				s = append(s, (median(byDay[b])-median(byDay[a]))/float64(b-a))
			}
		}
		return median(s)
	}
	slope := min(pace(xs), pace(xs[len(xs)-4:]))
	if slope <= 0 {
		return 0, false
	}
	left := (100 - current) / slope
	return left, left < horizon.Hours()/24
}

func median[T int64 | float64](v []T) T {
	s := slices.Clone(v)
	slices.Sort(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

func parseTime(s *string) time.Time {
	if s == nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, *s)
	return t
}

func ago(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h", int(d.Hours()))
}

func size(n uint64) string {
	f, unit := float64(n), 0
	units := []string{"B", "KB", "MB", "GB", "TB"}
	for f >= 1000 && unit < len(units)-1 {
		f, unit = f/1000, unit+1
	}
	if f < 10 && unit > 0 {
		return fmt.Sprintf("%.1f %s", f, units[unit])
	}
	return fmt.Sprintf("%.0f %s", f, units[unit])
}
