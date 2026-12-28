package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

func (f *Fleet) registerUndo() {
	f.Audit.Handle("task.restore", f.restoreTask)
	f.Audit.HandleBack("machine.restore", f.machineNow, f.restoreMachine)
	f.Audit.HandleBack("thresholds.restore", f.thresholdsNow, f.restoreThresholds)
}

// machineUndo is what a change of a machine replaced: only that, so that
// undoing it keeps a later change of the rest.
type machineUndo struct {
	ID    int64     `json:"id"`
	Name  *nameWas  `json:"name,omitempty"`
	Power *powerWas `json:"power,omitempty"`
}

type nameWas struct {
	Name string `json:"name"`
	Set  bool   `json:"set"` // by a person: the agent's hostname does not replace it
}

type powerWas struct {
	Power string `json:"power"`
	Set   bool   `json:"set"`
}

func (f *Fleet) machineNow(_ context.Context, data json.RawMessage) *audit.Undo {
	var d machineUndo
	json.Unmarshal(data, &d)
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[d.ID]
	if m == nil {
		return nil
	}
	now := machineUndo{ID: d.ID}
	if d.Name != nil {
		now.Name = &nameWas{m.name, m.nameSet}
	}
	if d.Power != nil {
		now.Power = &powerWas{m.power, m.powerSet}
	}
	return audit.NewUndo("machine.restore", now)
}

func (f *Fleet) restoreMachine(ctx context.Context, data json.RawMessage) error {
	var d machineUndo
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	f.mu.Lock()
	m := f.ms[d.ID]
	if m == nil {
		f.mu.Unlock()
		return errMachineGone
	}
	before := *m
	if d.Name != nil {
		m.name, m.nameSet = d.Name.Name, d.Name.Set
	}
	if d.Power != nil {
		m.power, m.powerSet = d.Power.Power, d.Power.Set
	}
	if err := f.saveLocked(ctx, m); err != nil {
		m.name, m.nameSet, m.power, m.powerSet = before.name, before.nameSet, before.power, before.powerSet
		f.mu.Unlock()
		return err
	}
	f.switchedOffLocked(m)
	name := m.name
	f.mu.Unlock()
	f.renameMonitors(ctx, d.ID, before.name, name)
	f.Hub.Publish("machine", map[string]any{"id": d.ID})
	return nil
}

var errMachineGone = errors.New("the machine is no longer in Farranest")

// thresholdsUndo is what one save of a machine's thresholds changed. Those it
// left alone, and any added later, are not in it.
type thresholdsUndo struct {
	Machine int64          `json:"machine"`
	Name    string         `json:"name"` // the machine's, which starts the thresholds' names
	Put     []oldThreshold `json:"put,omitempty"`
	Drop    []int64        `json:"drop,omitempty"` // the ones it created
	// Refs of the ignored list: deleting a threshold adds its own there.
	Ignore   []string `json:"ignore,omitempty"`
	Unignore []string `json:"unignore,omitempty"`
}

type oldThreshold struct {
	Config uptime.Config `json:"config"`
	Gone   bool          `json:"gone,omitempty"` // it was deleted, not edited
	// Created is when, for one that was deleted (Engine.Restore).
	Created int64 `json:"created,omitempty"`
	// Changed is what of it the save changed: undoing puts back only that.
	Changed []string `json:"changed,omitempty"`
}

// changed lists what differs between two versions of a threshold. Not the name:
// it follows the limit, unless a person chose it (follow).
func changed(a, b uptime.Config) (out []string) {
	for k, differs := range map[string]bool{"above": a.Above != b.Above, "window": a.Window != b.Window,
		"severity": a.Severity != b.Severity, "paused": a.Paused != b.Paused} {
		if differs {
			out = append(out, k)
		}
	}
	return out
}

// follow is the threshold to with the name its limit gives it, if from had one
// like that: whatever machine and number it says, since a rename or an edit of
// the monitor can have left either behind.
func follow(machine string, from, to uptime.Config) uptime.Config {
	if autoNamed(from) {
		to.Name = thresholdName(machine, to)
	}
	return to
}

// autoNamed: the threshold has a name like the ones Farranest gives.
func autoNamed(c uptime.Config) bool {
	mark := " · " + label(c.Metric, thresholdTarget(c)) + " > "
	i := strings.LastIndex(c.Name, mark)
	if i < 0 {
		return false
	}
	limit, ok := strings.CutSuffix(c.Name[i+len(mark):], unit(c.Metric))
	_, err := strconv.ParseFloat(limit, 64)
	return ok && err == nil
}

// FollowName is follow for an edit of the monitor itself.
func (f *Fleet) FollowName(from, to uptime.Config) uptime.Config {
	id := to.MachineID
	if id == 0 {
		id = f.LocalID()
	}
	if m, ok := f.Machine(id); ok {
		return follow(m.Name, from, to)
	}
	return to
}

