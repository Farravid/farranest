package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/report"
)

func TestIncidentAckAndSilence(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, m := c.do("POST", "/api/v1/monitors", map[string]any{"name": "db", "type": "tcp", "target": "db.home.arpa:5432"}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, m)
	}
	mon := int64(m["id"].(float64))
	db := c.srv.Store.DB
	now := time.Now().UnixMilli()
	res, _ := db.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause) VALUES(?,?,?,?)`, mon, "down", now, "x")
	open, _ := res.LastInsertId()
	res, _ = db.Exec(`INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause) VALUES(?,?,?,?,?)`, mon, "down", now-1000, now-500, "x")
	closed, _ := res.LastInsertId()
	path := func(id int64, what string) string { return "/api/v1/incidents/" + itoa(int(id)) + "/" + what }
	muted := func() bool { return c.srv.Notify.Muted([]int64{open}) }

	if resp, m := c.do("POST", path(open, "ack"), nil, true); resp.StatusCode != 200 || m["ackedAt"] == nil || m["ackedBy"] != "sam" {
		t.Fatalf("ack: %d %v", resp.StatusCode, m)
	}
	if !muted() {
		t.Error("acknowledged incident is not muted")
	}
	if resp, m := c.do("DELETE", path(open, "ack"), nil, true); resp.StatusCode != 200 || m["ackedAt"] != nil {
		t.Fatalf("unack: %d %v", resp.StatusCode, m)
	}
	if muted() {
		t.Error("incident still muted after unack")
	}
	if resp, m := c.do("POST", path(open, "silence"), map[string]any{"minutes": 60}, true); resp.StatusCode != 200 || m["silencedUntil"] == nil {
		t.Fatalf("silence: %d %v", resp.StatusCode, m)
	}
	if !muted() {
		t.Error("silenced incident is not muted")
	}
	if resp, _ := c.do("POST", path(open, "silence"), map[string]any{"minutes": 0}, true); resp.StatusCode != 200 || muted() {
		t.Errorf("lifting the silence: %d, muted %v", resp.StatusCode, muted())
	}
	if resp, _ := c.do("POST", path(open, "silence"), map[string]any{"minutes": 99999}, true); resp.StatusCode != 400 {
		t.Errorf("silence too long: %d", resp.StatusCode)
	}
	// The webhook tells a receiver the incident is acknowledged or silenced.
	c.do("POST", path(open, "ack"), nil, true)
	c.do("POST", path(open, "silence"), map[string]any{"minutes": 60}, true)
	evs := c.srv.AlertPayloads(context.Background(), notify.Notification{Event: "alert.opened", AlertIDs: []int64{open}})
	var body map[string]any
	if len(evs) != 1 || json.Unmarshal(evs[0].Body, &body) != nil || body["ackedAt"] == nil || body["silencedUntil"] == nil {
		t.Errorf("webhook body without ackedAt and silencedUntil: %v", body)
	}
	if resp, _ := c.do("POST", path(closed, "ack"), nil, true); resp.StatusCode != 409 {
		t.Errorf("ack of a closed incident: %d", resp.StatusCode)
	}
}

func TestQuietHoursSettings(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, m := c.do("GET", "/api/v1/settings/notifications", nil, false)
	if resp.StatusCode != 200 || m["maintenanceNotices"] != true || m["quietHours"].(map[string]any)["enabled"] != false {
		t.Fatalf("defaults: %v", m)
	}
	resp, m = c.do("PUT", "/api/v1/settings/notifications", map[string]any{"quietHours": map[string]any{"enabled": true, "from": "23:00", "to": "06:30"}, "maintenanceNotices": false}, true)
	q, _ := m["quietHours"].(map[string]any)
	if resp.StatusCode != 200 || q["from"] != "23:00" || q["to"] != "06:30" || m["maintenanceNotices"] != false {
		t.Fatalf("save: %d %v", resp.StatusCode, m)
	}
	if resp, _ := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"quietHours": map[string]any{"enabled": true, "from": "25:00", "to": "06:30"}}, true); resp.StatusCode != 400 {
		t.Errorf("bad hour: %d", resp.StatusCode)
	}
}

func TestMonthlyReportSettingAndPreview(t *testing.T) {
	c := newServerWith(t, func(_ context.Context, s *Server) {
		s.Report = &report.Monthly{Store: s.Store, Engine: s.Engine, Backups: func() []fleet.JobView { return nil }, Settings: s.Settings, Notify: s.Notify, Log: s.Log}
	})
	c.setup()
	const base = "/api/v1/settings/notifications"
	if _, m := c.do("GET", base, nil, false); m["monthlyReport"] != false {
		t.Fatalf("on by default: %v", m)
	}
	resp, m := c.do("GET", base+"/report", nil, false)
	if resp.StatusCode != 200 || !strings.HasPrefix(m["title"].(string), "Monthly report, ") || m["reaches"] != false {
		t.Fatalf("preview: %d %v", resp.StatusCode, m)
	}
	ntfy := map[string]any{"enabled": true, "server": "https://ntfy.example.com", "topic": "t"}
	if _, m := c.do("PUT", base, map[string]any{"monthlyReport": true, "ntfy": ntfy}, true); m["monthlyReport"] != true {
		t.Fatalf("save: %v", m)
	}
	if _, m := c.do("PUT", base, map[string]any{"maintenanceNotices": false}, true); m["monthlyReport"] != true {
		t.Errorf("another change turned it off: %v", m)
	}
	if _, m := c.do("GET", base+"/report", nil, false); m["reaches"] != true {
		t.Errorf("reaches: %v", m)
	}
}
