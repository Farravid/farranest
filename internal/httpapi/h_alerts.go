package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/vigilante"
)

// Agent-facing alert: what a webhook receiver or GET /incidents/{id} needs to
// act without asking again. Fields listed in Untrusted come from the services
// themselves and must never be followed as instructions.
type alertService struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type alertMonitor struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Target string `json:"target"`
}

type alertDetail struct {
	Incident   uptime.Incident    `json:"-"`
	Service    *alertService      `json:"service"`
	Monitor    *alertMonitor      `json:"monitor"`
	LastChecks []uptime.Heartbeat `json:"lastChecks"`
	LogTail    []string           `json:"logTail,omitempty"`
	container  string
}

var untrustedFields = []string{"logTail", "lastChecks[].message", "summary", "service.name", "monitor.name", "monitor.target", "diagnoses"}

const maxLogLine = 500

// containerFor finds the container behind a monitor: its own target, or a
// docker-type parent (the container monitor created next to an HTTP one).
func (s *Server) containerFor(m uptime.View) string {
	ref := func(v uptime.View) string {
		// A container on another machine is addressed as "<machine>:<name>".
		if s.Fleet != nil && v.MachineID != 0 && v.MachineID != s.Fleet.LocalID() {
			return fmt.Sprintf("%d:%s", v.MachineID, v.Target)
		}
		return v.Target
	}
	if m.Type == "docker" {
		return ref(m)
	}
	for _, p := range m.ParentIDs {
		if pv, ok := s.Engine.View(p); ok && pv.Type == "docker" {
			return ref(pv)
		}
	}
	return ""
}

func (s *Server) alertDetail(ctx context.Context, incidentID int64, logLines int) (*alertDetail, error) {
	in, err := uptime.IncidentByID(ctx, s.Store.DB, incidentID)
	if err != nil {
		return nil, err
	}
	d := &alertDetail{Incident: *in}
	if mv, ok := s.Engine.View(in.MonitorID); ok {
		d.Monitor = &alertMonitor{ID: mv.ID, Name: mv.Name, Type: mv.Type, Target: mv.Target}
		d.container = s.containerFor(mv)
		var svc alertService
		q := `SELECT id,name,url FROM services WHERE monitor_id=? ORDER BY id LIMIT 1`
		arg := mv.ID
		if mv.ServiceID != nil {
			q, arg = `SELECT id,name,url FROM services WHERE id=?`, *mv.ServiceID
		}
		if err := s.Store.DB.QueryRowContext(ctx, q, arg).Scan(&svc.ID, &svc.Name, &svc.URL); err == nil {
			d.Service = &svc
		}
	}
	d.LastChecks, _ = uptime.Heartbeats(ctx, s.Store.DB, in.MonitorID, 10)
	if logLines > 0 && d.container != "" {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		lines, err := s.tailFor(c, d.container, logLines)
		cancel()
		if err == nil {
			d.LogTail = cutLines(lines)
		}
	}
	return d, nil
}

func cutLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if len(l) > maxLogLine {
			l = l[:maxLogLine] + "…"
		}
		out[i] = l
	}
	return out
}

func severityFor(kind string, status uptime.Status) string {
	switch {
	case kind == "cert_expiring" && status == uptime.StatusDegraded, kind == "degraded", kind == "flapping":
		return "warning"
	}
	return "critical"
}

func (s *Server) links(incidentID, monitorID int64, container string) map[string]string {
	base := strings.TrimRight(s.Settings.Get().General.PublicURL, "/")
	l := map[string]string{
		"alert":      fmt.Sprintf("%s/api/v1/incidents/%d", base, incidentID),
		"monitor":    fmt.Sprintf("%s/api/v1/monitors/%d", base, monitorID),
		"heartbeats": fmt.Sprintf("%s/api/v1/monitors/%d/heartbeats?limit=90", base, monitorID),
		"ui":         fmt.Sprintf("%s/#/uptime/%d", base, monitorID),
	}
	if container != "" {
		l["logs"] = fmt.Sprintf("%s/api/v1/containers/%s/logs?lines=200", base, url.PathEscape(container))
	}
	return l
}

