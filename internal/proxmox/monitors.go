package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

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

// forget drops an object Farranest no longer sees: its row and its monitor
// (with the monitor's history), so a guest that reuses the VMID starts clean.
func (s *Service) forget(ctx context.Context, ref string, o object, views map[int64]uptime.View) {
	if _, ok := views[o.monitorID]; ok && o.monitorID != 0 {
		if err := s.Engine.Delete(ctx, o.monitorID); err != nil {
			s.Log.Warn("proxmox monitor", "ref", ref, "err", err)
		}
		delete(views, o.monitorID)
	}
	s.DB.ExecContext(ctx, `DELETE FROM proxmox_objects WHERE ref=?`, ref)
}

// prune runs after a successful read: a guest or node that is gone, a guest
// whose VMID now belongs to another guest (another registration time), and
// everything when the read shares no node with what was stored (the address
// now points to another cluster).
func (s *Service) prune(ctx context.Context, inv Inventory, objs map[string]object, views map[int64]uptime.View) {
	seen := map[string]int64{}
	for _, n := range inv.Nodes {
		seen["node/"+n.Name] = 0
	}
	for _, g := range inv.Guests {
		seen[g.Ref] = g.rtime
	}
	stored, shared := 0, 0
	for ref := range objs {
		if strings.HasPrefix(ref, "node/") {
			stored++
			if _, ok := seen[ref]; ok {
				shared++
			}
		}
	}
	otherCluster := stored > 0 && len(inv.Nodes) > 0 && shared == 0
	refs := make([]string, 0, len(objs))
	for ref := range objs {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		if ref == refAPI {
			continue
		}
		o := objs[ref]
		rt, ok := seen[ref]
		switch {
		case otherCluster, !ok, rt != 0 && o.rtime != 0 && rt != o.rtime:
			s.forget(ctx, ref, o, views)
			delete(objs, ref)
		case rt != 0 && o.rtime == 0:
			s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET rtime=? WHERE ref=?`, rt, ref)
		}
	}
}

// ensureMonitors gives the API, each node and each guest a system monitor:
// guest under its node, node under the API, so a dead host sends one notice.
// A machine with an agent inside a guest goes under the guest's, the node's
// and the API's monitors: whichever of them is down explains its silence.
func (s *Service) ensureMonitors(ctx context.Context) {
	if s.Engine == nil {
		return
	}
	inv := s.Inventory()
	objs := s.objects(ctx)
	views := map[int64]uptime.View{}
	for _, v := range s.Engine.Views() {
		views[v.ID] = v
	}
	if inv.State == "ok" {
		s.prune(ctx, inv, objs, views)
	}
	pve := map[int64]bool{}
	for id, v := range views {
		if v.Type == "pve" {
			pve[id] = true
		}
	}
	now := s.now().UnixMilli()
	rtimes := map[string]int64{}
	for _, g := range inv.Guests {
		rtimes[g.Ref] = g.rtime
	}
	// ensure returns the monitor of ref, creating it (and its row) if needed;
	// 0 when a person deleted it.
	ensure := func(ref, power string, parents []int64) int64 {
		o, ok := objs[ref]
		if !ok {
			s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO proxmox_objects(ref,power,rtime,first_seen) VALUES(?,?,?,?)`, ref, power, rtimes[ref], now)
			o = object{power: power, watch: true, rtime: rtimes[ref]}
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
	api := ensure(refAPI, "always", []int64{})
	nodes := map[string]int64{}
	for _, n := range inv.Nodes {
		nodes[n.Name] = ensure("node/"+n.Name, "always", nonZero(api))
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
		guests[g.Ref] = ensure(g.Ref, power, nonZero(parent))
	}
	if s.Machines == nil {
		return
	}
	links, amb := s.links(inv.Guests)
	s.warnAmbiguous(amb)
	nodeOf := map[string]string{}
	for _, g := range inv.Guests {
		nodeOf[g.Ref] = g.Node
	}
	want := map[int64][]int64{}
	for ref, m := range links {
		if g := guests[ref]; g != 0 {
			want[m.ID] = nonZero(g, nodes[nodeOf[ref]], api)
		}
	}
	added := s.linkedParents(ctx)
	for _, m := range s.Machines() {
		v, ok := views[m.MonitorID]
		if !ok {
			continue
		}
		w := want[m.ID]
		prev := added[m.ID]
		next := []int64{}
		for _, p := range v.ParentIDs {
			// Take away only what an earlier link added and the link no
			// longer wants; parents a person chose stay.
			if slices.Contains(prev, p) && !slices.Contains(w, p) {
				continue
			}
			next = append(next, p)
		}
		for _, p := range w {
			if !slices.Contains(next, p) {
				next = append(next, p)
			}
		}
		if !slices.Equal(next, v.ParentIDs) {
			cfg := v.Config
			cfg.ParentIDs = next
			if _, err := s.Engine.Update(ctx, cfg); err != nil {
				s.Log.Warn("proxmox machine link", "machine", m.ID, "err", err)
				continue
			}
		}
		if !slices.Equal(w, prev) {
			s.saveLinkedParents(ctx, m.ID, w)
		}
	}
}

func nonZero(ids ...int64) []int64 {
	out := []int64{}
	for _, id := range ids {
		if id != 0 {
			out = append(out, id)
		}
	}
	return out
}

// linkedParents: by machine, the parents a Proxmox link gave its monitor.
func (s *Service) linkedParents(ctx context.Context) map[int64][]int64 {
	out := map[int64][]int64{}
	rows, err := s.DB.QueryContext(ctx, `SELECT machine_id, parents FROM proxmox_links`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		var ps []int64
		if rows.Scan(&id, &raw) == nil && json.Unmarshal([]byte(raw), &ps) == nil {
			out[id] = ps
		}
	}
	return out
}

func (s *Service) saveLinkedParents(ctx context.Context, machine int64, parents []int64) {
	if len(parents) == 0 {
		s.DB.ExecContext(ctx, `DELETE FROM proxmox_links WHERE machine_id=?`, machine)
		return
	}
	b, _ := json.Marshal(parents)
	s.DB.ExecContext(ctx, `INSERT INTO proxmox_links(machine_id,parents) VALUES(?,?) ON CONFLICT(machine_id) DO UPDATE SET parents=excluded.parents`, machine, string(b))
}

// warnAmbiguous logs each ambiguous machine once.
func (s *Service) warnAmbiguous(amb []Ambiguity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.warned == nil {
		s.warned = map[string]bool{}
	}
	for _, a := range amb {
		key := fmt.Sprint(a.MachineID, a.Guests)
		if !s.warned[key] {
			s.warned[key] = true
			s.Log.Warn("proxmox: a machine's name fits several guests; it is linked to none", "machine", a.MachineName, "guests", strings.Join(a.Guests, ", "))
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
