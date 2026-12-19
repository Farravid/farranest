package network

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// historyKeep is how long the presence timeline keeps its rows. Older ones
// are deleted on every sweep.
const historyKeep = 90 * 24 * time.Hour

// Event is one change in a device's timeline.
type Event struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // away | back | ip
	IP     string    `json:"ip"`
	PrevIP string    `json:"prevIp"`
}

// Period is a stretch of time with the device present or away.
type Period struct {
	State string    `json:"state"` // present | away
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// Timeline is GET /devices/{mac}/timeline.
type Timeline struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Periods []Period  `json:"periods"`
	Events  []Event   `json:"events"`
}

func (s *Service) addEvent(ctx context.Context, mac string, at time.Time, kind, ip, prev string) {
	s.DB.ExecContext(ctx, `INSERT INTO device_events(mac,at,kind,ip,prev_ip) VALUES(?,?,?,?,?)`, mac, at.UnixMilli(), kind, ip, prev)
}

// presence runs after a sweep is stored: devices that missed the last two
// sweeps go away, devices seen in this one come back, and watched devices
// alert once they have been gone longer than the grace period.
func (s *Service) presence(ctx context.Context, seq int64, cfg settings.Network) error {
	now := s.now()
	rows, err := s.DB.QueryContext(ctx, `SELECT mac,last_seen,last_scan,ip,watch,muted,away_since,away_alerted FROM devices
		WHERE away_since IS NOT NULL OR last_scan < ?`, seq-1)
	if err != nil {
		return err
	}
	type row struct {
		mac, ip        string
		last, lastScan int64
		watch, muted   bool
		awaySince      *int64
		alerted        bool
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.mac, &r.last, &r.lastScan, &r.ip, &r.watch, &r.muted, &r.awaySince, &r.alerted); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	maint := s.InMaintenance != nil && s.InMaintenance(now)
	grace := time.Duration(cfg.AwayMinutes) * time.Minute
	for _, r := range list {
		switch {
		case r.awaySince == nil:
			// Gone since it was last seen, not since the sweep noticed it.
			s.DB.ExecContext(ctx, `UPDATE devices SET away_since=?, away_alerted=0 WHERE mac=?`, r.last, r.mac)
			s.addEvent(ctx, r.mac, time.UnixMilli(r.last), "away", r.ip, "")
			s.Hub.Publish("device", map[string]any{"mac": r.mac})
			r.awaySince = &r.last
			fallthrough
		case r.lastScan < seq:
			since := time.UnixMilli(*r.awaySince)
			if r.watch && !r.alerted && now.Sub(since) >= grace && !r.muted && !maint {
				// In a maintenance window it waits: if the device is still gone
				// when the window closes, that is news then.
				s.presenceNotice(ctx, r.mac, "away", now.Sub(since))
				s.DB.ExecContext(ctx, `UPDATE devices SET away_alerted=1 WHERE mac=?`, r.mac)
			}
		default: // seen in this sweep after being away
			gone := time.UnixMilli(r.last).Sub(time.UnixMilli(*r.awaySince))
			s.DB.ExecContext(ctx, `UPDATE devices SET away_since=NULL, away_alerted=0 WHERE mac=?`, r.mac)
			s.addEvent(ctx, r.mac, time.UnixMilli(r.last), "back", r.ip, "")
			s.Hub.Publish("device", map[string]any{"mac": r.mac})
			// Only a device whose absence was announced announces its return.
			if r.watch && r.alerted && !r.muted && !maint {
				s.presenceNotice(ctx, r.mac, "back", gone)
			}
		}
	}
	_, err = s.DB.ExecContext(ctx, `DELETE FROM device_events WHERE at < ?`, now.Add(-historyKeep).UnixMilli())
	return err
}

