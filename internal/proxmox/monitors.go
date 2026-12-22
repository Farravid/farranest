package proxmox

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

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

const (
	// A node or guest missing from the reads is forgotten (its monitor
	// deleted) only after this many reads in a row and this long: one read
	// that misses it (a token that sees less for a while) changes nothing.
	forgetReads = 3
	forgetAfter = 10 * time.Minute
	// Asking Proxmox whether the token may see the missing guests takes at
	// most this long per pass, so the rest of it always has time.
	askTimeout = 10 * time.Second
)

// deleteMonitor deletes monitor id (with its history), if there is one, and
// writes query, the change in its object's row, in one transaction. With only
// the monitor deleted, the next pass would take it for a person's deletion;
// with only the row written, the monitor would be left without an owner.
func (s *Service) deleteMonitor(ctx context.Context, id int64, views map[int64]uptime.View, query string, args ...any) error {
	if _, ok := views[id]; !ok {
		_, err := s.DB.ExecContext(ctx, query, args...)
		return err
	}
	err := s.Engine.DeleteWith(ctx, id, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
	if err == nil {
		delete(views, id)
	}
	return err
}

// hidden: the token may not see this guest (NoAccess on it or on its pool),
// so its absence does not mean it was deleted. Proxmox leaves such a guest
// out of the token's list of privileges; asked about by itself, it says so.
func (s *Service) hidden(ctx context.Context, ref string) (bool, error) {
	_, vmid, _ := strings.Cut(ref, "/")
	path := "/vms/" + vmid
	s.mu.Lock()
	src := s.src
	s.mu.Unlock()
	perms, err := src.Permissions(ctx, path)
	if err != nil {
		return false, err
	}
	_, sees := perms[path]["VM.Audit"]
	return !sees, nil
}

// sameObject: whether what the read has under a stored ref is the object
// stored. The registration time decides when both are known; otherwise the
// name does, but only when there is reason to doubt (the API's URL changed,
// or the object had been gone long enough to be forgotten), since a guest
// can be renamed.
func sameObject(o object, rtime int64, name string, doubt bool) bool {
	if o.rtime != 0 && rtime != 0 {
		return o.rtime == rtime
	}
	return !doubt || o.name == "" || o.name == name
}

// reconcile runs after a read that saw the whole cluster (state ok: the
// token has the privileges to see every node and guest). An object under a
// stored ref that is another one (another registration time; with another
// URL or after being forgotten, another name) starts clean. One that is
// missing is counted, and its monitor deleted after forgetReads reads and
// forgetAfter, unless the token may not see it; its row stays, so if it comes
// back it keeps its settings, including a monitor a person deleted. A guest
// Proxmox does not answer about stays as it is and is asked about again
// after forgetAfter. It stops at the first error of the database: the next
// read starts again from what was written.
func (s *Service) reconcile(ctx context.Context, url string, inv Inventory, objs map[string]object, views map[int64]uptime.View) error {
	type seenAs struct {
		rtime int64
		name  string
	}
	seen := map[string]seenAs{}
	for _, n := range inv.Nodes {
		seen["node/"+n.Name] = seenAs{0, n.Name}
	}
	for _, g := range inv.Guests {
		seen[g.Ref] = seenAs{g.rtime, g.Name}
		// A node some guest still runs on is there, listed or not.
		seen["node/"+g.Node] = seenAs{0, g.Node}
	}
	// A read without nodes, where there were some, is not a cluster without
	// nodes (Proxmox always lists the node it answers from): nothing is
	// counted against them. A read with nodes and no guests is a cluster
	// whose guests were deleted, since the token sees them all (state ok).
	now := s.now().UnixMilli()
	if len(inv.Nodes) == 0 {
		for ref, o := range objs {
			if strings.HasPrefix(ref, "node/") && !o.forgotten(now) {
				return nil
			}
		}
	}
	api, apiOK := objs[refAPI]
	moved := apiOK && api.name != "" && api.name != url
	if apiOK && api.name != url {
		if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET name=? WHERE ref=?`, url, refAPI); err != nil {
			return err
		}
		api.name = url
		objs[refAPI] = api
	}
	refs := make([]string, 0, len(objs))
	for ref := range objs {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	if s.askAgain == nil {
		s.askAgain = map[string]int64{}
	}
	ask, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	for _, ref := range refs {
		if ref == refAPI {
			continue
		}
		o := objs[ref]
		cur, ok := seen[ref]
		switch {
		case ok && !sameObject(o, cur.rtime, cur.name, moved || o.forgotten(now)):
			// The old guest's machine does not run in the new one.
			if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_links SET guest='' WHERE guest=?`, ref); err != nil {
				return err
			}
			if err := s.deleteMonitor(ctx, o.monitorID, views, `DELETE FROM proxmox_objects WHERE ref=?`, ref); err != nil {
				return err
			}
			delete(objs, ref)
		case ok:
			if o.missingReads != 0 || o.missingSince != 0 || o.name != cur.name || o.rtime == 0 && cur.rtime != 0 {
				o.missingReads, o.missingSince, o.name = 0, 0, cur.name
				if o.rtime == 0 {
					o.rtime = cur.rtime
				}
				if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET missing_reads=0, missing_since=0, name=?, rtime=? WHERE ref=?`, o.name, o.rtime, ref); err != nil {
					return err
				}
				objs[ref] = o
			}
		case o.forgotten(now) && o.monitorID == 0:
			// Forgotten already: nothing left to count or delete.
		default:
			o.missingReads++
			if o.missingSince == 0 {
				o.missingSince = now
			}
			if _, ok := views[o.monitorID]; o.monitorID != 0 && !ok {
				// A person deleted it while it was missing: as when it is seen.
				o.watch, o.monitorID = false, 0
			}
			if o.forgotten(now) && !strings.HasPrefix(ref, "node/") {
				if now < s.askAgain[ref] || ask.Err() != nil {
					continue
				}
				hidden, err := s.hidden(ask, ref)
				if err != nil {
					s.Log.Warn("proxmox: cannot tell whether a missing guest was deleted; its monitor stays", "ref", ref, "err", err)
					s.askAgain[ref] = now + forgetAfter.Milliseconds()
					continue
				}
				delete(s.askAgain, ref)
				if hidden {
					// Counted again from zero, so it is asked about every
					// forgetAfter, not on every read.
					o.missingReads, o.missingSince = 0, 0
				}
			}
			var forget int64
			if o.forgotten(now) {
				forget, o.monitorID = o.monitorID, 0
			}
			if err := s.deleteMonitor(ctx, forget, views, `UPDATE proxmox_objects SET missing_reads=?, missing_since=?, monitor_id=nullif(?,0), watch=? WHERE ref=?`, o.missingReads, o.missingSince, o.monitorID, o.watch, ref); err != nil {
				return err
			}
			objs[ref] = o
		}
	}
	return nil
}

// mergeParents puts want into a monitor's parents cur, takes away what
// Farranest added before (prev) and no longer wants, and keeps every other
// parent: those a person chose, even one Farranest would also add. added is
// what Farranest owns in next, sorted.
func mergeParents(cur, prev, want []int64) (next, added []int64) {
	next, added = []int64{}, []int64{}
	for _, p := range cur {
		ours := slices.Contains(prev, p)
		if ours && !slices.Contains(want, p) {
			continue
		}
		next = append(next, p)
		if ours {
			added = append(added, p)
		}
	}
	for _, p := range want {
		if !slices.Contains(next, p) {
			next = append(next, p)
			added = append(added, p)
		}
	}
	slices.Sort(added)
	return next, added
}

// setParents gives monitor id the parents want, as mergeParents says, from
// its configuration read just now (not the one read at the start of the
// pass, which a person may have changed since). It returns what Farranest
// owns afterwards, or prev when the monitor is gone or the update failed.
func (s *Service) setParents(ctx context.Context, id int64, name string, prev, want []int64) []int64 {
	v, ok := s.Engine.View(id)
	if !ok {
		return prev
	}
	next, added := mergeParents(v.ParentIDs, prev, want)
	if slices.Equal(next, v.ParentIDs) && (name == "" || v.Name == name) {
		return added
	}
	cfg := v.Config
	cfg.ParentIDs = next
	if name != "" {
		cfg.Name = name
	}
	if _, err := s.Engine.Update(ctx, cfg); err != nil {
		s.Log.Warn("proxmox monitor", "id", id, "err", err)
		return prev
	}
	return added
}

// ensureMonitors gives the API, each node and each guest a system monitor:
// guest under its node, node under the API, so a dead host sends one notice.
// A machine with an agent inside a guest goes under the guest's, the node's
// and the API's monitors: whichever of them is down explains its silence.
// It has its own time limit, not what a read left of its own.
func (s *Service) ensureMonitors(parent context.Context) {
	if s.Engine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := s.syncMonitors(ctx); err != nil {
		s.Log.Warn("proxmox monitors", "err", err)
	}
}

func (s *Service) syncMonitors(ctx context.Context) error {
	inv := s.Inventory()
	objs, err := s.objects(ctx)
	if err != nil {
		return err
	}
	views := map[int64]uptime.View{}
	for _, v := range s.Engine.Views() {
		views[v.ID] = v
	}
	if inv.State == "ok" {
		if err := s.reconcile(ctx, s.Settings.Get().Proxmox.URL, inv, objs, views); err != nil {
			return err
		}
	}
	now := s.now().UnixMilli()
	rtimes, names := map[string]int64{}, map[string]string{refAPI: s.Settings.Get().Proxmox.URL}
	for _, n := range inv.Nodes {
		names["node/"+n.Name] = n.Name
	}
	for _, g := range inv.Guests {
		rtimes[g.Ref], names[g.Ref] = g.rtime, g.Name
	}
	// ensure returns the monitor of ref, creating it (and its row) if needed;
	// 0 when a person deleted it.
	ensure := func(ref, power string, parents []int64) (int64, error) {
		o, ok := objs[ref]
		if !ok {
			if _, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO proxmox_objects(ref,power,rtime,name,first_seen) VALUES(?,?,?,?,?)`, ref, power, rtimes[ref], names[ref], now); err != nil {
				return 0, err
			}
			o = object{power: power, watch: true, rtime: rtimes[ref], name: names[ref]}
			objs[ref] = o
		}
		if !o.watch {
			return 0, nil
		}
		name := monitorName(ref, inv)
		if o.monitorID != 0 {
			v, ok := views[o.monitorID]
			if !ok { // a person deleted it: do not bring it back
				_, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET watch=0, monitor_id=NULL WHERE ref=?`, ref)
				return 0, err
			}
			if next, _ := mergeParents(v.ParentIDs, o.auto, parents); v.Name != name || !slices.Equal(next, v.ParentIDs) {
				if added := s.setParents(ctx, o.monitorID, name, o.auto, parents); !slices.Equal(added, o.auto) {
					if err := s.saveAuto(ctx, ref, added); err != nil {
						return 0, err
					}
					o.auto = added
					objs[ref] = o
				}
			}
			return o.monitorID, nil
		}
		cfg := uptime.Config{Name: name, Type: "pve", Target: ref, Interval: 30, Retries: 2, RetryInterval: 30, Notify: true, System: true, ParentIDs: parents}
		if ref == refAPI {
			cfg.Retries = 3
		}
		v, err := s.Engine.Create(ctx, cfg)
		if err != nil {
			s.Log.Warn("proxmox monitor", "ref", ref, "err", err)
			return 0, nil
		}
		b, _ := json.Marshal(parents)
		if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET monitor_id=?, parents=? WHERE ref=?`, v.ID, string(b), ref); err != nil {
			// Unrecorded, the next pass would create a second one.
			if derr := s.Engine.Delete(context.WithoutCancel(ctx), v.ID); derr != nil {
				s.Log.Warn("proxmox monitor", "ref", ref, "err", derr)
			}
			return 0, err
		}
		o.monitorID, o.auto = v.ID, parents
		objs[ref] = o
		views[v.ID] = v
		return v.ID, nil
	}
	api, err := ensure(refAPI, "always", []int64{})
	if err != nil {
		return err
	}
	nodes := map[string]int64{}
	for _, n := range inv.Nodes {
		if nodes[n.Name], err = ensure("node/"+n.Name, "always", nonZero(api)); err != nil {
			return err
		}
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
		if guests[g.Ref], err = ensure(g.Ref, power, nonZero(parent)); err != nil {
			return err
		}
	}
	if s.Machines == nil {
		return nil
	}
	if err := s.saveFollowed(ctx, inv.Guests, objs); err != nil {
		return err
	}
	saved, err := s.savedLinks(ctx)
	if err != nil {
		return err
	}
	links, amb := s.links(inv.Guests, saved)
	s.warnAmbiguous(amb)
	nodeOf := map[string]string{}
	for _, g := range inv.Guests {
		nodeOf[g.Ref] = g.Node
	}
	want, byMAC := map[int64][]int64{}, map[int64]string{}
	for ref, m := range links {
		if m.byMAC {
			byMAC[m.ID] = ref
		}
		if g := guests[ref]; g != 0 {
			want[m.ID] = nonZero(g, nodes[nodeOf[ref]], api)
		}
	}
	// Without a read since the start, or with network cards still to read, a
	// machine without a guest may only be one not found yet, and one with the
	// name of a guest may run in another: their parents stay.
	unsure := inv.LastRead == nil || slices.ContainsFunc(inv.Guests, func(g Guest) bool { return !g.macsKnown })
	for _, m := range s.Machines() {
		v, ok := views[m.MonitorID]
		if !ok {
			continue
		}
		w, prev := want[m.ID], saved[m.ID].parents
		next := savedLink{guest: byMAC[m.ID], parents: prev}
		if unsure && next.guest == "" && (len(w) == 0 || len(prev) > 0 && !slices.Contains(prev, w[0])) {
			continue
		}
		if ps, _ := mergeParents(v.ParentIDs, prev, w); !slices.Equal(ps, v.ParentIDs) || !slices.Equal(prev, sorted(w)) {
			next.parents = s.setParents(ctx, m.MonitorID, "", prev, w)
		}
		if next.guest != saved[m.ID].guest || !slices.Equal(next.parents, prev) {
			if err := s.saveLink(ctx, m.ID, next); err != nil {
				return err
			}
		}
	}
	return nil
}

