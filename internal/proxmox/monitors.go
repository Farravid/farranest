package proxmox

import (
	"context"
	"fmt"
	"slices"

	"github.com/farravid/farranest/internal/uptime"
)

func monitorName(ref string, inv Inventory) string {
	if ref == refAPI {
		return "Proxmox VE API"
	}
	for _, n := range inv.Nodes {
		if ref == "node/"+n.Name {
			return "Proxmox node " + n.Name
		}
	}
	for _, g := range inv.Guests {
		if g.Ref == ref {
			if g.Kind == "lxc" {
				return fmt.Sprintf("%s (CT %d)", g.Name, g.VMID)
			}
			return fmt.Sprintf("%s (VM %d)", g.Name, g.VMID)
		}
	}
	return ref
}

// ensureMonitors gives the API, each node and each guest a system monitor:
// guest under its node, node under the API, so a dead host sends one notice.
// A machine with an agent inside a guest goes under the guest's monitor: a
// stopped VM is the cause, and a VM stopped on purpose makes it off.
func (s *Service) ensureMonitors(ctx context.Context) {
	if s.Engine == nil {
		return
	}
	inv := s.Inventory()
	objs := s.objects(ctx)
	views := map[int64]uptime.View{}
	pve := map[int64]bool{}
	for _, v := range s.Engine.Views() {
		views[v.ID] = v
		if v.Type == "pve" {
			pve[v.ID] = true
		}
	}
	now := s.now().UnixMilli()
	// ensure returns the monitor of ref, creating it (and its row) if needed;
	// 0 when a person deleted it.
	ensure := func(ref, power string, parents []int64) int64 {
		o, ok := objs[ref]
		if !ok {
			s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO proxmox_objects(ref,power,first_seen) VALUES(?,?,?)`, ref, power, now)
			o = object{power: power, watch: true}
			objs[ref] = o
		}
		if !o.watch {
			return 0
		}
		name := monitorName(ref, inv)
		if o.monitorID != 0 {
			v, ok := views[o.monitorID]
			if !ok { // a person deleted it: do not bring it back
				s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET watch=0, monitor_id=NULL WHERE ref=?`, ref)
				return 0
			}
			if v.Name != name || !slices.Equal(v.ParentIDs, parents) {
				cfg := v.Config
				cfg.Name, cfg.ParentIDs = name, parents
				if _, err := s.Engine.Update(ctx, cfg); err != nil {
					s.Log.Warn("proxmox monitor", "ref", ref, "err", err)
				}
			}
			return o.monitorID
		}
		cfg := uptime.Config{Name: name, Type: "pve", Target: ref, Interval: 30, Retries: 2, RetryInterval: 30, Notify: true, System: true, ParentIDs: parents}
		if ref == refAPI {
			cfg.Retries = 3
		}
		v, err := s.Engine.Create(ctx, cfg)
		if err != nil {
			s.Log.Warn("proxmox monitor", "ref", ref, "err", err)
			return 0
		}
		s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET monitor_id=? WHERE ref=?`, v.ID, ref)
		o.monitorID = v.ID
		objs[ref] = o
		views[v.ID] = v
		pve[v.ID] = true
		return v.ID
	}
	parentsOf := func(id int64) []int64 {
		if id == 0 {
			return []int64{}
		}
		return []int64{id}
	}
	api := ensure(refAPI, "always", []int64{})
	nodes := map[string]int64{}
	for _, n := range inv.Nodes {
		nodes[n.Name] = ensure("node/"+n.Name, "always", parentsOf(api))
	}
	guests := map[string]int64{}
	for _, g := range inv.Guests {
		parent := nodes[g.Node]
		if parent == 0 {
			parent = api
		}
		// A guest already stopped the first time Farranest sees it is
		// taken as one that is stopped on purpose; a person can change it.
		power := "always"
		if g.Status == "stopped" {
			power = "intermittent"
		}
		guests[g.Ref] = ensure(g.Ref, power, parentsOf(parent))
	}
	if s.Machines == nil {
		return
	}
	links := s.links(inv.Guests)
	byMachine := map[int64]int64{}
	for ref, m := range links {
		byMachine[m.ID] = guests[ref]
	}
	for _, m := range s.Machines() {
		v, ok := views[m.MonitorID]
		if !ok {
			continue
		}
		next := []int64{}
		for _, p := range v.ParentIDs {
			if !pve[p] {
				next = append(next, p)
			}
		}
		if g := byMachine[m.ID]; g != 0 {
			next = append(next, g)
		}
		if slices.Equal(next, v.ParentIDs) {
			continue
		}
		cfg := v.Config
		cfg.ParentIDs = next
		if _, err := s.Engine.Update(ctx, cfg); err != nil {
			s.Log.Warn("proxmox machine link", "machine", m.ID, "err", err)
		}
	}
}

// archiveMonitors archives every "pve" monitor while the connection is off
// (nothing to check, nothing to alert) and brings them back when it is on.
func (s *Service) archiveMonitors(ctx context.Context, archived bool) {
	if s.Engine == nil {
		return
	}
	s.mu.Lock()
	same := s.archivedSet && s.archived == archived
	s.archived, s.archivedSet = archived, true
	s.mu.Unlock()
	if same {
		return
	}
	for _, v := range s.Engine.Views() {
		if v.Type == "pve" && (v.ArchivedAt != nil) != archived {
			s.Engine.SetArchived(ctx, v.ID, archived)
		}
	}
}
