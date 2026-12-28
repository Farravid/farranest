package housereview

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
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

	// diagnosis is no finding: only what could not be read has it.
	diagnosis = "diagnosis"
)

const (
	day = 24 * time.Hour
	// A disk or a certificate is told when it has less than this left.
	horizon = 14 * day
	// Under this share of its earlier copies, a backup has shrunk.
	shrunkBelow = 0.5
	memoryNear  = 0.9
	manyRestart = 3
	// What is already open ends with some margin, or a value that wavers around
	// the limit would come and go, with a notice each time.
	diskAgain   = 21 // days
	shrunkAgain = 0.6
	memoryAgain = 0.8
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

	// Why each of those could not be read, empty when it was.
	ReposUnread, RoutesUnread, NamesUnread string
	// BackupErrors is what the agents could not read of the backups, by machine.
	BackupErrors map[string][]string
	// Proxmox is the state of its inventory, and Unlinked the machines that may
	// be one of several guests.
	Proxmox  string
	Unlinked []int64
}

// Route is a host name of the reverse proxy whose target Farranest can't find.
type Route struct{ Host, Text string }

// Candidate is something odd the code found, with the facts that prove it.
type Candidate struct {
	Kind, Resource string
	// Pattern tells apart the errors of one log; empty for the rest.
	Pattern       string
	MachineID     int64
	Name, Link    string
	Level         int // 2: a matter of days
	Title, Detail string
	Proof, Probe  string
	Last          int64 // unix ms of the last line of a log's error
	// Base is the figure it is compared with while it lasts.
	Base int64
	// Container, Unit and MonitorID are what an action could be asked on.
	Container, Unit string
	MonitorID       int64
}

func (c Candidate) id() string { return identity(c.Kind, c.Resource, c.Pattern) }

func identity(kind, resource, pattern string) string {
	if pattern != "" {
		pattern = "\n" + pattern
	}
	return kind + " " + resource + pattern
}

// reading is what a check answers about one thing it looked at: it is there, it
// is no longer there, or nobody knows and why. Only "no longer there" ends a
// finding, and everything not known is told as such, on the page and to the
// model. The zero value is not known, and an open finding that no check
// answers about is not known either (absent): a check can't end one by
// forgetting it.
type reading struct {
	Candidate
	is  answered
	why string
}

type answered int

const (
	unknownIs answered = iota
	goneIs
	thereIs
)

func found(c Candidate) reading { return reading{Candidate: c, is: thereIs} }
func gone(c Candidate) reading  { return reading{Candidate: c, is: goneIs} }

// unknown: c could not be read, because of why. Without a Resource it is every
// finding of its Kind on its machine (without a Kind, all of them).
func unknown(c Candidate, why string) reading { return reading{Candidate: c, why: why} }

// Why something is not known.
const (
	silent      = "It is off or does not answer"
	alerted     = "It has an open alert"
	notRunning  = "It is not running"
	noDetails   = "Docker did not give its details"
	cutShort    = "There are more than Farranest reads"
	nobodySaid  = "No check looked at it in this review"
	restarting  = "It is restarting right now"
	pxSilent    = "Proxmox does not answer"
	pxOff       = "Farranest does not read Proxmox"
	pxRefused   = "Farranest does not use the token of Proxmox, because it can change things"
	pxPartial   = "The token of Proxmox does not see the whole cluster"
	oldAgent    = "Its agent is too old to say it: update it"
	logsOff     = "Reading logs is turned off in its agent"
	backupsBad  = "The backups of %s could not be read whole"
	noMetrics   = "Its metrics could not be read"
	oldMetrics  = "Its metrics are more than two days old"
	fewDays     = "It has less than four days of history"
	fewCopies   = "It has fewer than four copies to compare"
	noFigures   = "Its copies do not say how much they read"
	noCopies    = "It has no copies yet"
	repoNotRead = "The repository has not been read yet"
)

// Unread is something the review could not look at. Machine is empty when it is
// of no machine, Kinds when it is everything on it, and Names when it is the
// machine as a whole.
type Unread struct {
	Kinds   []string `json:"kinds"`
	Machine string   `json:"machine"`
	Names   []string `json:"names"`
	Why     string   `json:"why"`
}

// view is the house as the checks see it.
type view struct {
	House
	up       map[int64]fleet.Machine
	mons     map[int64]uptime.View
	open     map[string]Finding
	restarts map[string]restarts
}