func sorted(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func (s *Service) saveAuto(ctx context.Context, ref string, parents []int64) error {
	b, _ := json.Marshal(parents)
	_, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET parents=? WHERE ref=?`, string(b), ref)
	return err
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

// savedLink is what is remembered of a machine's link.
type savedLink struct {
	guest   string  // the guest that has its MAC address; "" for none
	parents []int64 // the ones the link gave its monitor
}

// saveFollowed records which machine's power each guest follows, and leaves in
// the audit log when one starts to: from then on it can stop without a notice.
func (s *Service) saveFollowed(ctx context.Context, guests []Guest, objs map[string]object) error {
	machines := s.machines()
	for _, g := range guests {
		o, ok := objs[g.Ref]
		if !ok {
			continue
		}
		var m MachineRef
		if o.power == "always" && !o.powerSet {
			if f, marked := followed(g, o.powerFrom, machines); marked {
				m = f
			}
		}
		if m.ID == o.powerFrom {
			continue
		}
		if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET power_from=? WHERE ref=?`, m.ID, g.Ref); err != nil {
			return err
		}
		if m.ID != 0 {
			s.Audit.Record(ctx, "system", "proxmox.power_follow", "proxmox:"+g.Ref,
				fmt.Sprintf("Proxmox %s (%s): stopped now and then, like the machine “%s”, which reports its MAC address", g.Ref, g.Name, m.Name), nil)
		}
	}
	return nil
}

