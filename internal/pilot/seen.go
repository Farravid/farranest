package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/farravid/farranest/internal/pilotgate"
)

// seen is what an action's resource was like when a person was asked about it.
// What the action checks by itself when it runs (that an update is still the
// last one, a monitor's address) is not here.
type seen struct {
	// What is the image, the version of the script or the node.
	What     string `json:"what"`
	Up       bool   `json:"up"`
	Since    string `json:"since,omitempty"`
	Restarts int    `json:"restarts,omitempty"`
	// Unread: it could not be read, so there is nothing to compare by yet.
	Unread bool `json:"unread,omitempty"`
}

// ErrChanged is the result of a prepared action whose resource is no longer as
// it was.
var ErrChanged = errors.New("it changed since this was prepared, so nothing was done")

// errUnread asks the person who approves to look and decide again.
var errUnread = NotNow{Msg: "When this was prepared, its state could not be read, so nothing was done: it may have changed since. Farranest has read it now. Look at how it is and, if it is still needed, approve it again"}

// changed: starting again on its own (a crash loop, which its restart count
// shows) is the failure the action is for, not a change.
func (s seen) changed(now seen) bool {
	return s.What != now.What || s.Up != now.Up || s.Since != now.Since && now.Restarts <= s.Restarts
}

// look reads the resource of an action as it is now; nil when there is nothing
// to compare it by.
func (p *Pilot) look(ctx context.Context, r pilotgate.Request) (*seen, error) {
	var in runbookParams
	if len(r.Params) == 0 || json.Unmarshal(r.Params, &in) != nil {
		return nil, nil
	}
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	switch {
	case in.TaskID != 0:
		var t struct {
			Version int  `json:"version"`
			Enabled bool `json:"enabled"`
		}
		if err := p.read(ctx, fmt.Sprintf("/api/v1/tasks/%d", in.TaskID), &t); err != nil {
			return nil, err
		}
		return &seen{What: fmt.Sprintf("v%d", t.Version), Up: t.Enabled}, nil
	case in.Unit != "":
		var units []struct {
			Name, ActiveState string
			Since             *string
			Restarts          int
		}
		if err := p.read(ctx, fmt.Sprintf("/api/v1/machines/%d/units", in.MachineID), &units); err != nil {
			return nil, err
		}
		for _, u := range units {
			if u.Name == in.Unit {
				up := slices.Contains([]string{"active", "activating", "reloading"}, u.ActiveState)
				return &seen{What: u.Name, Up: up, Since: str(u.Since), Restarts: u.Restarts}, nil
			}
		}
		return &seen{}, nil
	case in.Guest != "":
		var pve struct {
			Guests []struct{ Ref, Node, Status string }
		}
		if err := p.read(ctx, "/api/v1/proxmox", &pve); err != nil {
			return nil, err
		}
		for _, g := range pve.Guests {
			if g.Ref == in.Guest {
				return &seen{What: g.Node, Up: g.Status == "running"}, nil
			}
		}
		return &seen{}, nil
	}
	id := containerOf(r)
	if id == "" && in.RunbookID != "" {
		id = in.Target
	}
	if id == "" {
		return nil, nil
	}
	var cts []struct {
		ID, Image, State string
		StartedAt        *string
		RestartCount     int
	}
	if err := p.read(ctx, "/api/v1/containers", &cts); err != nil {
		return nil, err
	}
	for _, c := range cts {
		if c.ID == id {
			return &seen{What: c.Image, Up: c.State == "running" || c.State == "restarting", Since: str(c.StartedAt), Restarts: c.RestartCount}, nil
		}
	}
	return &seen{}, nil
}

// remember keeps what a waiting action's resource is like, or that look failed.
func (p *Pilot) remember(ctx context.Context, id int64, s *seen, err error) {
	if err != nil {
		s = &seen{Unread: true}
	}
	if s == nil {
		return
	}
	b, _ := json.Marshal(s)
	p.DB.ExecContext(ctx, `UPDATE pilot_actions SET seen=? WHERE id=?`, string(b), id)
}

// unchanged says whether an action's resource is still as the person who approves
// it was told.
func (p *Pilot) unchanged(ctx context.Context, a *Action) (bool, error) {
	var raw string
	var was seen
	p.DB.QueryRowContext(ctx, `SELECT seen FROM pilot_actions WHERE id=?`, a.ID).Scan(&raw)
	if raw == "" || json.Unmarshal([]byte(raw), &was) != nil {
		return true, nil
	}
	now, err := p.look(ctx, a.request())
	if now == nil && err == nil {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("could not check that it is still as it was: %w", err)
	}
	if was.Unread {
		p.remember(ctx, a.ID, now, nil)
		return false, errUnread
	}
	// An update replaces the container: that it started again meanwhile is no reason to ask twice.
	if a.Action == pilotgate.UpdatesPatch {
		was.Since, now.Since = "", ""
	}
	return !was.changed(*now), nil
}

func (a *Action) request() pilotgate.Request {
	return pilotgate.Request{Action: a.Action, Target: a.Target, Title: a.Title, Reason: a.Reason, Source: a.Source, Params: a.Params}
}
