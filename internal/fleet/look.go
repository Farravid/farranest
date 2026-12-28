package fleet

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/netcheck"
	"github.com/farravid/farranest/internal/uptime"
)

// What Farranest reads inside a machine to find out why something fails. Its
// agent looks, hides the secrets and cuts what it sends; here it is cut again,
// because an agent may lie, and container ids get their names. On its own host
// the hub reads Docker by itself. Everything returned is text from outside.

// Machine.Look has the values of Machine.Checks. disabled: allow.look is false
// in its agent.yml.

// LookError is a read that was not done. The agent's text comes from outside.
type LookError struct{ Msg string }

func (e *LookError) Error() string { return e.Msg }

var (
	ErrLookOff  = errors.New("look_off")
	ErrLookOld  = errors.New("look_old")
	ErrLookArgs = errors.New("invalid_look")
	// ErrMeasureOnly: the machine runs Windows, where the agent only measures.
	ErrMeasureOnly = errors.New("measure_only")
	ErrLookAnswer  = errors.New("look_answer")
	ErrLookSlow    = errors.New("look_slow")
)

// lookWait is what a read may take: the agent gives up at 25 seconds and says why.
const lookWait = 32 * time.Second

// maxHostSearches is how many logs of its own Docker the hub searches at once,
// the same as an agent.
const maxHostSearches = 2

func (m *mstate) look() string {
	switch {
	case m.measuresOnly():
		return checksUnsupported
	case slices.Contains(m.features, agentproto.FeatureLookOff):
		return checksDisabled
	case m.peer == nil && (len(m.features) == 0 || slices.Contains(m.features, agentproto.FeatureLook)):
		return checksOffline
	case !slices.Contains(m.features, agentproto.FeatureLook):
		return checksOld
	}
	return checksReady
}

func look[T any](ctx context.Context, f *Fleet, id int64, name string, args any) (T, error) {
	var out T
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return out, ErrNotFound
	}
	p, state := m.peer, m.look()
	f.mu.Unlock()
	switch {
	case state == checksUnsupported:
		return out, ErrMeasureOnly
	case state == checksDisabled:
		return out, ErrLookOff
	case state == checksOld:
		return out, ErrLookOld
	case p == nil:
		return out, ErrNotConnected
	}
	return ask[T](ctx, p, lookWait, name, args)
}

func ask[T any](ctx context.Context, p Peer, wait time.Duration, name string, args any) (T, error) {
	var out T
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	data, err := p.Call(ctx, name, args)
	var refused *RemoteError
	switch {
	case errors.As(err, &refused):
		return out, &LookError{checkText(refused.Msg)}
	case errors.Is(err, context.DeadlineExceeded):
		return out, ErrLookSlow
	case err != nil:
		return out, err
	}
	if decodeReport(data, &out) != nil {
		return out, ErrLookAnswer
	}
	return out, nil
}

