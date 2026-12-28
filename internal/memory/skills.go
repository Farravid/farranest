package memory

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// LearnedPrefix starts the name of a skill learned from notes.
const LearnedPrefix = "learned-"

// sameOn is on how many containers, units or guests the same fix must have worked.
const sameOn = 3

// Learned is a skill the notes add up to, for a person to approve.
type Learned struct {
	Name     string   `json:"name"`
	Text     string   `json:"text"`
	Monitors []string `json:"monitors"`
}

// ways are the fixes that mean the same on any monitor. A changed setting or a
// remedy is of its app.
var ways = []struct{ prefix, name, do string }{
	{"restart the unit ", "restart-unit", "restart its unit (restart_unit)"},
	{"restart ", "restart", "restart its container (run_runbook with \"restart\")"},
	{"start ", "start-guest", "start its Proxmox guest (start_guest)"},
	{"take ", "revert-update", "go back from its last update (revert_update)"},
}

// Skills are the ones no person has decided about yet. The text is all code: no
// cause, quote or name of a note goes into what the agents take as guidance.
func (m *Memory) Skills(ctx context.Context) ([]Learned, error) {
	notes, err := m.query(ctx, `n.thing<>'' AND n.state='active' AND n.origin='agent' AND n.gone_at IS NULL ORDER BY n.monitor_id`)
	if err != nil {
		return nil, err
	}
	type group struct{ symptom, way int }
	on := map[group][]string{}
	type done struct {
		group
		thing string
	}
	seen := map[done]bool{}
	for _, n := range notes {
		s := slices.IndexFunc(symptoms, func(s struct {
			key, text string
			re        *regexp.Regexp
		}) bool {
			return s.key == n.symptomKey
		})
		w := slices.IndexFunc(ways, func(w struct{ prefix, name, do string }) bool { return strings.HasPrefix(n.fixKey, w.prefix) })
		g := group{s, w}
		if s < 0 || w < 0 || seen[done{g, n.thing}] {
			continue
		}
		seen[done{g, n.thing}] = true
		on[g] = append(on[g], n.MonitorName)
	}
	out := []Learned{}
	for g, monitors := range on {
		if len(monitors) < sameOn {
			continue
		}
		s, w := symptoms[g.symptom], ways[g.way]
		name := LearnedPrefix + s.key + "-" + w.name
		var decided bool
		if err := m.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM note_skills WHERE name=?)`, name).Scan(&decided); err != nil {
			return nil, err
		}
		if decided {
			continue
		}
		out = append(out, Learned{Name: name, Monitors: monitors, Text: fmt.Sprintf(`---
name: %s
description: "%s: what fixed it on %d resources of this homelab."
---

Symptom: %s.

1. Diagnose the incident first. Done when you have read what fails and what it depends on.
2. If what it depends on is down, fix that one and leave this alone.
3. If not, the fix that worked here before is to %s.
4. If it was already done in this incident, do not repeat it: write the case for a person.
`, name, s.text, len(monitors), s.text, w.do)})
	}
	slices.SortFunc(out, func(a, b Learned) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// DecideSkill writes down what a person decided, "approved" or "dismissed". An
// empty state forgets it.
func (m *Memory) DecideSkill(ctx context.Context, name, state string) error {
	var err error
	if state == "" {
		_, err = m.DB.ExecContext(ctx, `DELETE FROM note_skills WHERE name=?`, name)
	} else {
		_, err = m.DB.ExecContext(ctx, `INSERT INTO note_skills(name,state,at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET state=excluded.state, at=excluded.at`, name, state, m.now().UnixMilli())
	}
	m.changed()
	return err
}
