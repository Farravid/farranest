package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// byHand are the changes of a person that can end an incident. A task is not one:
// its audit entry says it was launched, and not how it ended.
const byHand = `'runbook.run','unit.restart','proxmox.start','monitor.update','update.apply'`

// soon is how long before the end of an incident a change can have ended it.
const soon = 30 * time.Minute

// propose writes a note, for a person to accept, on each incident that ended
// after a person did something to its monitor and nothing the pilot verified.
// What a person does outside Farranest leaves no trace here. A run counts when it
// went well: it is audited when it starts.
func (m *Memory) propose(ctx context.Context) error {
	since := m.now().Add(-time.Hour).UnixMilli()
	rows, err := m.DB.QueryContext(ctx, `SELECT i.id, i.monitor_id, coalesce(nullif(i.message,''),i.cause,''), i.ended_at, a.at, a.action, a.summary
		FROM incidents i JOIN monitors mo ON mo.id=i.monitor_id AND mo.deleted_at IS NULL
		JOIN audit a ON a.at BETWEEN max(i.started_at,i.ended_at-?) AND i.ended_at AND a.actor_kind='user' AND a.actor<>'pilot' AND a.undone_at IS NULL
			AND a.action IN (`+byHand+`) AND a.summary NOT LIKE 'Failed%'
			AND (a.action<>'runbook.run' OR a.target IN (SELECT 'runbook_run:'||id FROM runbook_runs WHERE status='succeeded' AND dry_run=0))
			AND (a.action<>'update.apply' OR a.target IN (SELECT 'update_run:'||id FROM update_runs WHERE state='succeeded'))
		WHERE i.ended_at>=? AND NOT EXISTS (SELECT 1 FROM notes n WHERE n.incident_id=i.id)
			AND NOT EXISTS (SELECT 1 FROM pilot_actions p WHERE json_extract(p.params,'$.incidentId')=i.id AND p.state IN ('verifying','done'))
			AND (a.target='monitor:'||i.monitor_id
				OR a.target IN (SELECT 'runbook_run:'||r.id FROM runbook_runs r WHERE r.incident_id=i.id
					OR json_extract(mo.config,'$.type')='docker' AND instr(r.steps, '"Restart container '||json_extract(mo.config,'$.target')||' on ')>0)
				OR length(json_extract(mo.config,'$.name'))>2 AND instr(
					' '||lower(replace(replace(replace(a.summary,'“',' '),'”',' '),'.service',' '))||' ', ' '||lower(json_extract(mo.config,'$.name'))||' ')>0)
		ORDER BY i.id, a.at DESC`, soon.Milliseconds(), since)
	if err != nil {
		return err
	}
	type done struct {
		fixed
		message string
	}
	var todo []done
	for rows.Next() {
		var d done
		var ended, at int64
		var action, summary string
		if err := rows.Scan(&d.incident, &d.monitor, &d.message, &ended, &at, &action, &summary); err != nil {
			rows.Close()
			return err
		}
		// The last thing done before it ended is what most likely fixed it.
		if slices.ContainsFunc(todo, func(x done) bool { return x.incident == d.incident }) {
			continue
		}
		// Longer than other fixes: cut, an update's summary would not be translated.
		d.fix = "A person did: " + clean(summary, maxFix+maxProof-16)
		d.fixKey = "person:" + strings.ToLower(d.fix)
		d.checked = fmt.Sprintf("The incident ended %d min later", (ended-at)/60_000)
		d.symptomKey, d.symptom = symptomOf(d.message)
		todo = append(todo, d)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range todo {
		m.diagnosed(ctx, &d.fixed)
		var there bool
		if err := m.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notes WHERE monitor_id=? AND symptom_key=? AND (fix_key=? OR incident_id=?))`,
			d.monitor, d.symptomKey, d.fixKey, d.incident).Scan(&there); err != nil {
			return err
		}
		if there { // the same problem, already accepted, waiting or discarded
			continue
		}
		read, foreign := m.material(ctx, d.incident, 0, nil)
		cause := causeOf(d.diagnosis.Cause, plain(read+"\n"+foreign))
		now := m.now().UnixMilli()
		if _, err := m.DB.ExecContext(ctx, `INSERT INTO notes(monitor_id,symptom_key,symptom,cause,fix_key,fix,checked,origin,state,incident_id,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,'agent','proposed',?,?,?)`, d.monitor, d.symptomKey, d.symptom, cause, d.fixKey, d.fix, d.checked, d.incident, now, now); err != nil {
			return err
		}
		m.changed()
	}
	return nil
}
