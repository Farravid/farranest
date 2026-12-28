package pilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/pilotgate"
)

// ComposeLoc is where a container's compose files live and its service in
// them: what docker compose down leaves behind and deleting the app takes
// away. Service is empty in one remembered before it was recorded.
type ComposeLoc struct {
	MachineID int64    `json:"machineId"`
	Files     []string `json:"files"`
	Service   string   `json:"service,omitempty"`
}

// KeptAny says whether one of files still has the app; known is false when
// none does and at least one couldn't be looked at (agent offline, outside
// compose.roots).
func KeptAny(files []string, has func(file string) (bool, error)) (kept, known bool) {
	known = true
	for _, f := range files {
		ok, err := has(f)
		if err != nil {
			known = false
			continue
		}
		if ok {
			return true, true
		}
	}
	return false, known
}

// composeKey names a container's remembered compose by machine and name:
// the same name can run on two machines.
func composeKey(machineID int64, name string) string {
	return fmt.Sprintf("compose:%d:%s", machineID, name)
}

// machineOf is the machine a container monitor watches (0 is the hub's own);
// 0 when that isn't known.
func (p *Pilot) machineOf(m monRow) int64 {
	if m.MachineID == 0 && p.LocalMachine != nil {
		return p.LocalMachine()
	}
	return m.MachineID
}

