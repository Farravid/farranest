// Package containers builds the container list Farranest shows (state, health,
// restarts, CPU/RAM/network) from the Docker API. The hub uses it for its own
// host through the read-only socket proxy; farranest-agent uses it on other hosts.
package containers

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
)

type sample struct {
	at       time.Time
	cpu, sys uint64
	rx, tx   uint64
}

// Collector keeps the previous stats sample per container: Docker's one-shot
// stats carry no previous sample, so CPU % and network rates come from the
// difference between two polls.
type Collector struct {
	Client *dockerapi.Client

	mu      sync.Mutex
	prev    map[string]sample
	digests map[string][]string // image id → repo digests (images don't change)
	// The last count read of each container: a poll whose inspect fails keeps
	// it, because a 0 would read as restarts when the next one works.
	restarts map[string]int
	nets     netCache
}

func (c *Collector) Snapshot(ctx context.Context) ([]agentproto.Container, error) {
	list, err := c.Client.ContainersAll(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]agentproto.Container, len(list))
	nets := c.networks(ctx)
	names := map[string]string{}
	for _, dc := range list {
		if len(dc.Names) > 0 {
			names[dc.ID] = strings.TrimPrefix(dc.Names[0], "/")
		}
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, dc := range list {
		out[i] = base(dc)
		wg.Add(1)
		go func(i int, dc dockerapi.Container) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			c.fill(ctx, &out[i], dc, nets, names)
		}(i, dc)
	}
	wg.Wait()
	c.forget(list)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func base(dc dockerapi.Container) agentproto.Container {
	name := dc.ID
	if len(dc.Names) > 0 {
		name = strings.TrimPrefix(dc.Names[0], "/")
	}
	ct := agentproto.Container{ID: short(dc.ID), Name: name, Image: dc.Image, State: dc.State, Ports: []string{}}
	seen := map[string]bool{}
	for _, p := range dc.Ports {
		if p.PublicPort == 0 {
			continue
		}
		s := fmt.Sprintf("%d/%s", p.PublicPort, p.Type)
		if !seen[s] {
			seen[s] = true
			ct.Ports = append(ct.Ports, s)
		}
	}
	sort.Strings(ct.Ports)
	if p := dc.Labels["com.docker.compose.project"]; p != "" {
		ct.ComposeProject = &p
	}
	if s := dc.Labels["com.docker.compose.service"]; s != "" {
		ct.ComposeService = &s
	}
	for k, v := range dc.Labels {
		if strings.HasPrefix(k, "com.docker.compose.") || strings.HasPrefix(k, "farranest.") || strings.HasPrefix(k, "wud.") {
			if ct.Labels == nil {
				ct.Labels = map[string]string{}
			}
			ct.Labels[k] = v
		}
	}
	return ct
}

