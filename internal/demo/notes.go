package demo

import (
	"context"
	"database/sql"
	"time"
)

// SeedNotes fills the memory with a note of each kind, unless there are some.
func SeedNotes(ctx context.Context, db *sql.DB, now time.Time) {
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM notes`).Scan(&n)
	if n > 0 {
		return
	}
	const d = 24 * time.Hour
	for _, r := range []struct {
		monitor, key, symptom, cause, proof, fixKey, fix, thing, checked, text, origin, state string
		ago, used                                                                             time.Duration
		uses                                                                                  int
	}{
		{"qBittorrent", "refused", "It refuses the connection", "gluetun lost the VPN and left its clients without network", "healthcheck failed: restarting VPN",
			"restart gluetun", "Restarted gluetun", "", "Farranest checked that it worked, 5 min later", "", "agent", "active", 11 * d, 2 * d, 3},
		{"Sonarr", "refused", "It refuses the connection", "gluetun lost the VPN and left its clients without network", "",
			"restart gluetun", "Restarted gluetun", "", "Farranest checked that it worked, 5 min later", "", "agent", "active", 11 * d, 0, 0},
		{"Prowlarr", "refused", "It refuses the connection", "gluetun lost the VPN and left its clients without network", "",
			"restart gluetun", "Restarted gluetun", "", "Farranest checked that it worked, 5 min later", "", "agent", "active", 30 * d, 0, 0},
		// These three add up to a learned skill: each app's own container was restarted.
		{"Jellyfin", "unhealthy", "Its healthcheck fails", "A library scan stopped answering", "",
			"restart jellyfin", "Restarted jellyfin", "container:1:jellyfin", "Farranest checked that it worked, 5 min later", "", "agent", "active", 14 * d, 0, 0},
		{"Navidrome", "unhealthy", "Its healthcheck fails", "Its database was locked", "",
			"restart navidrome", "Restarted navidrome", "container:1:navidrome", "Farranest checked that it worked, 5 min later", "", "agent", "active", 17 * d, 0, 0},
		{"Syncthing", "unhealthy", "Its healthcheck fails", "", "",
			"restart syncthing", "Restarted syncthing", "container:1:syncthing", "Farranest checked that it worked, 5 min later", "", "agent", "active", 25 * d, 0, 0},
		{"Immich", "timeout", "It does not answer in time", "Its database had no free connections", "",
			"a person did", "A person did: Restarted immich-db.service", "", "The incident ended 4 min later", "", "agent", "proposed", 26 * time.Hour, 0, 0},
		{"Radarr", "http-4xx", "It refuses the request (4xx)", "The indexer limits how often it can be asked", "",
			"restart radarr", "Restarted radarr", "container:1:radarr", "Farranest checked that it worked, 5 min later", "", "agent", "doubtful", 9 * d, 3 * time.Hour, 1},
		{"Paperless-ngx", "", "", "", "", "", "", "", "", "It takes 3 minutes to start: don't restart it again before that", "person", "active", 20 * d, 42 * time.Minute, 2},
	} {
		at := now.Add(-r.ago).UnixMilli()
		var used any
		if r.uses > 0 {
			used = now.Add(-r.used).UnixMilli()
		}
		db.ExecContext(ctx, `INSERT INTO notes(monitor_id,symptom_key,symptom,cause,proof,fix_key,fix,thing,checked,text,origin,state,incident_id,created_at,updated_at,used_at,uses)
			SELECT id,?,?,?,?,?,?,?,?,?,?,?,CASE WHEN ?='person' THEN NULL ELSE (SELECT max(i.id) FROM incidents i WHERE i.monitor_id=m.id) END,?,?,?,?
			FROM monitors m WHERE json_extract(config,'$.name')=? AND deleted_at IS NULL LIMIT 1`,
			r.key, r.symptom, r.cause, r.proof, r.fixKey, r.fix, r.thing, r.checked, r.text, r.origin, r.state, r.origin, at, at, used, r.uses, r.monitor)
	}
}