// lookHost: the hub reads this container's Docker by itself, unless the owner
// of the machine turned looking off. Until its agent says so after a restart
// of the hub, that is not known.
func (f *Fleet) lookHost(t target) (bool, error) {
	if !f.useHost(t) {
		return false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.ms[t.mid]; m != nil {
		switch {
		case m.look() == checksDisabled:
			return true, ErrLookOff
		case m.version != "" && m.peer == nil && len(m.features) == 0:
			return true, ErrNotConnected
		}
	}
	return true, nil
}

// containerNames gives a machine's containers by the start of their id.
func (f *Fleet) containerNames(id int64) func(string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := map[string]string{}
	if m := f.ms[id]; m != nil {
		for _, c := range m.containers {
			if len(c.ID) >= 12 {
				names[c.ID[:12]] = c.Name
			}
		}
	}
	return func(id string) string {
		if len(id) < 12 {
			return id
		}
		if n := names[id[:12]]; n != "" {
			return n
		}
		return id[:12]
	}
}

// LookLogs returns the newest lines of a machine's journal that match.
func (f *Fleet) LookLogs(ctx context.Context, id int64, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	if q.Source == "container" {
		return agentproto.LookLogs{}, ErrLookArgs // LookContainerLogs
	}
	return lookLines(look[agentproto.LookLogs](ctx, f, id, "look.logs", q))
}

func lookLines(l agentproto.LookLogs, err error) (agentproto.LookLogs, error) {
	if l.Lines == nil {
		l.Lines = []agentproto.LookLine{}
	}
	return l, err
}

// LookContainerLogs searches the log of a container ("<machine>:<name>").
func (f *Fleet) LookContainerLogs(ctx context.Context, ref string, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	t, err := f.resolve(ref)
	if err != nil {
		return agentproto.LookLogs{}, err
	}
	q.Source, q.Container, q.Unit = "container", t.name, ""
	host, err := f.lookHost(t)
	if err != nil {
		return agentproto.LookLogs{}, err
	}
	if host {
		if q.Lines == 0 {
			q.Lines = 200
		}
		if q.Lines < 1 || q.Lines > agentproto.MaxLookLines || q.Since < 0 || q.Until < 0 || q.Until > 0 && q.Until < q.Since || len([]rune(q.Text)) > agentproto.MaxLookText || q.Boot != "" || q.Priority != "" {
			return agentproto.LookLogs{}, ErrLookArgs
		}
		ctx, cancel := context.WithTimeout(ctx, lookWait)
		defer cancel()
		if f.hostSearches.Add(1) > maxHostSearches {
			f.hostSearches.Add(-1)
			return agentproto.LookLogs{}, &LookError{"busy: two logs are already being searched on this machine"}
		}
		defer f.hostSearches.Add(-1)
		return f.Host.Search(ctx, q)
	}
	return lookLines(look[agentproto.LookLogs](ctx, f, t.mid, "look.logs", q))
}

// LookProcesses returns the processes using most CPU and memory.
func (f *Fleet) LookProcesses(ctx context.Context, id int64) (agentproto.LookProcesses, error) {
	out, err := look[agentproto.LookProcesses](ctx, f, id, "look.processes", nil)
	name := f.containerNames(id)
	for _, l := range []*[]agentproto.LookProcess{&out.ByCPU, &out.ByMemory, &out.Blocked} {
		if *l == nil {
			*l = []agentproto.LookProcess{}
		}
		for i := range *l {
			(*l)[i].Container = name((*l)[i].Container)
		}
	}
	return out, err
}

// LookDisk returns every mount with its space and inodes, and those that are down.
func (f *Fleet) LookDisk(ctx context.Context, id int64) (agentproto.LookDisk, error) {
	out, err := look[agentproto.LookDisk](ctx, f, id, "look.disk", nil)
	if out.Filesystems == nil {
		out.Filesystems = []agentproto.LookFilesystem{}
	}
	return out, err
}

// LookUsage returns what takes the space under a folder.
func (f *Fleet) LookUsage(ctx context.Context, id int64, path string) (agentproto.LookUsage, error) {
	out, err := look[agentproto.LookUsage](ctx, f, id, "look.usage", agentproto.LookUsageArgs{Path: path})
	if out.Folders == nil {
		out.Folders = []agentproto.LookSize{}
	}
	if out.Files == nil {
		out.Files = []agentproto.LookSize{}
	}
	if out.Deleted == nil {
		out.Deleted = []agentproto.LookDeleted{}
	}
	name := f.containerNames(id)
	for i := range out.Deleted {
		out.Deleted[i].Container = name(out.Deleted[i].Container)
	}
	return out, err
}

// LookUnits lists systemd's units, also those the agent does not watch.
func (f *Fleet) LookUnits(ctx context.Context, id int64, q agentproto.LookUnitsArgs) (agentproto.LookUnits, error) {
	out, err := look[agentproto.LookUnits](ctx, f, id, "look.units", q)
	if out.Units == nil {
		out.Units = []agentproto.LookUnitRow{}
	}
	return out, err
}

// LookUnit returns one unit: its state, dependencies and files.
func (f *Fleet) LookUnit(ctx context.Context, id int64, unit string) (agentproto.LookUnit, error) {
	out, err := look[agentproto.LookUnit](ctx, f, id, "look.unit", agentproto.LookUnitArgs{Unit: unit})
	if out.Properties == nil {
		out.Properties = map[string]string{}
	}
	if out.Links == nil {
		out.Links = []agentproto.LookUnitLink{}
	}
	if out.Files == nil {
		out.Files = []agentproto.LookFile{}
	}
	return out, err
}

// LookPorts returns the listening ports and whose they are. A port Docker
// publishes belongs to its container, not to docker-proxy, and exists even
// when Docker publishes it with the firewall alone and nothing listens.
func (f *Fleet) LookPorts(ctx context.Context, id int64) (agentproto.LookPorts, error) {
	out, err := look[agentproto.LookPorts](ctx, f, id, "look.ports", nil)
	if err != nil {
		return out, err
	}
	if out.Ports == nil {
		out.Ports = []agentproto.LookPort{}
	}
	published := map[string]string{} // "8080/tcp" → container
	f.mu.Lock()
	if m := f.ms[id]; m != nil {
		for _, c := range m.containers {
			for _, p := range c.Ports {
				published[p] = c.Name
			}
		}
	}
	f.mu.Unlock()
	name := f.containerNames(id)
	seen := map[string]bool{}
	for i := range out.Ports {
		p := &out.Ports[i]
		key := fmt.Sprintf("%d/%s", p.Port, p.Proto)
		p.Container = name(p.Container)
		if c := published[key]; c != "" && (p.Process == "docker-proxy" || p.PID == 0) {
			p.Container = c
			seen[key] = true
		}
	}
	for key, c := range published {
		port, proto, _ := strings.Cut(key, "/")
		if n, err := strconv.Atoi(port); err == nil && !seen[key] {
			out.Ports = append(out.Ports, agentproto.LookPort{Proto: proto, Port: n, Container: c})
		}
	}
	slices.SortStableFunc(out.Ports, func(a, b agentproto.LookPort) int { return a.Port - b.Port })
	return out, nil
}

// LookContainer returns a container's configuration, last health checks and events.
func (f *Fleet) LookContainer(ctx context.Context, ref string) (agentproto.LookContainer, error) {
	t, err := f.resolve(ref)
	if err != nil {
		return agentproto.LookContainer{}, err
	}
	host, err := f.lookHost(t)
	if err != nil {
		return agentproto.LookContainer{}, err
	}
	var out agentproto.LookContainer
	if host {
		ctx, cancel := context.WithTimeout(ctx, lookWait)
		defer cancel()
		d, err := f.Host.Detail(ctx, t.name)
		if err != nil {
			return out, err
		}
		out = *d
	} else if out, err = look[agentproto.LookContainer](ctx, f, t.mid, "look.container", agentproto.LookContainerArgs{Container: t.name}); err != nil {
		return out, err
	}
	if out.EnvNames == nil {
		out.EnvNames = []string{}
	}
	if out.EnvHints == nil {
		out.EnvHints = []agentproto.EnvHint{}
	}
	if out.Mounts == nil {
		out.Mounts = []agentproto.LookMount{}
	}
	if out.Events == nil {
		out.Events = []agentproto.LookEvent{}
	}
	return out, nil
}

// lookFilesArgs: the agent of the hub's own host does not read Docker, so the
// hub tells it what the container declares. The agent takes that word only
// inside its compose.roots.
func (f *Fleet) lookFilesArgs(ctx context.Context, ref string) (int64, agentproto.LookFilesArgs, error) {
	t, err := f.resolve(ref)
	if err != nil {
		return 0, agentproto.LookFilesArgs{}, err
	}
	q := agentproto.LookFilesArgs{Container: t.name}
	host, err := f.lookHost(t)
	if host && err == nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		q.Compose, q.Mounts, err = f.Host.Declared(ctx, t.name)
	}
	return t.mid, q, err
}