func newView(h House, open []Finding, was map[string]restarts) *view {
	v := &view{House: h, up: map[int64]fleet.Machine{}, mons: map[int64]uptime.View{}, open: map[string]Finding{}, restarts: was}
	for _, m := range h.Machines {
		if Answers(m, h.Now) {
			v.up[m.ID] = m
		}
	}
	for _, m := range h.Monitors {
		v.mons[m.ID] = m
	}
	for _, f := range open {
		v.open[f.id()] = f
	}
	return v
}

func (v *view) isOpen(c Candidate) bool { _, ok := v.open[c.id()]; return ok }

// checks are those that need nothing but the house; those of the logs, the
// metrics and the diagnosis ask each machine (Service.machines).
var checks = []func(*view) []reading{(*view).reach, (*view).loops, (*view).memory, (*view).routes, (*view).connections,
	(*view).untested, (*view).shrunk, (*view).uncovered, (*view).certificates, (*view).orphans, (*view).unwatched}

// outcome is what a review found, what is over and what it could not read.
type outcome struct {
	found  []Candidate
	gone   map[string]bool
	unread []reading
}

// settle puts together what the checks answered.
func (v *view) settle(rs []reading) outcome {
	best := map[string]reading{}
	var order []string
	out := outcome{gone: map[string]bool{}}
	for _, r := range rs {
		if r.Resource == "" {
			out.unread = append(out.unread, r)
			continue
		}
		id := r.id()
		old, ok := best[id]
		if !ok {
			order = append(order, id)
		}
		if !ok || r.sureness() > old.sureness() {
			best[id] = r
		}
	}
	for id, f := range v.open {
		if _, ok := best[id]; ok {
			continue
		}
		r := v.absent(f)
		if r.is == unknownIs && slices.ContainsFunc(out.unread, func(w reading) bool {
			return (w.Kind == "" || w.Kind == f.Kind || w.Kind == LogErrors && f.Pattern != "") && (w.MachineID == 0 || w.MachineID == f.MachineID)
		}) {
			continue // already said, with the rest of its machine or of its kind
		}
		best[id], order = r, append(order, id)
	}
	for _, id := range order {
		switch r := best[id]; r.is {
		case thereIs:
			c := r.Candidate
			c.Level = max(c.Level, 1)
			if fleet.MayStopFarranest(v.Containers, c.Container, c.MachineID, c.Unit) {
				c.Container, c.Unit, c.MonitorID = "", "", 0 // told, never acted on
			}
			out.found = append(out.found, c)
		case goneIs:
			out.gone[id] = true
		default:
			out.unread = append(out.unread, r)
		}
	}
	slices.SortFunc(out.found, func(a, b Candidate) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), strings.Compare(a.id(), b.id()))
	})
	return out
}

// sureness: something seen beats something not read, and that beats not seen.
func (r reading) sureness() int { return map[answered]int{goneIs: 0, unknownIs: 1, thereIs: 2}[r.is] }

// absent is the answer about an open finding that no check answered about: its
// thing is no longer in a list that was read whole, or nobody knows.
func (v *view) absent(f Finding) reading {
	c := Candidate{Kind: f.Kind, Resource: f.Resource, Pattern: f.Pattern, MachineID: f.MachineID, Name: f.Name}
	kind, rest, _ := strings.Cut(f.Resource, ":")
	i := slices.IndexFunc(v.Machines, func(m fleet.Machine) bool { return m.ID == f.MachineID })
	if f.MachineID != 0 && i < 0 {
		return gone(c)
	}
	// has: the thing is still listed; whole: the list says all there is.
	has, whole, why := false, true, cutShort
	switch m := v.up[f.MachineID]; kind {
	case "container":
		j := slices.IndexFunc(v.Containers, func(x fleet.ContainerView) bool { return x.ID == rest })
		if has = j >= 0; has && !runs(v.Containers[j]) {
			return unknown(c, notRunning)
		}
		whole = !slices.Contains(m.Truncated, "containers")
	case "disk":
		_, mount, _ := strings.Cut(rest, ":")
		for _, d := range m.Disks {
			has = has || d.Mount == mount
		}
		whole = len(m.Disks) > 0 && !slices.Contains(m.Truncated, "disks")
	case "monitor":
		if w, ok := v.mons[parseID(rest)]; !ok || w.ArchivedAt != nil {
			return gone(c)
		}
		has = true
	case "repo":
		has = slices.ContainsFunc(v.Repos, func(r fleet.Repo) bool { return r.ID == parseID(rest) })
		whole, why = v.ReposUnread == "", v.ReposUnread
	case "job":
		has = slices.ContainsFunc(v.Jobs, func(j fleet.JobView) bool { return j.ID == parseID(rest) })
		whole = len(v.BackupErrors[m.Name]) == 0 && !slices.Contains(m.Truncated, "jobs")
		why = fmt.Sprintf(backupsBad, m.Name)
	case "guest":
		has = slices.ContainsFunc(v.Guests, func(g proxmox.Guest) bool { return guestKey(g) == f.Resource })
		why = v.proxmoxWhy()
		whole = why == ""
	case "route":
		whole, why = v.RoutesUnread == "", v.RoutesUnread
	default:
		return unknown(c, nobodySaid)
	}
	_, answers := v.up[f.MachineID]
	switch {
	case f.MachineID != 0 && !answers:
		return unknown(c, silent)
	case has:
		return unknown(c, nobodySaid)
	case !whole:
		return unknown(c, why)
	}
	return gone(c)
}