func (t thresholdsUndo) empty() bool {
	return len(t.Put)+len(t.Drop)+len(t.Ignore)+len(t.Unignore) == 0
}

func cfgRef(c uptime.Config) string {
	return thresholdRef(c.MachineID, c.Metric, thresholdTarget(c), c.Severity)
}

// thresholdNow: a threshold of the machine that still exists.
func (f *Fleet) thresholdNow(id, machine int64) (uptime.Config, bool) {
	cfg, _, ok := f.Engine.Snapshot(id)
	return cfg, ok && cfg.Type == "threshold" && cfg.MachineID == machine
}

func (f *Fleet) thresholdsNow(ctx context.Context, data json.RawMessage) *audit.Undo {
	var d thresholdsUndo
	json.Unmarshal(data, &d)
	m, ok := f.Machine(d.Machine)
	if !ok {
		return nil
	}
	now := thresholdsUndo{Machine: d.Machine, Name: m.Name}
	for _, p := range d.Put {
		if cfg, ok := f.thresholdNow(p.Config.ID, d.Machine); ok {
			now.Put = append(now.Put, oldThreshold{Config: cfg, Changed: p.Changed})
		} else if p.Gone {
			now.Drop = append(now.Drop, p.Config.ID)
		}
	}
	for _, id := range d.Drop {
		if cfg, ok := f.thresholdNow(id, d.Machine); ok {
			now.Put = append(now.Put, oldThreshold{Config: cfg, Gone: true, Created: f.Engine.CreatedAt(ctx, id)})
		}
	}
	for _, ref := range d.Unignore {
		if review.Ignored(ctx, f.DB, "threshold", ref) {
			now.Ignore = append(now.Ignore, ref)
		}
	}
	for _, ref := range d.Ignore {
		if !review.Ignored(ctx, f.DB, "threshold", ref) {
			now.Unignore = append(now.Unignore, ref)
		}
	}
	return audit.NewUndo("thresholds.restore", now)
}

func (f *Fleet) restoreThresholds(ctx context.Context, data json.RawMessage) error {
	var d thresholdsUndo
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	m, ok := f.Machine(d.Machine)
	if !ok {
		return errMachineGone
	}
	at := audit.RecordedAt(ctx)
	for _, p := range d.Put {
		if err := f.Engine.NewerThan(ctx, p.Config.ID, at); err != nil {
			return err
		}
	}
	for _, ref := range d.Unignore {
		if _, err := f.DB.ExecContext(ctx, `DELETE FROM ignored WHERE resource='threshold' AND ref=?`, ref); err != nil {
			return err
		}
		// Were it no longer ignored since, Farranest would have made one like it.
		// It goes before the old one is back, or the two can't be told apart.
		f.ForgetReturned(ctx, "threshold", ref, at)
	}
	for _, p := range d.Put {
		was := p.Config
		if rest, ok := strings.CutPrefix(was.Name, d.Name+" · "); ok {
			was.Name = m.Name + " · " + rest
		}
		cur, there := f.thresholdNow(was.ID, d.Machine)
		if !there {
			if !p.Gone {
				continue // deleted later: that is another change
			}
			if _, _, err := f.Engine.Restore(ctx, was, "", p.Created); err != nil {
				return err
			}
			continue
		}
		next, paused := cur, cur.Paused
		for _, k := range p.Changed {
			switch k {
			case "above":
				next.Above = was.Above
			case "window":
				next.Window = was.Window
			case "severity":
				next.Severity = was.Severity
				// With the other one, Farranest missed the template and made it again.
				f.ForgetReturned(ctx, "threshold", cfgRef(was), at)
			case "paused":
				paused = was.Paused
			}
		}
		if _, err := f.Engine.Update(ctx, follow(m.Name, cur, next)); err != nil {
			return err
		}
		if cur.Paused != paused {
			if _, err := f.Engine.SetPaused(ctx, cur.ID, was.Paused); err != nil {
				return err
			}
		}
	}
	for _, ref := range d.Ignore {
		review.Ignore(ctx, f.DB, "threshold", ref)
	}
	for _, id := range d.Drop {
		if _, ok := f.thresholdNow(id, d.Machine); !ok || f.Engine.NewerThan(ctx, id, at) != nil {
			continue
		}
		if err := f.Engine.Delete(ctx, id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	f.Hub.Publish("machine", map[string]any{"id": d.Machine})
	return nil
}

func thresholdName(machine string, c uptime.Config) string {
	return fmt.Sprintf("%s · %s > %g%s", machine, label(c.Metric, thresholdTarget(c)), c.Above, unit(c.Metric))
}
