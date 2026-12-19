package demo

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/review"
)

// SeedPilot fills the autopilot's journal with a believable last week
// (phase 8). The live detectors add real actions on top in the first minute.
func SeedPilot(ctx context.Context, db *sql.DB, rev *review.Store, now time.Time) {
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions`).Scan(&n)
	if n > 0 {
		return
	}
	type row struct {
		ago                                  time.Duration
		action, target, title, reason, state string
		source, result, link, note           string
		verifyAfter                          time.Duration
	}
	h := time.Hour
	d := 24 * h
	kumaGone := now.Add(-3*d - 2*h).Format("2006-01-02 15:04")
	rows := []row{
		{6*d + 3*h, "services.accept", "discovered:101", "Add \"Navidrome\" to Overview with its monitor",
			"Detected by docker (media/navidrome). Publishes 4533/tcp.", "done", "rule", "The service is on Overview with its monitor", "/", "", 2 * time.Minute},
		{6*d + 3*h - 5*time.Minute, "services.classify", "service:6", "Give Navidrome the icon 'navidrome' and the group 'Media'",
			"'Navidrome' matches navidrome", "done", "rule", "", "/", "", 0},
		{5*d + 20*h, "devices.name", "device:48:a6:b8:0e:71:30", "Name device 192.168.1.30 'Sonos Living Room'",
			"Announces itself as 'Sonos-Living-Room.local' over mDNS", "done", "rule", "", "/network/48:a6:b8:0e:71:30", "", 0},
		{5*d + 2*h, "thresholds.tune", "monitor:61", "Tune 'atlas CPU': raise the limit from 85 % to 90 %",
			"5 alerts in 7 days that lasted under 10 min and closed on their own, without anyone doing anything", "done", "rule", "No false alarms in the last 24 h", "/machines/1", "", 24 * h},
		{4*d + 7*h, "runbooks.on_alert", "incident:17", "Restart vaultwarden because of the alert on Vaultwarden",
			"'Vaultwarden' has been down since 03:12 and its container is vaultwarden", "done", "rule", "The alert closed", "/uptime/incidents", "", 5 * time.Minute},
		{3*d + 4*h, "updates.patch", "update:1:sonarr", "Update sonarr from 4.0.15 to 4.0.16",
			"Low-risk patch, released 5 days ago, within the 03:00–06:00 window", "done", "rule", "Updated and verified", "/updates/1%3Asonarr", "", time.Minute},
		{2*d + 9*h, "monitors.archive", "service:22", "Archive Uptime Kuma and its checks",
			"Docker has not listed container 'infra/uptime-kuma' since " + kumaGone + ". It is archived, not deleted: it can be unarchived", "done", "rule", "", "/settings/services", "", 0},
		{2*d + 3*h, "thresholds.tune", "monitor:63", "Tune 'tower GPU temperature': average over 10 min instead of 5",
			"4 alerts in 7 days that lasted under 10 min and closed on their own, without anyone doing anything", "undone", "rule", "kept giving 3 false alarms in 24 h", "/machines/2", "Undone by the pilot, because the verification failed", 24 * h},
		{1*d + 5*h, "devices.name", "device:a4:cf:12:3b:77:47", "Name device 192.168.1.47 'Nspanel Kitchen'",
			"Announces itself as 'nspanel-kitchen.local' over mDNS", "done", "rule", "", "/network/a4:cf:12:3b:77:47", "", 0},
		{20 * h, "services.classify", "service:31", "Give Ollama the icon 'ollama' and the group 'Local AI'",
			"'Ollama' matches ollama", "done", "rule", "", "/", "", 0},
	}
	for _, r := range rows {
		created := now.Add(-r.ago)
		applied := created.Add(2 * time.Second).UnixMilli()
		verified := created.Add(r.verifyAfter + 3*time.Second).UnixMilli()
		var note, result any
		if r.note != "" {
			note = r.note
		}
		if r.result != "" {
			result = r.result
		}
		db.ExecContext(ctx, `INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,note,created_at,applied_at,verified_at,result,link) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.action, r.target, r.title, r.reason, r.source, "auto", r.state, note, created.UnixMilli(), applied, verified, result, r.link)
	}
	// One proposal the person set to "ask": updates of databases are never
	// automatic for them, so it waits on the Overview.
	res, err := db.ExecContext(ctx, `INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,note,params,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"updates.patch", "update:1:immich-redis", "Update immich-redis from 7.4.1 to 7.4.2",
		"Low-risk Redis patch, released 4 days ago", "rule", "ask", "awaiting", "Awaiting your approval",
		`{"containerId":"1:immich-redis","tag":"7.4.2"}`, now.Add(-3*h).UnixMilli())
	if err == nil && rev != nil {
		id, _ := res.LastInsertId()
		rid := rev.NeedsApproval(ctx, "pilot", id, "Update immich-redis from 7.4.1 to 7.4.2",
			"Low-risk Redis patch, released 4 days ago. The pilot proposes it and waits for your go-ahead.",
			review.NewAction("pilot.approve", map[string]int64{"id": id}))
		db.ExecContext(ctx, `UPDATE pilot_actions SET review_id=? WHERE id=?`, rid, id)
	}
	db.ExecContext(ctx, `INSERT OR REPLACE INTO pilot_state(key,value) VALUES('last_daily',?),('last_weekly',?)`,
		now.Add(-d).Format(time.RFC3339), now.Add(-4*d).Format(time.RFC3339))
}

// PilotAI is the demo's AI for the pilot: device names from the maker.
type PilotAI struct{}

func (PilotAI) Suggest(_ context.Context, kind string, items []map[string]string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if kind != "device" {
		return out, nil
	}
	names := map[string]string{"espressif": "ESP sensor", "tuya": "Tuya plug", "shelly": "Shelly relay", "allterco": "Shelly relay",
		"sonos": "Sonos speaker", "signify": "Hue bridge", "amazon": "Amazon Echo", "google": "Google speaker", "apple": "Apple device"}
	for _, it := range items {
		v := strings.ToLower(it["vendor"])
		for k, n := range names {
			if strings.Contains(v, k) {
				if ip := it["ip"]; ip != "" {
					if i := strings.LastIndexByte(ip, '.'); i >= 0 {
						n += " " + ip[i+1:]
					}
				}
				out[it["id"]] = map[string]string{"name": n}
				break
			}
		}
	}
	return out, nil
}