func (s *Service) presenceNotice(ctx context.Context, mac, kind string, gone time.Duration) {
	d, ok := s.Device(ctx, mac)
	if !ok {
		return
	}
	label := deviceLabel(d)
	n := notify.Notification{At: s.now(), Event: "device." + kind}
	if kind == "away" {
		n.Kind, n.Severity, n.Tags = "device_away", notify.SeverityWarning, []string{"warning", "satellite"}
		n.Title = fmt.Sprintf("'%s' left the network", label)
		n.Message = fmt.Sprintf("Not seen for %s. Last IP %s.", uptime.HumanDuration(gone), d.IP)
	} else {
		n.Kind, n.Severity, n.Tags = "device_back", notify.SeverityInfo, []string{"white_check_mark", "satellite"}
		n.Title = fmt.Sprintf("'%s' is back on the network", label)
		n.Message = fmt.Sprintf("It was away for %s. IP %s.", uptime.HumanDuration(gone), d.IP)
	}
	base := s.publicURL()
	if base != "" {
		n.Click = base + "/#/infrastructure/network/" + d.MAC
	}
	b, _ := json.Marshal(map[string]any{
		"version": 1, "event": n.Event, "at": n.At,
		"device":      d,
		"awaySeconds": int64(gone.Seconds()),
		"summary":     n.Title,
		"untrusted":   []string{"device.hostname", "device.names", "device.vendor"},
		"links": map[string]string{
			"device": base + "/api/v1/devices/" + d.MAC,
			"ui":     base + "/#/infrastructure/network/" + d.MAC,
		},
	})
	n.Webhook = &notify.WebhookEvent{ID: fmt.Sprintf("device-%s-%s-%d", kind, d.MAC, n.At.UnixMilli()), Body: b}
	s.Notify.Send(n)
	s.Audit.Record(ctx, "system", "device."+kind, "device:"+d.MAC, n.Title, nil)
}

// Timeline returns the device's present and away periods over the last days
// (1..90) and the changes in that range, newest first.
func (s *Service) Timeline(ctx context.Context, mac string, days int) (Timeline, error) {
	d, ok := s.Device(ctx, mac)
	if !ok {
		return Timeline{}, ErrNotFound
	}
	now := s.now()
	from := now.Add(-time.Duration(days) * 24 * time.Hour)
	if d.FirstSeen.After(from) {
		from = d.FirstSeen
	}
	tl := Timeline{From: from, To: now, Periods: []Period{}, Events: []Event{}}
	// The state at the start of the range is that of the last change before it.
	state := "present"
	var kind string
	if s.DB.QueryRowContext(ctx, `SELECT kind FROM device_events WHERE mac=? AND at<? AND kind<>'ip' ORDER BY at DESC, id DESC LIMIT 1`,
		d.MAC, from.UnixMilli()).Scan(&kind) == nil && kind == "away" {
		state = "away"
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT at,kind,ip,prev_ip FROM device_events WHERE mac=? AND at>=? ORDER BY at, id`, d.MAC, from.UnixMilli())
	if err != nil {
		return tl, err
	}
	defer rows.Close()
	start := from
	for rows.Next() {
		var e Event
		var at int64
		if err := rows.Scan(&at, &e.Kind, &e.IP, &e.PrevIP); err != nil {
			return tl, err
		}
		e.At = time.UnixMilli(at).UTC()
		tl.Events = append(tl.Events, e)
		next := map[string]string{"away": "away", "back": "present"}[e.Kind]
		if next == "" || next == state {
			continue
		}
		if e.At.After(start) {
			tl.Periods = append(tl.Periods, Period{State: state, Start: start, End: e.At})
		}
		state, start = next, e.At
	}
	tl.Periods = append(tl.Periods, Period{State: state, Start: start, End: now})
	for i, j := 0, len(tl.Events)-1; i < j; i, j = i+1, j-1 {
		tl.Events[i], tl.Events[j] = tl.Events[j], tl.Events[i]
	}
	return tl, rows.Err()
}