func (v *view) machineName(id int64) string {
	for _, m := range v.Machines {
		if m.ID == id {
			return m.Name
		}
	}
	return ""
}

// unreadList groups what was not read, so that a machine whose logs do not
// answer is one line and not one for each container.
func (v *view) unreadList(rs []reading) []Unread {
	type row struct{ machine, name, why string }
	var order []row
	kinds := map[row][]string{}
	for _, r := range rs {
		k := row{v.machineName(r.MachineID), r.Name, r.why}
		if k.name == k.machine {
			k.name = ""
		}
		if k.why == "" {
			k.why = nobodySaid
		}
		if _, ok := kinds[k]; !ok {
			order, kinds[k] = append(order, k), []string{}
		}
		if r.Kind != "" && !slices.Contains(kinds[k], r.Kind) {
			kinds[k] = append(kinds[k], r.Kind)
		}
	}
	slices.SortFunc(order, func(a, b row) int {
		return cmp.Or(strings.Compare(a.machine, b.machine), strings.Compare(a.why, b.why), strings.Compare(a.name, b.name))
	})
	out := []Unread{}
	for _, k := range order {
		ks := kinds[k]
		slices.Sort(ks)
		i := slices.IndexFunc(out, func(u Unread) bool {
			return u.Machine == k.machine && u.Why == k.why && slices.Equal(u.Kinds, ks) && (len(u.Names) > 0) == (k.name != "")
		})
		if i < 0 {
			i, out = len(out), append(out, Unread{Kinds: ks, Machine: k.machine, Names: []string{}, Why: k.why})
		}
		if k.name != "" {
			out[i].Names = append(out[i].Names, k.name)
		}
	}
	return out
}

func machineKey(id int64) string      { return fmt.Sprintf("machine:%d", id) }
func containerKey(id string) string   { return "container:" + id }
func monitorKey(id int64) string      { return fmt.Sprintf("monitor:%d", id) }
func guestKey(g proxmox.Guest) string { return "guest:" + g.Node + "/" + g.Ref }
func machineLink(id int64) string     { return fmt.Sprintf("/infrastructure/machines/%d", id) }
func monitorLink(id int64) string     { return fmt.Sprintf("/uptime/%d", id) }
func containerLink(id string) string  { return "/containers/" + url.PathEscape(id) }

