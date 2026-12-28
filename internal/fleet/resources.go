package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

var (
	ErrNotFound       = errors.New("not_found")
	ErrMachineChanged = errors.New("machine_changed")
	ErrNotRestartable = errors.New("not_restartable")
	ErrBadAction      = errors.New("bad_action")
	ErrNotConnected   = errors.New("not_connected")
	errUnitNotWatched = errors.New("unit_not_watched")
)

// --- host Docker adapter ---

type hostDocker struct {
	col       *containers.Collector
	read, ops *dockerapi.Client
}

// NewHostDocker reads through the read-only socket proxy and acts through
// socket-proxy-ops (start, stop, restart only).
func NewHostDocker(read, ops *dockerapi.Client) HostDocker {
	return &hostDocker{col: &containers.Collector{Client: read}, read: read, ops: ops}
}

func (h *hostDocker) Snapshot(ctx context.Context) ([]agentproto.Container, error) {
	return h.col.Snapshot(ctx)
}
func (h *hostDocker) Action(ctx context.Context, id, action string) error {
	if h.ops == nil {
		return errors.New("This host has no actions proxy (FARRANEST_DOCKER_OPS_HOST is empty or read-only mode)")
	}
	return h.ops.Action(ctx, id, action)
}
func (h *hostDocker) Logs(ctx context.Context, id string, n int) ([]agentproto.LogLine, error) {
	var out []agentproto.LogLine
	err := h.read.Tail(ctx, id, n, func(t time.Time, stream, line string) {
		out = append(out, agentproto.LogLine{T: t.UnixMilli(), Stream: stream, Line: line})
	})
	return out, err
}
func (h *hostDocker) Follow(ctx context.Context, id string, tail int, since int64, fn func(agentproto.LogLine)) error {
	return h.read.Follow(ctx, id, tail, since, func(t time.Time, stream, line string) {
		fn(agentproto.LogLine{T: t.UnixMilli(), Stream: stream, Line: line})
	})
}

func (h *hostDocker) Search(ctx context.Context, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	return containers.Search(ctx, h.read, q)
}
func (h *hostDocker) Detail(ctx context.Context, name string) (*agentproto.LookContainer, error) {
	return containers.Detail(ctx, h.read, name)
}
func (h *hostDocker) Declared(ctx context.Context, name string) (compose, mounts []string, err error) {
	d, err := containers.Declared(ctx, h.read, name)
	if err != nil {
		return nil, nil, err
	}
	return d.Compose, d.Mounts, nil
}

// --- snapshots ---

// hostLoop reads the hub's own Docker every 30 s into the local machine.
func (f *Fleet) hostLoop(ctx context.Context) {
	f.ensureLocal(ctx)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		list, err := f.Host.Snapshot(c)
		cancel()
		if err != nil {
			f.Log.Debug("host docker", "err", err)
		} else if id := f.LocalID(); id != 0 {
			f.mu.Lock()
			if m := f.ms[id]; m != nil && m.peer == nil && m.version == "" {
				// No agent has ever reported: Docker answering is what tells us the host is there.
				m.lastSeen = f.clock()
			}
			f.mu.Unlock()
			f.SetContainers(ctx, id, list)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ensureLocal creates the record of the hub's own host so it is visible (with
// its containers) before its agent connects; the agent attaches to it later.
func (f *Fleet) ensureLocal(ctx context.Context) {
	if f.LocalID() != 0 {
		return
	}
	host := os.Getenv("FARRANEST_HOSTNAME")
	if host == "" {
		host, _ = os.Hostname()
	}
	if host == "" {
		host = "this host"
	}
	m := &mstate{name: host, hostname: host, os: "linux", chassis: "server", power: "always", local: true, approval: "approved"}
	if err := f.create(ctx, m); err != nil {
		f.Log.Warn("local machine", "err", err)
		return
	}
	f.mu.Lock()
	f.ms[m.id] = m
	f.mu.Unlock()
	f.ensureMonitor(ctx, m.id)
	f.Hub.Publish("machine", map[string]any{"id": m.id})
}

// SetContainers stores a container snapshot and incorporates new containers.
func (f *Fleet) SetContainers(ctx context.Context, id int64, list []agentproto.Container) {
	list = capped(list, maxReported)
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return
	}
	m.containers, m.containersAt = nonNil(list), f.clock()
	f.saveLocked(ctx, m)
	approved, name, local := m.approval == "approved", m.name, m.local
	f.mu.Unlock()
	f.Hub.Publish("container", map[string]any{"machineId": id})
	if approved {
		f.incorporate(ctx, id, name, local, list)
	}
}

func (f *Fleet) SetUnits(ctx context.Context, id int64, list []agentproto.Unit) {
	list = capped(list, maxReported)
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return
	}
	m.units = nonNilU(list)
	f.saveLocked(ctx, m)
	approved := m.approval == "approved"
	f.mu.Unlock()
	f.Hub.Publish("unit", map[string]any{"machineId": id})
	if approved && len(list) > 0 { // none: no systemd or nothing watched
		f.ensureUnitsMonitor(ctx, id)
	}
}