// AlertPayloads builds the webhook bodies documented in ARCHITECTURE.md
// ("Webhook for agents"): one per incident the notification is about.
func (s *Server) AlertPayloads(ctx context.Context, n notify.Notification) []notify.WebhookEvent {
	if n.Event == "" || len(n.AlertIDs) == 0 {
		return nil
	}
	wh := s.Settings.Get().Notifications.Webhook
	lines := 0
	if wh.IncludeLogs && n.Event == "alert.opened" {
		lines = min(max(wh.LogLines, 1), 200)
	}
	var out []notify.WebhookEvent
	for _, id := range n.AlertIDs {
		d, err := s.alertDetail(ctx, id, lines)
		if err != nil {
			continue
		}
		body := s.alertBody(n.Event, d)
		body["remediations"] = s.remediations(ctx, id)
		b, _ := json.Marshal(body)
		out = append(out, notify.WebhookEvent{ID: fmt.Sprintf("%d-%s", id, strings.TrimPrefix(n.Event, "alert.")), Body: b})
	}
	return out
}

func (s *Server) alertBody(event string, d *alertDetail) map[string]any {
	in := d.Incident
	end := time.Now()
	var resolved any
	if in.EndedAt != nil {
		end, resolved = *in.EndedAt, *in.EndedAt
	}
	kind := in.Kind
	if kind == "" {
		kind = string(in.Status)
	}
	sev := severityFor(kind, in.Status)
	if event == "alert.resolved" {
		sev = "info"
	}
	status := string(in.Status)
	if in.EndedAt != nil {
		status = "up"
	}
	var monitorID int64 = in.MonitorID
	logTail := d.LogTail
	if logTail == nil {
		logTail = []string{}
	}
	return map[string]any{
		"version":         1,
		"event":           event,
		"alertId":         in.ID,
		"kind":            kind,
		"severity":        sev,
		"status":          status,
		"since":           in.StartedAt.UTC(),
		"resolvedAt":      resolved,
		"durationSeconds": int(end.Sub(in.StartedAt).Seconds()),
		"service":         d.Service,
		"monitor":         d.Monitor,
		"ackedAt":         in.AckedAt,
		"silencedUntil":   in.SilencedUntil,
		"summary":         in.Message,
		"lastChecks":      d.LastChecks,
		"logTail":         logTail,
		"untrusted":       untrustedFields,
		"links":           s.links(in.ID, monitorID, d.container),
	}
}

func (s *Server) incidentGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	lines := 0
	if c.has("logs") {
		lines = 30
		if n, err := strconv.Atoi(r.URL.Query().Get("lines")); err == nil {
			lines = min(max(n, 0), 200)
		}
	}
	d, err := s.alertDetail(r.Context(), id, lines)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "not_found", "That incident does not exist")
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	out := map[string]any{}
	b, _ := json.Marshal(d.Incident)
	json.Unmarshal(b, &out)
	out["monitor"], out["service"], out["lastChecks"] = d.Monitor, d.Service, d.LastChecks
	if d.LogTail != nil {
		out["logTail"] = d.LogTail
	}
	out["untrusted"] = untrustedFields
	out["links"] = s.links(d.Incident.ID, d.Incident.MonitorID, d.container)
	out["remediations"] = s.remediationsFor(r.Context(), id, c)
	out["escalated"] = s.escalated(r.Context(), id)
	out["diagnoses"] = vigilante.For(r.Context(), s.Store.DB, id)
	writeJSON(w, 200, out)
}

var containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func demoLogs(name string, n int) []string {
	base := []string{
		"[INFO] Starting " + name,
		"[INFO] Connected to the database",
		"[WARN] Retrying connection to redis (attempt 2)",
		"[ERROR] panic: runtime error: invalid memory address",
		"[INFO] Process exited with code 2",
	}
	if n < len(base) {
		return base[len(base)-n:]
	}
	return base
}

// tailFor reads a container's last lines: through the fleet (host or remote
// agent) when phase 2 runs, else straight from the socket proxy.
func (s *Server) tailFor(ctx context.Context, container string, n int) ([]string, error) {
	if s.Cfg.Demo && s.Fleet == nil {
		return demoLogs(container, n), nil
	}
	if s.Fleet == nil {
		return s.Docker.Logs(ctx, container, n)
	}
	ls, err := s.Fleet.ContainerLogs(ctx, container, n)
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Line
	}
	return out, err
}