// LookFiles lists the configuration files a container's app declares.
func (f *Fleet) LookFiles(ctx context.Context, ref string) (agentproto.LookFiles, error) {
	id, q, err := f.lookFilesArgs(ctx, ref)
	if err != nil {
		return agentproto.LookFiles{}, err
	}
	out, err := look[agentproto.LookFiles](ctx, f, id, "look.files", q)
	if out.Files == nil {
		out.Files = []agentproto.LookFile{}
	}
	if out.Skipped == nil {
		out.Skipped = []string{}
	}
	return out, err
}

// LookFile reads one of them, with its secrets hidden.
func (f *Fleet) LookFile(ctx context.Context, ref, path string) (agentproto.LookFile, error) {
	id, q, err := f.lookFilesArgs(ctx, ref)
	if err != nil {
		return agentproto.LookFile{}, err
	}
	q.Path = path
	return look[agentproto.LookFile](ctx, f, id, "look.file", q)
}

// CheckOnce is a network check made once from a machine, without a monitor.
type CheckOnce struct {
	Type          string `json:"type"` // http | tcp | ping | dns
	Target        string `json:"target"`
	Timeout       int    `json:"timeout,omitempty"` // seconds, 10 by default and 20 at most
	IgnoreTLS     bool   `json:"ignoreTls,omitempty"`
	DNSServer     string `json:"dnsServer,omitempty"`
	DNSRecordType string `json:"dnsRecordType,omitempty"`
}