func containerRef(machine int64, name string) string { return fmt.Sprintf("%d:%s", machine, name) }

// containerMonitor finds the docker monitor watching a container of a machine
// (on the hub's own host, monitors created by discovery carry no machine).
func (f *Fleet) containerMonitor(views []uptime.View, machine int64, local bool, name string) (uptime.View, bool) {
	for _, v := range views {
		if v.Type == "docker" && v.Target == name && (v.MachineID == machine || (local && v.MachineID == 0)) {
			return v, true
		}
	}
	return uptime.View{}, false
}

// composeRecreatingRe: the name `docker compose up` gives the old container
// for a moment while it recreates a service.
var composeRecreatingRe = regexp.MustCompile(`^[0-9a-f]{12}_.`)

func composeRecreating(c agentproto.Container) bool {
	return c.ComposeProject != nil && composeRecreatingRe.MatchString(c.Name)
}

type forgetItem struct {
	Ref       string `json:"ref"`
	MonitorID int64  `json:"monitorId"`
}

// incorporate gives every new container a monitor (the principle "Farranest
// sets itself up") and records one grouped review item per snapshot. A
// container that is already stopped when first seen is most likely a one-shot
// job: its monitor starts paused, and the summary says so.
func (f *Fleet) incorporate(ctx context.Context, id int64, machine string, local bool, list []agentproto.Container) {
	views := f.Engine.Views()
	create := f.monitorCreator(ctx, id, views)
	var items []forgetItem
	var names, paused []string
	var parent int64
	for _, c := range list {
		if c.Name == "" || composeRecreating(c) {
			continue
		}
		if _, ok := f.containerMonitor(views, id, local, c.Name); ok {
			continue
		}
		ref := containerRef(id, c.Name)
		if review.Ignored(ctx, f.DB, "container", ref) {
			continue
		}
		if parent == 0 {
			if parent = f.ensureMonitor(ctx, id); parent == 0 {
				return
			}
		}
		v, err := create(uptime.Config{Name: c.Name, Type: "docker", Target: c.Name, MachineID: id,
			Interval: 60, Timeout: 10, Retries: 3, RetryInterval: 15, Notify: true, ParentIDs: []int64{parent}})
		if errors.Is(err, errMonitorCap) {
			break
		}
		if err != nil {
			f.Log.Warn("container monitor", "container", c.Name, "err", err)
			continue
		}
		if c.State != "running" {
			f.Engine.SetPaused(ctx, v.ID, true)
			paused = append(paused, c.Name)
		}
		items = append(items, forgetItem{Ref: ref, MonitorID: v.ID})
		names = append(names, c.Name)
		views = append(views, v)
	}
	if len(items) == 0 {
		return
	}
	title := fmt.Sprintf("Container “%s” watched", names[0])
	var rid any = items[0].Ref
	if len(items) > 1 {
		title = fmt.Sprintf("%d containers watched on %s", len(items), machine)
		rid = id
	}
	shown := names
	if len(shown) > 6 {
		shown = append(append([]string{}, shown[:6]...), "…")
	}
	summary := fmt.Sprintf("Alerts if one stops, restarts in a loop or runs out of memory: %s.", strings.Join(shown, ", "))
	if len(paused) > 0 {
		summary = fmt.Sprintf("Alerts if one stops, restarts in a loop or runs out of memory: %s. These were already stopped when found, so their monitors start paused: %s.", strings.Join(shown, ", "), strings.Join(paused, ", "))
	}
	f.Review.Added(ctx, "container", rid, title, summary, review.NewAction("container.forget", map[string]any{"items": items}))
	f.Audit.Record(ctx, "system", "container.incorporate", fmt.Sprintf("machine:%d", id), title, nil)
}