// savedLinks reads the saved links by machine.
func (s *Service) savedLinks(ctx context.Context) (map[int64]savedLink, error) {
	out := map[int64]savedLink{}
	rows, err := s.DB.QueryContext(ctx, `SELECT machine_id, parents, guest FROM proxmox_links`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		var l savedLink
		if err := rows.Scan(&id, &raw, &l.guest); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(raw), &l.parents)
		out[id] = l
	}
	return out, rows.Err()
}

func (s *Service) saveLink(ctx context.Context, machine int64, l savedLink) error {
	if len(l.parents) == 0 && l.guest == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM proxmox_links WHERE machine_id=?`, machine)
		return err
	}
	b, _ := json.Marshal(nonZero(l.parents...))
	_, err := s.DB.ExecContext(ctx, `INSERT INTO proxmox_links(machine_id,parents,guest) VALUES(?,?,?) ON CONFLICT(machine_id) DO UPDATE SET parents=excluded.parents, guest=excluded.guest`, machine, string(b), l.guest)
	return err
}

// warnAmbiguous logs each ambiguous machine once.
func (s *Service) warnAmbiguous(amb []Ambiguity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.warned == nil {
		s.warned = map[string]bool{}
	}
	for _, a := range amb {
		key := fmt.Sprint(a.MachineID, a.By, a.Guests, a.Others)
		if !s.warned[key] {
			s.warned[key] = true
			s.Log.Warn("proxmox: the machine a guest runs in is not clear (see Settings › Proxmox VE)", "machine", a.MachineName, "by", a.By, "guests", a.Guests, "others", a.Others)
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