// CheckOnceResult is what it found. The response itself never comes.
type CheckOnceResult struct {
	Outcome       string     `json:"outcome"` // ok | degraded | fail | inconclusive
	LatencyMs     *float64   `json:"latencyMs"`
	Message       string     `json:"message"`
	CertExpiresAt *time.Time `json:"certExpiresAt,omitempty"`
}

// CheckFrom makes one check from a machine whose agent.yml allows checks. A
// web address is only asked for: no body, no headers, no password, no
// parameters, which is what makes an address do something, and no redirects,
// which would take it to an address nobody gave.
func (f *Fleet) CheckFrom(ctx context.Context, id int64, q CheckOnce) (CheckOnceResult, error) {
	if !f.CanCheckFrom(id) {
		return CheckOnceResult{}, ErrNotFound
	}
	cfg := uptime.Config{Name: "check", Type: q.Type, Target: q.Target, CheckFrom: id, Timeout: q.Timeout, IgnoreTLS: q.IgnoreTLS, DNSServer: q.DNSServer, DNSRecordType: q.DNSRecordType}
	cfg.ApplyDefaults()
	if !uptime.CheckableFrom(cfg.Type) || cfg.Validate() != nil || cfg.Timeout > 20 || len(cfg.Target) > 2048 {
		return CheckOnceResult{}, ErrLookArgs
	}
	if cfg.Type == "http" {
		if u, err := url.Parse(cfg.Target); err != nil || u.User != nil || u.RawQuery != "" {
			return CheckOnceResult{}, ErrLookArgs
		}
		// An agent from before the look.* commands follows redirects whatever it is told.
		f.mu.Lock()
		m := f.ms[id]
		old := m != nil && m.look() == checksOld
		f.mu.Unlock()
		if old {
			return CheckOnceResult{}, ErrLookOld
		}
		cfg.NoRedirects = true
	}
	o := f.probeFrom(ctx, cfg, func(context.Context, uptime.Config) uptime.Observation {
		ms := 12.0 // the demo's machines reach everything
		return uptime.Observation{Outcome: uptime.Outcome(netcheck.OK), LatencyMs: &ms}
	})
	return CheckOnceResult{Outcome: string(o.Outcome), LatencyMs: o.LatencyMs, Message: o.Message, CertExpiresAt: o.CertExpiresAt}, nil
}