func parseID(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func failing(s uptime.Status) bool { return s == uptime.StatusDown || s == uptime.StatusDegraded }

// Answers says whether a machine reports: one with an alert of its own (a full
// disk, a failing one) is degraded, and everything else on it still counts.
// One that has just gone silent is degraded too, until that is confirmed.
func Answers(m fleet.Machine, now time.Time) bool {
	return m.Status == "up" || m.Status == "degraded" && m.LastSeen != nil && now.Sub(*m.LastSeen) < 10*time.Minute
}

// reach finds nothing: it says which machines do not answer, and which gave
// lists too long to come whole.
func (v *view) reach() (out []reading) {
	in := map[string][]string{"containers": {Restarts, MemoryLimit, BrokenConnection, LogErrors}, "disks": {DiskFills}, "jobs": {BackupShrunk}}
	for _, m := range v.Machines {
		all := Candidate{MachineID: m.ID, Name: m.Name}
		if m.Status == "pending" {
			continue
		}
		if _, ok := v.up[m.ID]; !ok {
			out = append(out, unknown(all, silent))
			continue
		}
		for _, list := range m.Truncated {
			for _, kind := range in[list] {
				all.Kind = kind
				out = append(out, unknown(all, cutShort))
			}
		}
	}
	return out
}

func runs(c fleet.ContainerView) bool { return c.State == "running" || c.State == "restarting" }

// of is what a finding of kind about c starts from.
func of(kind string, c fleet.ContainerView) Candidate {
	out := Candidate{Kind: kind, Resource: containerKey(c.ID), MachineID: c.MachineID, Name: c.Name, Link: containerLink(c.ID), Container: c.ID}
	if c.MonitorID != nil {
		out.MonitorID = *c.MonitorID
	}
	return out
}

// each asks about the containers that run on the machines that answer.
func (v *view) each(kind string, look func(fleet.Machine, fleet.ContainerView, Candidate) reading) (out []reading) {
	for _, c := range v.Containers {
		if m, ok := v.up[c.MachineID]; ok && runs(c) {
			out = append(out, look(m, c, of(kind, c)))
		}
	}
	return out
}

func (v *view) alert(c Candidate) bool { return failing(v.mons[c.MonitorID].Status) }

// loops: containers that Docker restarts again and again.
func (v *view) loops() []reading {
	return v.each(Restarts, func(_ fleet.Machine, c fleet.ContainerView, f Candidate) reading {
		started := parseTime(c.StartedAt)
		switch {
		case v.alert(f):
			return unknown(f, alerted)
		case c.State == "restarting":
			f.Title = fmt.Sprintf("%s restarts by itself", c.Name)
			f.Detail = fmt.Sprintf("Docker has restarted it %d times, and it is restarting right now", c.RestartCount)
			return found(f)
		case started.IsZero():
			return unknown(f, noDetails)
		case v.Now.Sub(started) >= day:
			return gone(f)
		}
		n := c.RestartCount
		// Recreated, it counts from zero again.
		if was, ok := v.restarts[c.ID]; ok && was.Count <= n && (was.Created == "" || c.Created == "" || was.Created == c.Created) {
			n -= was.Count
		}
		switch open := v.isOpen(f); {
		case n >= manyRestart || open && c.RestartCount > 0:
			f.Title = fmt.Sprintf("%s restarts by itself", c.Name)
			f.Detail = fmt.Sprintf("Docker has restarted it %d times. It last started %s ago", c.RestartCount, ago(v.Now.Sub(started)))
			return found(f)
		case open:
			return unknown(f, "It started less than a day ago")
		}
		return gone(f)
	})
}

func (v *view) memory() []reading {
	return v.each(MemoryLimit, func(m fleet.Machine, c fleet.ContainerView, f Candidate) reading {
		switch {
		case v.alert(f):
			return unknown(f, alerted)
		case c.State == "restarting":
			return unknown(f, restarting)
		case c.MemBytes == nil:
			return unknown(f, noDetails)
		case c.MemLimitBytes == nil || *c.MemLimitBytes == 0 || m.Mem.TotalBytes > 0 && *c.MemLimitBytes >= m.Mem.TotalBytes:
			return gone(f) // it has no limit of its own
		}
		used := float64(*c.MemBytes) / float64(*c.MemLimitBytes)
		if used < memoryNear && (used < memoryAgain || !v.isOpen(f)) {
			return gone(f)
		}
		f.Title = fmt.Sprintf("%s is about to run out of its memory", c.Name)
		f.Detail = fmt.Sprintf("It uses %s of its limit of %s (%d%%)", size(*c.MemBytes), size(*c.MemLimitBytes), int(used*100))
		return found(f)
	})
}

func (v *view) routes() (out []reading) {
	if v.RoutesUnread != "" {
		return []reading{unknown(Candidate{Kind: BrokenConnection}, v.RoutesUnread)}
	}
	for _, r := range v.Routes {
		out = append(out, found(Candidate{Kind: BrokenConnection, Resource: "route:" + r.Host, Name: r.Host, Link: "/infrastructure/map",
			Title: fmt.Sprintf("The proxy sends %s to something that is not there", r.Host), Detail: r.Text}))
	}
	return out
}

var (
	// A variable is the address of a connection when it names what it connects
	// to and says that it is an address: DB_HOST, but not POSTGRES_DB=app nor
	// MAIL_FROM_ADDRESS=noreply.
	connects = regexp.MustCompile(`(?i)^PGHOST$|(^|_)(DB|DATABASE|POSTGRES|POSTGRESQL|PG|PGSQL|MYSQL|MARIADB|MONGO|MONGODB|REDIS|VALKEY|MEMCACHED|MQTT|AMQP|RABBITMQ|KAFKA|NATS|SMTP|ELASTIC|ELASTICSEARCH|OPENSEARCH|INFLUX|INFLUXDB|S3|MINIO|DOCKER|UPSTREAM)_([A-Z0-9_]+_)?(HOST|HOSTNAME|SERVER|ADDR|ADDRESS|ENDPOINT|URL|URI|DSN|BROKER)$`)
	// The address of something else: a sender, or where it listens itself.
	notWhere = regexp.MustCompile(`(?i)(^|_)(FROM|SENDER|MAIL|EMAIL|BIND|LISTEN|PUBLIC|EXTERNAL|ADVERTISED|ALLOWED|ROOT)(_|$)`)
	// Schemes that are only used to connect.
	connectsBy = regexp.MustCompile(`(?i)^(postgres|postgresql|mysql|mariadb|mongodb|rediss?|valkeys?|memcached|amqps?|mqtts?|nats|kafka|smtps?|influxdb)://`)
	// Words of a setting, not hosts.
	noHost = regexp.MustCompile(`(?i)^(none|null|auto|default|true|false|yes|no|on|off|disabled|enabled|[0-9]+)$`)
)

// connectionHost is the host a variable connects to, or "" when it is not sure
// that it is one.
func connectionHost(key, value string) string {
	if notWhere.MatchString(key) || !connects.MatchString(key) && !connectsBy.MatchString(value) {
		return ""
	}
	host := value
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil {
			return ""
		}
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(value); err == nil {
		host = h
	}
	if strings.Contains(host, ".") || net.ParseIP(host) != nil || noHost.MatchString(host) {
		return ""
	}
	return strings.ToLower(host)
}

// connections: containers that point at a name nobody has.
func (v *view) connections() []reading {
	everywhere := map[string]bool{"localhost": true}
	for _, n := range v.Names {
		everywhere[strings.ToLower(n)] = true
	}
	for _, m := range v.Machines {
		everywhere[strings.ToLower(m.Name)], everywhere[strings.ToLower(m.Hostname)] = true, true
	}
	for _, g := range v.Guests {
		everywhere[strings.ToLower(g.Name)] = true
	}
	names := map[int64]map[string]bool{}
	extra := map[string][]string{} // by machine and container
	blind := map[int64]bool{}      // some container did not say its names
	for _, c := range v.Containers {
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
		extra[fmt.Sprint(c.MachineID, " ", c.Name)] = c.ExtraHosts
		// Agents that say when a container was created say its extra_hosts too.
		blind[c.MachineID] = blind[c.MachineID] || c.Created == ""
	}
	return v.each(BrokenConnection, func(m fleet.Machine, c fleet.ContainerView, f Candidate) reading {
		here, hosts := names[c.MachineID], c.ExtraHosts
		short := slices.Contains(m.Truncated, "containers")
		if with, ok := strings.CutPrefix(c.NetworkMode, "container:"); ok {
			if !here[strings.ToLower(with)] {
				if short {
					return unknown(f, cutShort)
				}
				f.Title, f.Level = fmt.Sprintf("%s uses the network of a container that is gone", c.Name), 2
				f.Detail = fmt.Sprintf("Its network is that of %s, which is not among the containers of %s", with, m.Name)
				return found(f)
			}
			hosts = append(slices.Clone(hosts), extra[fmt.Sprint(c.MachineID, " ", with)]...)
		}
		var lost []string
		for _, e := range c.EnvHints {
			host := connectionHost(e.Key, e.Value)
			if host == "" || here[host] || everywhere[host] || slices.ContainsFunc(hosts, func(x string) bool { return strings.EqualFold(x, host) }) {
				continue
			}
			lost = append(lost, e.Key+"="+e.Value)
		}
		switch px := v.proxmoxWhy(); {
		case len(lost) == 0:
			return gone(f)
		case short:
			return unknown(f, cutShort)
		case blind[c.MachineID]:
			return unknown(f, fmt.Sprintf("Not every container of %s says its names: update its agent", m.Name))
		case v.NamesUnread != "":
			return unknown(f, v.NamesUnread)
		case px != "" && px != pxOff:
			return unknown(f, px)
		case c.NetworkMode == "host":
			return unknown(f, "It uses the network of its machine, which finds names in its own way")
		}
		f.Title = fmt.Sprintf("%s points at something that is not there", c.Name)
		f.Detail = fmt.Sprintf("No container of %s and no machine has the name in %s", m.Name, strings.Join(lost, ", "))
		return found(f)
	})
}

// proxmoxWhy is why the list of guests may lack some; "" when it is whole.
func (v *view) proxmoxWhy() string {
	switch v.Proxmox {
	case "ok":
		return ""
	case "off":
		return pxOff
	case "refused":
		return pxRefused
	case "insufficient":
		return pxPartial
	}
	return pxSilent
}

// untested: repositories nobody has ever restored from.
func (v *view) untested() (out []reading) {
	if v.ReposUnread != "" {
		return []reading{unknown(Candidate{Kind: BackupUntested}, v.ReposUnread)}
	}
	for _, r := range v.Repos {
		c := Candidate{Kind: BackupUntested, Resource: fmt.Sprintf("repo:%d", r.ID), MachineID: r.MachineID, Name: r.Name, Link: fmt.Sprintf("/automation/backups/repos/%d", r.ID)}
		switch {
		case slices.ContainsFunc(r.Restores, func(o fleet.RepoOp) bool { return o.State == "done" }):
			out = append(out, gone(c))
		case r.ReadAt == nil:
			out = append(out, unknown(c, cmp.Or(r.ReadError, repoNotRead)))
		case r.Snapshots == 0:
			out = append(out, unknown(c, noCopies))
		default:
			c.Title = fmt.Sprintf("Nothing has ever been restored from %s", r.Name)
			c.Detail = fmt.Sprintf("It keeps %d copies, and Farranest has no restore from it that ended well", r.Snapshots)
			out = append(out, found(c))
		}
	}
	return out
}

// shrunk compares the last good copy of a restic job with the median of those
// before it, or with what was usual when the finding was opened: after some
// small copies, small would be the usual.
func (v *view) shrunk() (out []reading) {
	for _, j := range v.Jobs {
		if j.Tool != "restic" {
			continue // the others don't say how much they read
		}
		c := Candidate{Kind: BackupShrunk, Resource: fmt.Sprintf("job:%d", j.ID), MachineID: j.MachineID, Name: j.Title, MonitorID: j.MonitorID,
			Link: fmt.Sprintf("/automation/backups/%d", j.ID), Level: 2}
		if _, ok := v.up[j.MachineID]; !ok {
			continue // reach says it
		}
		if failing(j.Status) {
			out = append(out, unknown(c, alerted))
			continue
		}
		var read []int64
		ended := 0
		for _, r := range j.Runs {
			if r.End == 0 || r.Result != "ok" && r.Result != "warning" {
				continue
			}
			ended++
			if r.Restic != nil {
				read = append(read, r.Restic.ProcessedBytes)
			}
		}
		was, limit := v.open[c.id()], shrunkBelow
		switch {
		case was.Base > 0:
			c.Base, limit = was.Base, shrunkAgain
		case len(read) >= 4:
			c.Base = median(read[:len(read)-1])
		}
		switch {
		case len(read) == 0 && ended > 0 || c.Base == 0 && len(read) >= 4:
			out = append(out, unknown(c, noFigures))
		case len(read) == 0 || c.Base == 0:
			out = append(out, unknown(c, fewCopies))
		case float64(read[len(read)-1]) < limit*float64(c.Base):
			c.Title = fmt.Sprintf("The backup %s saves much less than before", j.Title)
			c.Detail = fmt.Sprintf("The last copy read %s, and the ones before it about %s", size(uint64(read[len(read)-1])), size(uint64(c.Base)))
			out = append(out, found(c))
		default:
			out = append(out, gone(c))
		}
	}
	return out
}

// uncovered: machines nothing makes a backup of.
func (v *view) uncovered() (out []reading) {
	if len(v.up) == 0 {
		return nil
	}
	why := "" // a backup may be in what was not read, on any machine
	for _, m := range v.Machines {
		if len(v.BackupErrors[m.Name]) > 0 || slices.Contains(m.Truncated, "jobs") {
			why = fmt.Sprintf(backupsBad, m.Name)
			break
		}
	}
	house := Candidate{Kind: NoBackup, Resource: "house", Name: "house", Link: "/automation/backups"}
	none := len(v.Jobs) == 0 && len(v.Stores) == 0
	switch {
	case !none:
		out = append(out, gone(house))
	case why != "":
		out = append(out, unknown(house, why))
	default:
		house.Title, house.Detail = "No machine has a backup", "Farranest knows of no scheduled backup and no backup store"
		out = append(out, found(house))
	}
	covered, guests := map[int64]bool{}, false // guests: there are copies of guests of Proxmox
	vzdump := false
	for _, j := range v.Jobs {
		covered[j.MachineID] = covered[j.MachineID] || j.Tool != "pbs"
		vzdump = vzdump || j.Tool == "vzdump"
	}
	for _, s := range v.Stores {
		guests = guests || slices.ContainsFunc(s.Groups, func(b agentproto.BackupGroup) bool { return b.Type != "host" })
	}
	guest := map[int64]proxmox.Guest{}
	for _, g := range v.Guests {
		if g.MachineID != 0 {
			guest[g.MachineID] = g
		}
	}
	for id, m := range v.up {
		c := Candidate{Kind: NoBackup, Resource: machineKey(id), MachineID: id, Name: m.Name, Link: machineLink(id)}
		px := v.proxmoxWhy()
		switch {
		case covered[id] || saved(m, guest[id], vzdump, v.Stores):
			out = append(out, gone(c))
			continue
		case none && !v.isOpen(c):
			continue // the house as a whole says it
		case why != "":
			out = append(out, unknown(c, why))
			continue
		case (vzdump || guests) && guest[id].VMID == 0 && px != "":
			out = append(out, unknown(c, px))
			continue
		case (vzdump || guests) && slices.Contains(v.Unlinked, id):
			out = append(out, unknown(c, "It is not clear which guest of Proxmox it is"))
			continue
		}
		c.Title, c.Detail = fmt.Sprintf("%s has no backup", m.Name), "It has no scheduled backup, and no backup store has a copy of it"
		out = append(out, found(c))
	}
	return out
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

func ofMonitor(kind string, m uptime.View) Candidate {
	return Candidate{Kind: kind, Resource: monitorKey(m.ID), MachineID: m.MachineID, Name: m.Name, Link: monitorLink(m.ID), MonitorID: m.ID}
}

// certificates that should have been renewed by now. What renews certificates
// does it with a third of their life left; a tls monitor opens an incident at
// the same point as this.
func (v *view) certificates() (out []reading) {
	for _, m := range v.Monitors {
		c := ofMonitor(CertExpiring, m)
		if m.ArchivedAt != nil {
			continue
		}
		if m.CertExpiresAt == nil {
			if v.isOpen(c) {
				out = append(out, unknown(c, "Its monitor no longer reads the certificate"))
			}
			continue
		}
		left, limit := m.CertExpiresAt.Sub(v.Now), horizon/2
		if m.CertIssuedAt != nil {
			limit = min(horizon, m.CertExpiresAt.Sub(*m.CertIssuedAt)/6)
		}
		date := m.CertExpiresAt.UTC().Format("2006-01-02")
		switch {
		case left >= limit:
			out = append(out, gone(c))
			continue
		case failing(m.Status):
			out = append(out, unknown(c, alerted))
			continue
		case m.Paused || m.Status == uptime.StatusRetired:
			out = append(out, unknown(c, "Its monitor is paused"))
			continue
		case left <= 0:
			c.Detail = fmt.Sprintf("It expired on %s", date)
		default:
			c.Detail = fmt.Sprintf("It expires in %d days, on %s", int(left/day), date)
		}
		c.Title = fmt.Sprintf("The certificate of %s is not being renewed", m.Name)
		if left <= 3*day {
			c.Level = 2
		}
		out = append(out, found(c))
	}
	return out
}

// orphans: monitors of something that is no longer there.
func (v *view) orphans() (out []reading) {
	for _, m := range v.Monitors {
		if m.ArchivedAt != nil {
			continue
		}
		c := ofMonitor(MonitorOrphan, m)
		if m.Status != uptime.StatusRetired && !(m.Paused && strings.HasPrefix(m.LastMessage, "Paused: ") && strings.HasSuffix(m.LastMessage, "is no longer in Farranest")) {
			out = append(out, gone(c))
			continue
		}
		c.Title, c.Detail = fmt.Sprintf("The monitor %s watches nothing", m.Name), cmp.Or(m.LastMessage, "What it watched is no longer in Farranest")
		out = append(out, found(c))
	}
	return out
}

// unwatched: machines and guests that could stop without anybody knowing.
func (v *view) unwatched() (out []reading) {
	for id, m := range v.up {
		c := Candidate{Kind: NoMonitor, Resource: machineKey(id), MachineID: id, Name: m.Name, Link: machineLink(id), Title: fmt.Sprintf("%s is not watched", m.Name)}
		switch w, has := v.mons[m.MonitorID]; {
		case m.MonitorID != 0 && has && !w.Paused:
			out = append(out, gone(c))
			continue
		case has:
			c.Detail = "Nobody is told if it stops answering: its monitor is paused"
		default:
			c.Detail = "Nobody is told if it stops answering: it has no monitor"
		}
		out = append(out, found(c))
	}
	if why := v.proxmoxWhy(); why != "" && why != pxOff {
		all := Candidate{Kind: NoMonitor}
		all.Name = "Proxmox"
		out = append(out, unknown(all, why))
		if why != pxPartial {
			return out // its guests are those of an earlier reading, or none
		}
	}
	for _, g := range v.Guests {
		c := Candidate{Kind: NoMonitor, Resource: guestKey(g), Name: g.Name, Link: "/infrastructure/machines"}
		switch {
		case g.Template || g.Power != "always" || g.MachineID != 0 || g.MonitorID != 0 || g.Status == "stopped" || g.Status == "paused":
			out = append(out, gone(c))
		case g.Status != "running":
			out = append(out, unknown(c, "Proxmox does not say whether it runs"))
		default:
			c.Title = fmt.Sprintf("%s is not watched", g.Name)
			c.Detail = fmt.Sprintf("It runs in Proxmox (%s) with no monitor and no Farranest agent", g.Ref)
			out = append(out, found(c))
		}
	}
	return out
}

// disks says which disks of m fill up within the horizon at the pace of the
// last two weeks. err is that of reading points.
func (v *view) disks(m fleet.Machine, points []fleet.Point, err error) (out []reading) {
	if len(m.Disks) == 0 {
		return []reading{unknown(Candidate{Kind: DiskFills, MachineID: m.ID, Name: m.Name}, "It does not say its disks")}
	}
	for _, d := range m.Disks {
		c := Candidate{Kind: DiskFills, Resource: fmt.Sprintf("disk:%d:%s", m.ID, d.Mount), MachineID: m.ID, Name: d.Mount, Link: machineLink(m.ID)}
		if slices.ContainsFunc(m.Thresholds, func(t fleet.Threshold) bool {
			return t.Metric == "disk" && t.Target != nil && *t.Target == d.Mount && failing(t.Status)
		}) {
			out = append(out, unknown(c, alerted))
			continue
		}
		if err != nil {
			out = append(out, unknown(c, noMetrics))
			continue
		}
		left, days, why := fillsIn(points, "disk:"+d.Mount, d.Pct, v.Now)
		switch {
		case why != "":
			out = append(out, unknown(c, why))
			continue
		case left >= horizon.Hours()/24 && (left > diskAgain || !v.isOpen(c)):
			out = append(out, gone(c))
			continue
		}
		c.Title = fmt.Sprintf("The disk %s of %s will be full in %d days", d.Mount, m.Name, int(left))
		c.Detail = fmt.Sprintf("It is at %.0f%% (%s free) and has kept growing for the last %d days", d.Pct, size(d.TotalBytes-min(d.UsedBytes, d.TotalBytes)), days)
		if left < 3 {
			c.Level = 2
		}
		out = append(out, found(c))
	}
	return out
}

// fillsIn is in how many days a series gets to 100 (never: infinite), or why it
// is not known; days are those its history covers. The pace is the median of
// those between every two days, so that one odd day doesn't make it; and the
// last days must grow too: a big file copied a week ago is not a trend. With a
// short history one jump is in most pairs, so it must also grow without its
// biggest rise, taken over two steps because a night's jump can fall in two days.
func fillsIn(points []fleet.Point, key string, current float64, now time.Time) (left float64, days int, why string) {
	byDay := map[int][]float64{}
	newest := horizon
	for _, p := range points {
		age := now.Sub(time.UnixMilli(p.T))
		if v := p.V[key]; v != nil && age >= 0 && age < horizon {
			d := 13 - int(age/day)
			byDay[d] = append(byDay[d], *v)
			newest = min(newest, age)
		}
	}
	xs := slices.Sorted(maps.Keys(byDay))
	if len(xs) < 4 {
		return 0, 0, fewDays
	}
	if newest > 2*day {
		return 0, 0, oldMetrics
	}
	rise := func(a, b int) float64 { return median(byDay[b]) - median(byDay[a]) }
	pace := func(xs []int) float64 {
		var s []float64
		for i, a := range xs {
			for _, b := range xs[i+1:] {
				s = append(s, rise(a, b)/float64(b-a))
			}
		}
		return median(s)
	}
	first, last := xs[0], xs[len(xs)-1]
	rest := math.Inf(1)
	for i := range xs[2:] {
		a, b := xs[i], xs[i+2]
		rest = min(rest, (rise(first, last)-rise(a, b))/float64(last-first-(b-a)))
	}
	days = last - first + 1
	slope := min(pace(xs), pace(xs[len(xs)-4:]), rest)
	if slope <= 0 {
		return math.Inf(1), days, ""
	}
	return (100 - current) / slope, days, ""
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