func (c *Collector) fill(ctx context.Context, ct *agentproto.Container, dc dockerapi.Container, nets map[string]dockerapi.Network, names map[string]string) {
	ictx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if in, err := c.Client.Inspect(ictx, dc.ID); err == nil {
		ApplyInspect(ct, in)
		ApplyFacts(ct, in, nets, names)
		c.mu.Lock()
		if c.restarts == nil {
			c.restarts = map[string]int{}
		}
		c.restarts[ct.ID] = ct.RestartCount
		c.mu.Unlock()
	} else {
		c.mu.Lock()
		ct.RestartCount = c.restarts[ct.ID]
		c.mu.Unlock()
	}
	ct.ImageDigests = c.imageDigests(ictx, dc.ImageID)
	if ct.State != "running" {
		return
	}
	st, err := c.Client.Stats(ictx, dc.ID)
	if err != nil {
		return
	}
	now := time.Now()
	mem := st.MemoryStats.Usage
	// Like `docker stats`: page cache is not memory the container needs.
	if v, ok := st.MemoryStats.Stats["inactive_file"]; ok && v < mem {
		mem -= v
	} else if v, ok := st.MemoryStats.Stats["total_inactive_file"]; ok && v < mem {
		mem -= v
	}
	ct.MemBytes = &mem
	if st.MemoryStats.Limit > 0 {
		l := st.MemoryStats.Limit
		ct.MemLimitBytes = &l
	}
	var rx, tx uint64
	for _, n := range st.Networks {
		rx += n.RxBytes
		tx += n.TxBytes
	}
	cur := sample{at: now, cpu: st.CPUStats.CPUUsage.TotalUsage, sys: st.CPUStats.SystemUsage, rx: rx, tx: tx}
	c.mu.Lock()
	if c.prev == nil {
		c.prev = map[string]sample{}
	}
	p, ok := c.prev[ct.ID]
	c.prev[ct.ID] = cur
	c.mu.Unlock()
	if !ok {
		return
	}
	if dsys := float64(cur.sys) - float64(p.sys); dsys > 0 && cur.cpu >= p.cpu {
		cpus := float64(st.CPUStats.OnlineCPUs)
		if cpus == 0 {
			cpus = 1
		}
		v := (float64(cur.cpu-p.cpu) / dsys) * cpus * 100
		ct.CPUPct = &v
	}
	if dt := cur.at.Sub(p.at).Seconds(); dt > 0 && cur.rx >= p.rx && cur.tx >= p.tx {
		r, t := float64(cur.rx-p.rx)/dt, float64(cur.tx-p.tx)/dt
		ct.NetRxBps, ct.NetTxBps = &r, &t
	}
}

func (c *Collector) imageDigests(ctx context.Context, imageID string) []string {
	if imageID == "" {
		return nil
	}
	c.mu.Lock()
	d, ok := c.digests[imageID]
	c.mu.Unlock()
	if ok {
		return d
	}
	d, err := c.Client.ImageDigests(ctx, imageID)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	if c.digests == nil || len(c.digests) > 500 {
		c.digests = map[string][]string{}
	}
	c.digests[imageID] = d
	c.mu.Unlock()
	return d
}

func (c *Collector) forget(list []dockerapi.Container) {
	keep := map[string]bool{}
	for _, dc := range list {
		keep[short(dc.ID)] = true
	}
	c.mu.Lock()
	for id := range c.prev {
		if !keep[id] {
			delete(c.prev, id)
		}
	}
	for id := range c.restarts {
		if !keep[id] {
			delete(c.restarts, id)
		}
	}
	c.mu.Unlock()
}

// ApplyInspect copies the parts of `docker inspect` the list shows.
func ApplyInspect(ct *agentproto.Container, in *dockerapi.Inspect) {
	if strings.HasPrefix(ct.Image, "sha256:") && in.Config.Image != "" {
		// `docker ps` gives the id once the tag points to another image.
		ct.Image = in.Config.Image
	}
	ct.RestartCount = in.RestartCount
	ct.OOMKilled = in.State.OOMKilled
	ct.ExitCode = in.State.ExitCode
	if in.State.Status != "" {
		ct.State = in.State.Status
	}
	if in.State.Health != nil && in.State.Health.Status != "" {
		h := in.State.Health.Status
		ct.Health = &h
	}
	if t, err := time.Parse(time.RFC3339Nano, in.State.StartedAt); err == nil && t.Year() > 1 {
		s := t.UTC().Format(time.RFC3339)
		ct.StartedAt = &s
	}
}

// AsInspect rebuilds the slice of `docker inspect` the container monitor needs
// from a reported container (remote agents send snapshots, not inspect).
func AsInspect(ct agentproto.Container) *dockerapi.Inspect {
	in := &dockerapi.Inspect{Name: "/" + ct.Name, RestartCount: ct.RestartCount}
	in.State.Status = ct.State
	in.State.Running = ct.State == "running"
	in.State.Restarting = ct.State == "restarting"
	in.State.Dead = ct.State == "dead"
	in.State.OOMKilled = ct.OOMKilled
	in.State.ExitCode = ct.ExitCode
	if ct.Health != nil {
		in.State.Health = &struct {
			Status string `json:"Status"`
		}{Status: *ct.Health}
	}
	return in
}