// composeKeys are the remembered composes' keys, by container name.
func (p *Pilot) composeKeys(ctx context.Context) map[string][]string {
	rows, err := p.DB.QueryContext(ctx, `SELECT key FROM pilot_state WHERE key LIKE 'compose:%'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			if _, name, ok := strings.Cut(strings.TrimPrefix(k, "compose:"), ":"); ok {
				out[name] = append(out[name], k)
			}
		}
	}
	return out
}

// composeKeyOf is the key of a container monitor's remembered compose. With
// its machine unknown, it is the only one remembered under that name.
func (p *Pilot) composeKeyOf(ctx context.Context, m monRow) string {
	if mid := p.machineOf(m); mid != 0 {
		return composeKey(mid, m.Target)
	}
	if ks := p.composeKeys(ctx)[m.Target]; len(ks) == 1 {
		return ks[0]
	}
	return ""
}

// rememberComposes keeps, for every container running now, where its compose
// files are. Docker forgets it with the container, and the pilot needs it
// afterwards to tell a stopped app (docker compose down, the compose still
// there) from a deleted one. What no container and no container monitor
// (mons) names any more is forgotten.
func (p *Pilot) rememberComposes(ctx context.Context, mons []monRow) {
	if p.Composes == nil {
		return
	}
	keep := map[string]bool{}
	byName := p.composeKeys(ctx)
	for _, m := range mons {
		if m.Type != "docker" {
			continue
		}
		if mid := p.machineOf(m); mid != 0 {
			keep[composeKey(mid, m.Target)] = true
		} else {
			for _, k := range byName[m.Target] {
				keep[k] = true
			}
		}
	}
	for id, loc := range p.Composes() {
		name := id
		if a, b, ok := strings.Cut(id, ":"); ok && a == fmt.Sprint(loc.MachineID) {
			name = b
		}
		key := composeKey(loc.MachineID, name)
		keep[key] = true
		b, _ := json.Marshal(loc)
		var prev string
		p.DB.QueryRowContext(ctx, `SELECT value FROM pilot_state WHERE key=?`, key).Scan(&prev)
		if prev != string(b) {
			p.putState(ctx, key, string(b))
		}
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT key, value FROM pilot_state WHERE key LIKE 'compose:%'`)
	if err != nil {
		return
	}
	type kv struct{ key, value string }
	var all []kv
	for rows.Next() {
		var x kv
		if rows.Scan(&x.key, &x.value) == nil {
			all = append(all, x)
		}
	}
	rows.Close()
	for _, x := range all {
		if keep[x.key] {
			continue
		}
		// "compose:<name>", from before the machine was part of the key.
		if name := strings.TrimPrefix(x.key, "compose:"); !strings.Contains(name, ":") {
			var loc ComposeLoc
			if json.Unmarshal([]byte(x.value), &loc) == nil {
				if k := composeKey(loc.MachineID, name); keep[k] {
					var n int
					p.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_state WHERE key=?`, k).Scan(&n)
					if n == 0 {
						p.putState(ctx, k, x.value)
					}
				}
			}
		}
		p.DB.ExecContext(ctx, `DELETE FROM pilot_state WHERE key=?`, x.key)
	}
}

// stopped says a removed container's app is only stopped: its compose file is
// still on its machine. When the pilot can't tell (no compose remembered,
// agent offline, file outside compose.roots), the app counts as deleted:
// archiving is undone on its own if it comes back.
func (p *Pilot) stopped(ctx context.Context, m monRow) bool {
	if p.ComposeKept == nil {
		return false
	}
	var v string
	if p.DB.QueryRowContext(ctx, `SELECT value FROM pilot_state WHERE key=?`, p.composeKeyOf(ctx, m)).Scan(&v) != nil {
		return false
	}
	var loc ComposeLoc
	if json.Unmarshal([]byte(v), &loc) != nil || len(loc.Files) == 0 {
		return false
	}
	kept, known := p.ComposeKept(ctx, loc)
	return known && kept
}

// ArchivedKeep is how long what is archived is kept before it is deleted.
const ArchivedKeep = 30 * 24 * time.Hour

// purgeArchived deletes what the pilot archived more than ArchivedKeep ago
// (archivedByPilot); what anyone else archived stays. A service that holds an
// active monitor, or one someone else archived, stays whole. It is part of monitors.archive: it only runs with
// that action on "auto" and the pilot not paused, within its own hourly
// budget, and leaves a line in the journal. A service its source no longer
// reports is forgotten by discovery too, so if the app is installed again it
// is found again; one the source still reports (an app archived to hide it)
// stays dismissed, as deleting a service by hand leaves it.
func (p *Pilot) purgeArchived(ctx context.Context) {
	set := p.settings()
	if set.Paused || set.Mode(pilotgate.MonitorsArchive) != string(pilotgate.Auto) {
		return
	}
	cut := p.now().Add(-ArchivedKeep)
	type svc struct {
		id, archivedAt          int64
		name, source, sourceRef string
		taken                   []int64 // the monitors its archive archived
	}
	var svcs []svc
	rows, err := p.DB.QueryContext(ctx, `SELECT id, archived_at, archived_monitors, name, source, source_ref FROM services WHERE archived_at IS NOT NULL AND archived_at<?`, cut.UnixMilli())
	if err != nil {
		return
	}
	for rows.Next() {
		var s svc
		var taken string
		if rows.Scan(&s.id, &s.archivedAt, &taken, &s.name, &s.source, &s.sourceRef) == nil {
			json.Unmarshal([]byte(taken), &s.taken)
			svcs = append(svcs, s)
		}
	}
	rows.Close()
	var mons []monRow
	if err := p.read(ctx, allMonitors, &mons); err != nil {
		return
	}
	var names, hosts map[string]bool
	if len(svcs) > 0 {
		names, hosts = p.containerRefs(ctx), p.proxyHosts()
		if p.containersCut(ctx) {
			names = nil // a container that is not listed may still exist
		}
	}
	for _, s := range svcs {
		target := fmt.Sprintf("service:%d", s.id)
		if !p.archivedByPilot(ctx, target, time.UnixMilli(s.archivedAt)) || slices.ContainsFunc(mons, func(m monRow) bool {
			// Active, or archived neither along with the service nor by Farranest.
			// Seconds: a monitor's archive time is kept without the rest.
			// The card's own check may not belong to the service.
			return m.ArchivedAt == nil && slices.Contains(s.taken, m.ID) || m.ServiceID != nil && *m.ServiceID == s.id && (m.ArchivedAt == nil ||
				!(slices.Contains(s.taken, m.ID) && m.ArchivedAt.Unix() <= s.archivedAt/1000) &&
					!p.lastArchivedByFarranest(ctx, fmt.Sprintf("monitor:%d", m.ID)))
		}) {
			continue
		}
		id, stop := p.purgeStart(ctx, target, fmt.Sprintf("Delete %s and its checks", s.name))
		if stop {
			return
		}
		if id == 0 {
			continue
		}
		var err error
		for _, m := range mons {
			if m.ServiceID != nil && *m.ServiceID == s.id {
				if e := p.call(ctx, []string{"destructive"}, "DELETE", fmt.Sprintf("/api/v1/monitors/%d", m.ID), nil, nil, nil); e != nil && !isNotFound(e) {
					err = e
				}
			}
		}
		if e := p.call(ctx, []string{"destructive"}, "DELETE", fmt.Sprintf("/api/v1/services/%d", s.id), nil, nil, nil); e != nil && !isNotFound(e) {
			err = e
		}
		if err == nil && p.sourceDropped(ctx, s.source, s.sourceRef, names, hosts) {
			p.DB.ExecContext(ctx, `DELETE FROM discovered WHERE source=? AND source_ref=?`, s.source, s.sourceRef)
		}
		p.purgeDone(ctx, id, err)
	}
	for _, m := range mons {
		if m.ServiceID == nil && m.ArchivedAt != nil && m.ArchivedAt.Before(cut) && p.archivedByPilot(ctx, fmt.Sprintf("monitor:%d", m.ID), *m.ArchivedAt) {
			id, stop := p.purgeStart(ctx, fmt.Sprintf("monitor:%d", m.ID), fmt.Sprintf("Delete %s", m.Name))
			if stop {
				return
			}
			if id == 0 {
				continue
			}
			err := p.call(ctx, []string{"destructive"}, "DELETE", fmt.Sprintf("/api/v1/monitors/%d", m.ID), nil, nil, nil)
			if isNotFound(err) {
				err = nil
			}
			p.purgeDone(ctx, id, err)
		}
	}
}

// archivedByPilot says the pilot's latest archive of target is what archived
// something at at, and nobody has archived or unarchived the target since. A
// person's archive, or one nobody knows about, is not the pilot's to delete,
// nor is what a person brought back by undoing a purge (it keeps its old
// date). Seconds: a monitor's archive time is kept without the rest.
func (p *Pilot) archivedByPilot(ctx context.Context, target string, at time.Time) bool {
	var n int
	// A purge is a row without params.
	p.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions a
		WHERE id=(SELECT max(id) FROM pilot_actions WHERE action=? AND target=? AND params IS NOT NULL)
		AND state='done' AND created_at/1000<=? AND applied_at/1000>=?
		AND NOT EXISTS (SELECT 1 FROM pilot_actions WHERE action=a.action AND target=a.target AND params IS NULL AND state='done' AND id>a.id)`,
		pilotgate.MonitorsArchive, target, at.Unix(), at.Unix()).Scan(&n)
	return n == 1 && p.lastArchivedByFarranest(ctx, target)
}

// sourceDropped: the service's source has been looked at and no longer has
// it. Unknown (Docker or the proxy reporting nothing) counts as still there.
func (p *Pilot) sourceDropped(ctx context.Context, source, ref string, names, hosts map[string]bool) bool {
	switch source {
	case "docker":
		return len(names) > 0 && !names[ref]
	case discovery.ProxySource:
		return len(hosts) > 0 && !hosts[strings.ToLower(ref)]
	}
	// Other sources: discovery refreshes last_seen on every scan (2 min).
	var last sql.NullInt64
	p.DB.QueryRowContext(ctx, `SELECT last_seen FROM discovered WHERE source=? AND source_ref=?`, source, ref).Scan(&last)
	return !last.Valid || p.now().Sub(time.UnixMilli(last.Int64)) > time.Hour
}

// purgePerHour is the purge's own budget. It is not the pilot's hourly
// limit: a backlog of old archives must never use up the actions an alert
// needs (a restart), so purges don't count there either (usedLocked).
const purgePerHour = 10

// purgeStart writes the journal line of one deletion, within purgePerHour;
// id 0 skips this one, stop ends the pass. The row has no params, so it
// is also the target's latest archive action and RestoreReturned no longer
// tries to unarchive what is deleted. A deletion that failed waits a day
// before it is tried again, so it doesn't use up the limit every pass.
func (p *Pilot) purgeStart(ctx context.Context, target, title string) (id int64, stop bool) {
	if p.HandsOff.Touched(ctx, handsoff.Action(target, nil)) != nil {
		return 0, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var failed int
	p.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE action=? AND target=? AND params IS NULL AND state='failed' AND created_at>?`,
		pilotgate.MonitorsArchive, target, p.now().Add(-24*time.Hour).UnixMilli()).Scan(&failed)
	if failed > 0 {
		return 0, false
	}
	var done int
	p.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE action=? AND params IS NULL AND created_at>?`,
		pilotgate.MonitorsArchive, p.now().Add(-time.Hour).UnixMilli()).Scan(&done)
	if done >= purgePerHour {
		return 0, true
	}
	id = p.insertLocked(ctx, pilotgate.Request{Action: pilotgate.MonitorsArchive, Target: target, Title: title,
		Reason: "Archived for more than 30 days", Source: "rule"}, string(pilotgate.Auto), "applying", "")
	return id, id == 0
}

func (p *Pilot) purgeDone(ctx context.Context, id int64, err error) {
	a, ok := p.get(ctx, id)
	if !ok {
		return
	}
	if err != nil {
		res := err.Error()
		now := p.now().UnixMilli()
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='failed', applied_at=?, verified_at=?, result=? WHERE id=?`, now, now, res, id)
		p.auditReason(ctx, a, "could not delete: "+res, false)
		p.publish(map[string]any{"id": id})
		return
	}
	p.markApplied(ctx, a, nil, "", "done", "")
}
