package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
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

// sweepFailedRe matches the scanner's errors for a subnet it could not sweep.
var sweepFailedRe = regexp.MustCompile(`^(?:ARP|Ping) on (\S+): `)

// failedSubnets reads the sweep's errors: the subnets whose ARP or ping sweep
// failed, or all=true when it cannot tell which one.
func failedSubnets(errs []string) (failed []netip.Prefix, all bool) {
	for _, e := range errs {
		m := sweepFailedRe.FindStringSubmatch(e)
		if m == nil {
			continue
		}
		p, err := netip.ParsePrefix(m[1])
		if err != nil {
			return nil, true
		}
		failed = append(failed, p.Masked())
	}
	return failed, false
}

// holdUnswept keeps, as they were, the devices a sweep could not have seen:
// present devices it missed on a subnet whose sweep failed keep their count
// of missed sweeps and their presence does not move this time. ok is false
// when the whole sweep is unusable (no devices, or a failure it cannot place):
// then nothing moves.
func (s *Service) holdUnswept(ctx context.Context, seq int64, res agentproto.ScanResult) (frozen map[string]bool, ok bool) {
	failed, all := failedSubnets(res.Errors)
	// An empty sweep is the scanner failing, not every device leaving.
	if all || len(res.Devices) == 0 {
		s.DB.ExecContext(ctx, `UPDATE devices SET last_scan=last_scan+1 WHERE last_scan<? AND away_since IS NULL`, seq)
		return nil, false
	}
	frozen = map[string]bool{}
	if len(failed) == 0 {
		return frozen, true
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT mac,ip FROM devices WHERE last_scan<?`, seq)
	if err != nil {
		return nil, false
	}
	type dev struct{ mac, ip string }
	var missed []dev
	for rows.Next() {
		var d dev
		if rows.Scan(&d.mac, &d.ip) == nil {
			missed = append(missed, d)
		}
	}
	rows.Close()
	for _, d := range missed {
		ip, err := netip.ParseAddr(d.ip)
		if err != nil {
			continue
		}
		for _, p := range failed {
			if p.Contains(ip) {
				frozen[d.mac] = true
				s.DB.ExecContext(ctx, `UPDATE devices SET last_scan=last_scan+1 WHERE mac=? AND away_since IS NULL`, d.mac)
				break
			}
		}
	}
	return frozen, true
}

func (s *Service) addEvent(ctx context.Context, mac string, at time.Time, kind, ip, prev string) {
	s.DB.ExecContext(ctx, `INSERT INTO device_events(mac,at,kind,ip,prev_ip) VALUES(?,?,?,?,?)`, mac, at.UnixMilli(), kind, ip, prev)
}

// presence runs after a sweep is stored: devices that missed the last two
// sweeps go away, devices seen in this one come back, and watched devices
// alert once they have been gone longer than the grace period. Devices in
// frozen (a sweep that failed on their subnet) are left as they were.
func (s *Service) presence(ctx context.Context, seq int64, cfg settings.Network, frozen map[string]bool) error {
	now := s.now()
	rows, err := s.DB.QueryContext(ctx, `SELECT mac,last_seen,last_scan,ip,watch,muted,away_since,away_alerted,back_pending FROM devices
		WHERE away_since IS NOT NULL OR back_pending IS NOT NULL OR last_scan < ?`, seq-1)
	if err != nil {
		return err
	}
	type row struct {
		mac, ip              string
		last, lastScan       int64
		watch, muted         bool
		awaySince, backAfter *int64
		alerted              bool
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.mac, &r.last, &r.lastScan, &r.ip, &r.watch, &r.muted, &r.awaySince, &r.alerted, &r.backAfter); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	maint := s.InMaintenance != nil && s.InMaintenance(now)
	grace := time.Duration(cfg.AwayMinutes) * time.Minute
	changed := func(mac string) { s.Hub.Publish("device", map[string]any{"mac": mac}) }
	for _, r := range list {
		if frozen[r.mac] {
			continue
		}
		if r.awaySince == nil && r.lastScan < seq-1 {
			// Gone since it was last seen, not since the sweep noticed it. If
			// its return is still waiting for a maintenance window, the person
			// was told it left and never that it came back: this absence needs
			// no new alert, and the stale return is dropped.
			r.alerted = r.backAfter != nil
			s.DB.ExecContext(ctx, `UPDATE devices SET away_since=?, away_alerted=?, back_pending=NULL WHERE mac=?`, r.last, r.alerted, r.mac)
			s.addEvent(ctx, r.mac, time.UnixMilli(r.last), "away", r.ip, "")
			changed(r.mac)
			r.awaySince = &r.last
		}
		switch {
		case r.awaySince != nil && r.lastScan < seq: // still away
			since := time.UnixMilli(*r.awaySince)
			if r.watch && !r.alerted && now.Sub(since) >= grace && !r.muted && !maint {
				// In a maintenance window it waits: if the device is still gone
				// when the window closes, that is news then.
				s.presenceNotice(ctx, r.mac, "away", now.Sub(since))
				s.DB.ExecContext(ctx, `UPDATE devices SET away_alerted=1 WHERE mac=?`, r.mac)
			}
		case r.awaySince != nil: // seen in this sweep after being away
			gone := time.UnixMilli(r.last).Sub(time.UnixMilli(*r.awaySince))
			var pending any
			// Only a device whose absence was announced announces its return,
			// and in a maintenance window that return waits for it to close.
			if r.watch && r.alerted && !r.muted {
				if maint {
					pending = gone.Milliseconds()
				} else {
					s.presenceNotice(ctx, r.mac, "back", gone)
				}
			}
			s.DB.ExecContext(ctx, `UPDATE devices SET away_since=NULL, away_alerted=0, back_pending=? WHERE mac=?`, pending, r.mac)
			s.addEvent(ctx, r.mac, time.UnixMilli(r.last), "back", r.ip, "")
			changed(r.mac)
		case r.backAfter != nil && !maint: // a return held by a window that has closed
			if r.watch && !r.muted {
				s.presenceNotice(ctx, r.mac, "back", time.Duration(*r.backAfter)*time.Millisecond)
			}
			s.DB.ExecContext(ctx, `UPDATE devices SET back_pending=NULL WHERE mac=?`, r.mac)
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
		n.Kind, n.Severity, n.RouteSeverity, n.Tags = "device_back", notify.SeverityInfo, notify.SeverityWarning, []string{"white_check_mark", "satellite"}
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
	// Gone since before the range: its away row may have aged out of the
	// history, but away_since still says so.
	if d.AwaySince != nil && !d.AwaySince.After(from) {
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
