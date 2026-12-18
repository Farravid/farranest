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
	rows := []row{
		{6*d + 3*h, "services.accept", "discovered:101", "Añadir Navidrome a Inicio con su comprobación",
			"Detectado por Docker (multimedia/navidrome), publica 4533/tcp", "done", "rule", "El servicio está en Inicio con su comprobación", "/", "", 2 * time.Minute},
		{6*d + 3*h - 5*time.Minute, "services.classify", "service:14", "Poner a Navidrome icono «navidrome» y grupo «Multimedia»",
			"«Navidrome» coincide con navidrome", "done", "rule", "", "/", "", 0},
		{5*d + 20*h, "devices.name", "device:48:a6:b8:0e:71:30", "Llamar «Sonos LivingRoom» al dispositivo 192.168.1.30",
			"Se anuncia como «Sonos-LivingRoom.local» por mDNS", "done", "rule", "", "/network/48:a6:b8:0e:71:30", "", 0},
		{5*d + 2*h, "thresholds.tune", "monitor:61", "Ajustar «CPU de atlas»: subir el límite de 85 % a 90 %",
			"5 avisos en 7 días que duraron menos de 10 min y se cerraron solos, sin que nadie hiciera nada", "done", "rule", "Sin avisos falsos en las últimas 24 h", "/machines/1", "", 24 * h},
		{4*d + 7*h, "runbooks.on_alert", "incident:17", "Reiniciar vaultwarden por el aviso de Vaultwarden",
			"«Vaultwarden» está caído desde 03:12 y su contenedor es vaultwarden", "done", "rule", "El aviso se cerró", "/uptime/incidents", "", 5 * time.Minute},
		{3*d + 4*h, "updates.patch", "update:1:sonarr", "Actualizar sonarr de 4.0.15 a 4.0.16",
			"Parche de riesgo bajo, publicado hace 5 días, dentro de la ventana 03:00–06:00", "done", "rule", "Actualizado y verificado", "/updates/1%3Asonarr", "", time.Minute},
		{2*d + 9*h, "monitors.archive", "service:22", "Archivar Uptime Kuma y sus comprobaciones",
			"Docker ya no tiene el contenedor «infra/uptime-kuma» desde el martes (más de 24 h). Se archiva, no se borra: se puede desarchivar", "done", "rule", "", "/settings/services", "", 0},
		{2*d + 3*h, "thresholds.tune", "monitor:63", "Ajustar «Temperatura de la GPU de torre»: promediar 10 min en vez de 5",
			"4 avisos en 7 días que duraron menos de 10 min y se cerraron solos", "undone", "rule", "siguió dando 3 avisos falsos en 24 h", "/machines/2", "Deshecho por el piloto, porque la verificación falló", 24 * h},
		{1*d + 5*h, "devices.name", "device:a4:cf:12:3b:77:47", "Llamar «Nspanel Cocina» al dispositivo 192.168.1.47",
			"Se anuncia como «nspanel-cocina.local» por mDNS", "done", "rule", "", "/network/a4:cf:12:3b:77:47", "", 0},
		{20 * h, "services.classify", "service:31", "Poner a Ollama icono «ollama» y grupo «IA»",
			"«Ollama» coincide con ollama", "done", "rule", "", "/", "", 0},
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
	// One proposal the person set to «pedir»: updates of databases are never
	// automatic for them, so it waits in Inicio.
	res, err := db.ExecContext(ctx, `INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,note,params,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"updates.patch", "update:1:immich-redis", "Actualizar immich-redis de 7.4.1 a 7.4.2",
		"Parche de riesgo bajo de Redis, publicado hace 4 días", "rule", "ask", "awaiting", "Esperando tu aprobación",
		`{"containerId":"1:immich-redis","tag":"7.4.2"}`, now.Add(-3*h).UnixMilli())
	if err == nil && rev != nil {
		id, _ := res.LastInsertId()
		rid := rev.NeedsApproval(ctx, "pilot", id, "Actualizar immich-redis de 7.4.1 a 7.4.2",
			"Parche de riesgo bajo de Redis, publicado hace 4 días. El piloto lo propone y espera tu visto bueno.",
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
	names := map[string]string{"espressif": "Sensor ESP", "tuya": "Enchufe Tuya", "shelly": "Relé Shelly", "allterco": "Relé Shelly",
		"sonos": "Altavoz Sonos", "signify": "Puente Hue", "amazon": "Echo de Amazon", "google": "Altavoz Google", "apple": "Dispositivo Apple"}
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