// ForgetContainers undoes an incorporation and remembers it.
func (f *Fleet) ForgetContainers(ctx context.Context, data json.RawMessage) error {
	var d struct {
		Items []forgetItem `json:"items"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	for _, it := range d.Items {
		review.Ignore(ctx, f.DB, "container", it.Ref)
		if it.MonitorID != 0 {
			f.Engine.Delete(ctx, it.MonitorID)
		}
	}
	f.Hub.Publish("container", map[string]any{})
	return nil
}

// --- container views ---

// ContainerView is the API shape (app/src/api/types.ts, Container).
type ContainerView struct {
	ID             string   `json:"id"`
	MachineID      int64    `json:"machineId"`
	Name           string   `json:"name"`
	Image          string   `json:"image"`
	State          string   `json:"state"`
	Health         *string  `json:"health"`
	RestartCount   int      `json:"restartCount"`
	ExitCode       int      `json:"exitCode"` // last exit code (one-shot jobs: 0 means it finished well)
	StartedAt      *string  `json:"startedAt"`
	Ports          []string `json:"ports"`
	ComposeProject *string  `json:"composeProject"`
	ComposeService *string  `json:"composeService"`
	ServiceID      *int64   `json:"serviceId"`
	MonitorID      *int64   `json:"monitorId"`
	CPUPct         *float64 `json:"cpuPct"`
	MemBytes       *uint64  `json:"memBytes"`
	MemLimitBytes  *uint64  `json:"memLimitBytes"`
	NetRxBps       *float64 `json:"netRxBps"`
	NetTxBps       *float64 `json:"netTxBps"`
	// Phase 7 (homelab map).
	Networks     []agentproto.ContainerNet `json:"networks"`
	NetworkMode  string                    `json:"networkMode,omitempty"`
	ExposedPorts []string                  `json:"exposedPorts,omitempty"`
	// Self: part of Farranest (farranest.self label).
	Self bool `json:"self,omitempty"`
	// For the update checks (phase 5) and the map (phase 7); not part of the API shape.
	Local        bool                 `json:"-"`
	Labels       map[string]string    `json:"-"`
	ImageDigests []string             `json:"-"`
	EnvHints     []agentproto.EnvHint `json:"-"`
	Created      string               `json:"-"`
	ExtraHosts   []string             `json:"-"`
}

func (f *Fleet) containerView(views []uptime.View, mid int64, local bool, c agentproto.Container) ContainerView {
	v := ContainerView{ID: containerRef(mid, c.Name), MachineID: mid, Name: c.Name, Image: c.Image, State: c.State, Health: c.Health,
		RestartCount: c.RestartCount, ExitCode: c.ExitCode, StartedAt: c.StartedAt, Ports: c.Ports, ComposeProject: c.ComposeProject, ComposeService: c.ComposeService,
		CPUPct: c.CPUPct, MemBytes: c.MemBytes, MemLimitBytes: c.MemLimitBytes, NetRxBps: c.NetRxBps, NetTxBps: c.NetTxBps,
		Local: local, Labels: c.Labels, ImageDigests: c.ImageDigests,
		Networks: c.Networks, NetworkMode: c.NetworkMode, ExposedPorts: c.ExposedPorts, EnvHints: c.EnvHints, Created: c.Created, ExtraHosts: c.ExtraHosts,
		Self: c.Labels["farranest.self"] == "true"}
	if v.Ports == nil {
		v.Ports = []string{}
	}
	if v.Networks == nil {
		v.Networks = []agentproto.ContainerNet{}
	}
	if mv, ok := f.containerMonitor(views, mid, local, c.Name); ok {
		id := mv.ID
		v.MonitorID = &id
		v.ServiceID = mv.ServiceID
	}
	return v
}

// Containers lists containers of one machine (0: all approved machines).
func (f *Fleet) Containers(machine int64) []ContainerView {
	views := f.Engine.Views()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []ContainerView{}
	for id, m := range f.ms {
		if (machine != 0 && id != machine) || m.approval != "approved" {
			continue
		}
		for _, c := range m.containers {
			out = append(out, f.containerView(views, id, m.local, c))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MachineID != out[j].MachineID {
			return out[i].MachineID < out[j].MachineID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ContainersAt is when the machine's containers were last reported since the
// hub started; zero while Containers still gives the ones saved before.
func (f *Fleet) ContainersAt(machine int64) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.ms[machine]; m != nil {
		return m.containersAt
	}
	return time.Time{}
}

// ParseContainerID accepts "<machineId>:<name>" or a bare name (the hub's own host).
func (f *Fleet) ParseContainerID(id string) (int64, string) {
	return handsoff.ParseContainer(id, f.LocalID())
}

type target struct {
	mid   int64
	name  string
	local bool
	peer  Peer
	found bool
}

func (f *Fleet) resolve(id string) (target, error) {
	mid, name := f.ParseContainerID(id)
	if !validContainer(name) {
		return target{}, ErrNotFound
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[mid]
	if m == nil {
		if mid == 0 && f.Host != nil {
			return target{name: name, local: true}, nil
		}
		return target{}, ErrNotFound
	}
	t := target{mid: mid, name: name, local: m.local, peer: m.peer}
	for _, c := range m.containers {
		if c.Name == name {
			t.found = true
		}
	}
	return t, nil
}

func validContainer(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || (i > 0 && (r == '_' || r == '.' || r == '-'))
		if !ok {
			return false
		}
	}
	return true
}

func (f *Fleet) Container(id string) (ContainerView, error) {
	t, err := f.resolve(id)
	if err != nil {
		return ContainerView{}, err
	}
	views := f.Engine.Views()
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.ms[t.mid]; m != nil {
		for _, c := range m.containers {
			if c.Name == t.name {
				return f.containerView(views, t.mid, m.local, c), nil
			}
		}
	}
	return ContainerView{}, ErrNotFound
}

// useHost: the hub reads and acts on its own host's Docker directly.
func (f *Fleet) useHost(t target) bool { return t.local && f.Host != nil }

// ContainerLogs returns the last n lines.
func (f *Fleet) ContainerLogs(ctx context.Context, id string, n int) ([]agentproto.LogLine, error) {
	t, err := f.resolve(id)
	if err != nil {
		return nil, err
	}
	if f.useHost(t) {
		return f.Host.Logs(ctx, t.name, n)
	}
	if t.peer == nil {
		return nil, ErrNotConnected
	}
	raw, err := t.peer.Call(ctx, "containers.logs", agentproto.ContainerArgs{Container: t.name, Lines: n})
	if err != nil {
		return nil, err
	}
	var lines []string
	if err := json.Unmarshal(raw, &lines); err != nil {
		return nil, err
	}
	out := make([]agentproto.LogLine, len(lines))
	for i, l := range lines {
		out[i] = agentproto.LogLine{Line: l}
	}
	return out, nil
}

// FollowContainer streams new lines (after tail) until ctx ends.
func (f *Fleet) FollowContainer(ctx context.Context, id string, tail int, fn func(agentproto.LogLine)) error {
	t, err := f.resolve(id)
	if err != nil {
		return err
	}
	if f.useHost(t) {
		return f.Host.Follow(ctx, t.name, tail, 0, fn)
	}
	if t.peer == nil {
		return ErrNotConnected
	}
	return t.peer.Stream(ctx, "containers.logs", agentproto.ContainerArgs{Container: t.name, Lines: tail, Follow: true}, fn)
}

// ActionResult is what POST /containers/{id}/{action} answers.
type ActionResult struct {
	Container ContainerView `json:"container"`
	Verified  bool          `json:"verified"`
	Message   string        `json:"message"`
}

// linkedMonitors are the container's monitor and those that depend on it.
func (f *Fleet) linkedMonitors(t target) []int64 {
	views := f.Engine.Views()
	mv, ok := f.containerMonitor(views, t.mid, t.local, t.name)
	if !ok {
		return nil
	}
	ids := []int64{mv.ID}
	for _, v := range views {
		for _, p := range v.ParentIDs {
			if p == mv.ID {
				ids = append(ids, v.ID)
			}
		}
	}
	return ids
}

// ForgetRestarts has the crash loop checks count again from here: Farranest has
// just started this container.
func (f *Fleet) ForgetRestarts(id string) {
	t, err := f.resolve(id)
	if err != nil {
		return
	}
	mv, ok := f.containerMonitor(f.Engine.Views(), t.mid, t.local, t.name)
	if !ok {
		return
	}
	f.restarts.Forget(mv.ID)
	if f.Restarts != nil {
		f.Restarts.Forget(mv.ID)
	}
}

// ContainerAction starts, stops or restarts a container, inside a short
// maintenance window for its monitors, and checks the result afterwards.
// Stopping opens a long window (until it is started again) so a deliberate
// stop does not alert.
func (f *Fleet) ContainerAction(ctx context.Context, id, action, actor string) (ActionResult, error) {
	if action != "start" && action != "stop" && action != "restart" {
		return ActionResult{}, ErrBadAction
	}
	t, err := f.resolve(id)
	if err != nil {
		return ActionResult{}, err
	}
	if !t.found && !(t.mid == 0 && f.Host != nil) {
		return ActionResult{}, ErrNotFound
	}
	if !f.useHost(t) && t.peer == nil {
		return ActionResult{}, ErrNotConnected
	}
	now := f.clock()
	mons := f.linkedMonitors(t)
	if action != "stop" {
		f.closeStoppedWindows(ctx, t.name, mons)
	}
	var window int64
	if len(mons) > 0 {
		w := uptime.Window{Name: windowName(action, t.name),
			MonitorIDs: mons, StartsAt: now, EndsAt: now.Add(3 * time.Minute), Reason: fmt.Sprintf("Action by %s", actor), CreatedBy: actor, Quiet: true}
		if action == "stop" {
			w.EndsAt = now.Add(7 * 24 * time.Hour)
		}
		window, _ = f.Engine.OpenWindow(ctx, w)
	}
	if f.useHost(t) {
		err = f.Host.Action(ctx, t.name, action)
	} else {
		_, err = t.peer.Call(ctx, "containers."+action, agentproto.ContainerArgs{Container: t.name})
	}
	if err != nil {
		if window != 0 {
			f.Engine.CloseWindow(ctx, window)
		}
		f.Audit.Record(ctx, actor, "container."+action, "container:"+containerRef(t.mid, t.name), failedAction(action, t.name, err), nil)
		return ActionResult{}, err
	}
	if action != "stop" {
		f.ForgetRestarts(containerRef(t.mid, t.name))
	}
	res := f.verify(ctx, t, action)
	if window != 0 && action != "stop" {
		f.Engine.CloseWindow(ctx, window)
	}
	summary := doneAction(action, t.name, res.Message)
	f.Audit.Record(ctx, actor, "container."+action, "container:"+containerRef(t.mid, t.name), summary, nil)
	f.Hub.Publish("container", map[string]any{"id": containerRef(t.mid, t.name)})
	return res, nil
}

func windowName(action, name string) string {
	switch action {
	case "start":
		return fmt.Sprintf("%s: start", name)
	case "restart":
		return fmt.Sprintf("%s: restart", name)
	}
	return fmt.Sprintf("%s: stopped by hand", name)
}

func failedAction(action, name string, err error) string {
	switch action {
	case "start":
		return fmt.Sprintf("Failed to start “%s”: %v", name, err)
	case "stop":
		return fmt.Sprintf("Failed to stop “%s”: %v", name, err)
	}
	return fmt.Sprintf("Failed to restart “%s”: %v", name, err)
}

func doneAction(action, name, result string) string {
	switch action {
	case "start":
		return fmt.Sprintf("Started “%s”: %s", name, result)
	case "stop":
		return fmt.Sprintf("Stopped “%s”: %s", name, result)
	}
	return fmt.Sprintf("Restarted “%s”: %s", name, result)
}

// closeStoppedWindows only closes those of these monitors: another machine may
// have a container with the same name.
func (f *Fleet) closeStoppedWindows(ctx context.Context, name string, mons []int64) {
	ws, err := uptime.ListWindows(ctx, f.DB, f.clock())
	if err != nil {
		return
	}
	for _, w := range ws {
		if w.Name == windowName("stop", name) && slices.ContainsFunc(w.MonitorIDs, func(id int64) bool { return slices.Contains(mons, id) }) {
			f.Engine.CloseWindow(ctx, w.ID)
		}
	}
}

// VerifyTimeout bounds how long an action waits for the container to settle.
var VerifyTimeout = 30 * time.Second

func (f *Fleet) snapshot(ctx context.Context, t target) ([]agentproto.Container, error) {
	if f.useHost(t) {
		return f.Host.Snapshot(ctx)
	}
	raw, err := t.peer.Call(ctx, "containers.stats", nil)
	if err != nil {
		return nil, err
	}
	var list []agentproto.Container
	return list, json.Unmarshal(raw, &list)
}

func (f *Fleet) verify(ctx context.Context, t target, action string) ActionResult {
	deadline := f.clock().Add(VerifyTimeout)
	res := ActionResult{Message: "Could not verify the state"}
	for {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		list, err := f.snapshot(c, t)
		cancel()
		if err == nil {
			if t.mid != 0 {
				f.SetContainers(ctx, t.mid, list)
			}
			for _, ct := range list {
				if ct.Name != t.name {
					continue
				}
				views := f.Engine.Views()
				res.Container = f.containerView(views, t.mid, t.local, ct)
				health := ""
				if ct.Health != nil {
					health = *ct.Health
				}
				switch {
				case action == "stop" && ct.State != "running":
					res.Verified, res.Message = true, "Now stopped"
					return res
				case action != "stop" && ct.State == "running" && health != "starting" && health != "unhealthy":
					res.Verified, res.Message = true, "Now running"
					if health == "healthy" {
						res.Message = "Now running and healthy"
					}
					return res
				case action != "stop" && health == "unhealthy":
					res.Message = "Running, but its healthcheck says it is unhealthy"
				default:
					res.Message = fmt.Sprintf("State: %s", ct.State)
				}
			}
		}
		if !f.clock().Add(2 * time.Second).Before(deadline) {
			return res
		}
		select {
		case <-ctx.Done():
			return res
		case <-time.After(2 * time.Second):
		}
	}
}

// --- units ---

func (f *Fleet) Units(id int64) ([]agentproto.Unit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil {
		return nil, sql.ErrNoRows
	}
	out := make([]agentproto.Unit, len(m.units))
	copy(out, m.units)
	for i := range out {
		if out[i].Ports == nil {
			out[i].Ports = []int{}
		}
	}
	return out, nil
}

func (f *Fleet) unit(id int64, name string) (agentproto.Unit, Peer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil {
		return agentproto.Unit{}, nil, sql.ErrNoRows
	}
	for _, u := range m.units {
		if u.Name == name {
			if m.peer == nil {
				return u, nil, ErrNotConnected
			}
			return u, m.peer, nil
		}
	}
	return agentproto.Unit{}, nil, errUnitNotWatched
}

func (f *Fleet) UnitLogs(ctx context.Context, id int64, name string, n int) ([]agentproto.LogLine, error) {
	_, p, err := f.unit(id, name)
	if err != nil {
		return nil, err
	}
	raw, err := p.Call(ctx, "units.logs", agentproto.UnitArgs{Unit: name, Lines: n})
	if err != nil {
		return nil, err
	}
	var out []agentproto.LogLine
	return out, json.Unmarshal(raw, &out)
}

// UnitRestart asks the agent to restart a unit. The hub refuses units the
// agent did not report as restartable; the agent checks its own list again.
func (f *Fleet) UnitRestart(ctx context.Context, id int64, name, actor string) (agentproto.Unit, error) {
	u, p, err := f.unit(id, name)
	if err != nil {
		return u, err
	}
	if !u.Restartable {
		return u, ErrNotRestartable
	}
	if _, err := p.Call(ctx, "units.restart", agentproto.UnitArgs{Unit: name}); err != nil {
		f.Audit.Record(ctx, actor, "unit.restart", fmt.Sprintf("unit:%d:%s", id, name), fmt.Sprintf("Failed to restart %s: %v", name, err), nil)
		return u, err
	}
	if raw, err := p.Call(ctx, "units.status", nil); err == nil {
		var list []agentproto.Unit
		if json.Unmarshal(raw, &list) == nil {
			f.SetUnits(ctx, id, list)
			for _, x := range list {
				if x.Name == name {
					u = x
				}
			}
		}
	}
	f.Audit.Record(ctx, actor, "unit.restart", fmt.Sprintf("unit:%d:%s", id, name), fmt.Sprintf("Restarted %s", name), nil)
	return u, nil
}
