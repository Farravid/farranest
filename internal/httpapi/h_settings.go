package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/widgets"
)

// publicSettings strips sealed secrets and replaces them with hasX flags.
func publicSettings(a settings.All) map[string]any {
	return map[string]any{
		"general": a.General,
		"airgap":  a.Airgap,
		"weather": a.Weather,
		"ai": map[string]any{
			"enabled": a.AI.Enabled, "default": nilIfEmpty(a.AI.Default), "connections": publicConns(a.AI),
			"source": nilIfEmpty(a.AI.Source), "autoFrom": nilIfEmpty(a.AI.AutoFrom),
		},
		"auth": map[string]any{
			"oidc":  map[string]any{"enabled": a.Auth.OIDC.Enabled, "issuer": a.Auth.OIDC.Issuer, "clientId": a.Auth.OIDC.ClientID, "hasSecret": a.Auth.OIDC.Secret != ""},
			"proxy": a.Auth.Proxy,
		},
		"docker":  a.Docker,
		"network": a.Network,
	}
}

func publicNotifications(s *settings.Service, n settings.Notifications) map[string]any {
	return map[string]any{
		"ntfy":      map[string]any{"enabled": n.Ntfy.Enabled, "server": n.Ntfy.Server, "topic": n.Ntfy.Topic, "hasToken": n.Ntfy.Token != "", "clickBaseUrl": n.Ntfy.ClickBaseURL},
		"webhook":   map[string]any{"enabled": n.Webhook.Enabled, "url": n.Webhook.URL, "hasSecret": n.Webhook.Secret != "", "includeLogs": n.Webhook.IncludeLogs, "logLines": n.Webhook.LogLines},
		"heartbeat": n.Heartbeat,
		"shoutrrr":  publicShoutrrr(s, n.Shoutrrr),
	}
}

// publicShoutrrr never returns the URL, only the service name it points to.
func publicShoutrrr(s *settings.Service, list []settings.ShoutrrrConf) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "enabled": c.Enabled, "scheme": notify.ShoutrrrScheme(s.Reveal(c.URL))})
	}
	return out
}

func (s *Server) settingsGet(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, publicSettings(s.Settings.Get()))
}

// sealInto updates a sealed field: nil keeps it, "" clears it, anything else replaces it.
func (s *Server) sealInto(dst *string, v *string) error {
	if v == nil {
		return nil
	}
	sealed, err := s.Settings.Seal(*v)
	if err != nil {
		return err
	}
	*dst = sealed
	return nil
}

// keepSecret refuses to send a stored secret to another server: whoever can
// edit the address would get the token without ever having seen it. Same
// rule as registry credentials, which only keep a password for the same host.
func keepSecret(sealed string, given *string, oldURL, newURL, what, secret string) error {
	if given != nil || sealed == "" || strings.TrimSpace(newURL) == "" || origin(oldURL) == origin(newURL) {
		return nil
	}
	return &fieldErr{"secret_needed", "Has cambiado la dirección de " + what + ": vuelve a escribir " + secret + " (Farranest no envía el guardado a otro servidor)"}
}

// origin is scheme://host:port, lower case: http and https count as different
// destinations because the token would travel in clear.
func origin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func httpURL(u string, allowEmpty bool) bool {
	if u == "" {
		return allowEmpty
	}
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "http" || p.Scheme == "https") && p.Host != ""
}

var sectionNames = map[string]string{
	"general": "Ajustes generales", "weather": "Widget del tiempo",
	"ai": "Asistente de IA", "auth": "Inicio de sesión", "docker": "Conexión con Docker", "airgap": "Modo aislado",
}

func (s *Server) settingsPut(w http.ResponseWriter, r *http.Request, c *req) {
	section := r.PathValue("section")
	label, ok := sectionNames[section]
	if !ok {
		writeErr(w, 404, "unknown_section", "Sección de ajustes desconocida")
		return
	}
	var raw json.RawMessage
	if !decode(w, r, &raw) {
		return
	}
	bad := func(code, msg string) error { return &fieldErr{code, msg} }
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error {
		switch section {
		case "general":
			if err := json.Unmarshal(raw, &a.General); err != nil {
				return err
			}
			a.General.PublicURL = strings.TrimRight(strings.TrimSpace(a.General.PublicURL), "/")
			if !httpURL(a.General.PublicURL, true) {
				return bad("invalid_url", "La URL pública debe empezar por http:// o https://")
			}
			if t := a.General.SelfCheckTarget; t != "" {
				if _, _, err := net.SplitHostPort(t); err != nil {
					return bad("invalid_target", "El destino de control tiene la forma host:puerto")
				}
			}
		case "weather":
			if err := json.Unmarshal(raw, &a.Weather); err != nil {
				return err
			}
			if a.Weather.Latitude < -90 || a.Weather.Latitude > 90 || a.Weather.Longitude < -180 || a.Weather.Longitude > 180 {
				return bad("invalid_coordinates", "Las coordenadas no son válidas")
			}
			if a.Weather.Units != "imperial" {
				a.Weather.Units = "metric"
			}
		case "ai":
			// The connections have their own routes (h_aiconns.go).
			var in struct {
				Enabled *bool   `json:"enabled"`
				Default *string `json:"default"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			if in.Enabled != nil {
				a.AI.Enabled = *in.Enabled
			}
			if in.Default != nil {
				if _, ok := a.AI.Conn(*in.Default); !ok {
					return bad("unknown_connection", "No hay ninguna conexión de IA con ese id")
				}
				a.AI.Default = *in.Default
			}
			a.AI.Source, a.AI.AutoFrom = "person", ""
		case "auth":
			var in struct {
				OIDC *struct {
					Enabled  bool    `json:"enabled"`
					Issuer   string  `json:"issuer"`
					ClientID string  `json:"clientId"`
					Secret   *string `json:"secret"`
				} `json:"oidc"`
				Proxy *settings.Proxy `json:"proxy"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			if in.OIDC != nil {
				if in.OIDC.Enabled && (!httpURL(in.OIDC.Issuer, false) || in.OIDC.ClientID == "") {
					return bad("invalid_oidc", "OIDC necesita el emisor (URL) y el client ID")
				}
				if err := keepSecret(a.Auth.OIDC.Secret, in.OIDC.Secret, a.Auth.OIDC.Issuer, in.OIDC.Issuer, "OIDC", "el secreto del cliente"); err != nil {
					return err
				}
				a.Auth.OIDC.Enabled, a.Auth.OIDC.Issuer, a.Auth.OIDC.ClientID = in.OIDC.Enabled, in.OIDC.Issuer, in.OIDC.ClientID
				if err := s.sealInto(&a.Auth.OIDC.Secret, in.OIDC.Secret); err != nil {
					return err
				}
			}
			if in.Proxy != nil {
				if in.Proxy.Enabled && (net.ParseIP(in.Proxy.TrustedIP) == nil || in.Proxy.Header == "") {
					return bad("invalid_proxy", "La cabecera de confianza necesita la IP exacta del proxy y el nombre de la cabecera")
				}
				a.Auth.Proxy = *in.Proxy
			}
		case "docker":
			if err := json.Unmarshal(raw, &a.Docker); err != nil {
				return err
			}
			e := a.Docker.Endpoint
			if !strings.HasPrefix(e, "tcp://") && !strings.HasPrefix(e, "unix://") && !httpURL(e, false) {
				return bad("invalid_endpoint", "La dirección de Docker tiene la forma tcp://socket-proxy:2375")
			}
			a.Discovery.Docker.Endpoint = e
		case "airgap":
			var in struct {
				Enabled bool `json:"enabled"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			a.Airgap = in.Enabled
		}
		return nil
	})
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	if err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "settings."+section, "settings:"+section, label+": cambios guardados", audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": section})
	writeJSON(w, 200, publicSettings(s.Settings.Get()))
}

type fieldErr struct{ code, msg string }

func (e *fieldErr) Error() string { return e.code }

func (s *Server) notificationsGet(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, publicNotifications(s.Settings, s.Settings.Get().Notifications))
}

func (s *Server) notificationsPut(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Ntfy *struct {
			Enabled      bool    `json:"enabled"`
			Server       string  `json:"server"`
			Topic        string  `json:"topic"`
			Token        *string `json:"token"`
			ClickBaseURL string  `json:"clickBaseUrl"`
		} `json:"ntfy"`
		Webhook *struct {
			Enabled     bool    `json:"enabled"`
			URL         string  `json:"url"`
			Secret      *string `json:"secret"`
			IncludeLogs *bool   `json:"includeLogs"`
			LogLines    *int    `json:"logLines"`
		} `json:"webhook"`
		Heartbeat *settings.Heartbeat `json:"heartbeat"`
		// The list replaces the stored one; an entry with an id and no url keeps its URL.
		Shoutrrr *[]struct {
			ID      string  `json:"id"`
			Name    string  `json:"name"`
			URL     *string `json:"url"`
			Enabled bool    `json:"enabled"`
		} `json:"shoutrrr"`
	}
	if !decode(w, r, &in) {
		return
	}
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error {
		n := &a.Notifications
		if in.Ntfy != nil {
			srv := strings.TrimRight(strings.TrimSpace(in.Ntfy.Server), "/")
			if srv == "" {
				srv = "https://ntfy.sh"
			}
			if !httpURL(srv, false) || (in.Ntfy.Enabled && strings.TrimSpace(in.Ntfy.Topic) == "") || !httpURL(in.Ntfy.ClickBaseURL, true) {
				return &fieldErr{"invalid_ntfy", "ntfy necesita la dirección del servidor y un tema"}
			}
			if err := keepSecret(n.Ntfy.Token, in.Ntfy.Token, n.Ntfy.Server, srv, "ntfy", "el token"); err != nil {
				return err
			}
			n.Ntfy.Enabled, n.Ntfy.Server, n.Ntfy.Topic, n.Ntfy.ClickBaseURL = in.Ntfy.Enabled, srv, strings.TrimSpace(in.Ntfy.Topic), in.Ntfy.ClickBaseURL
			if err := s.sealInto(&n.Ntfy.Token, in.Ntfy.Token); err != nil {
				return err
			}
		}
		if in.Webhook != nil {
			if !httpURL(in.Webhook.URL, !in.Webhook.Enabled) {
				return &fieldErr{"invalid_webhook", "El webhook necesita una URL http:// o https://"}
			}
			if err := keepSecret(n.Webhook.Secret, in.Webhook.Secret, n.Webhook.URL, in.Webhook.URL, "el webhook", "el secreto"); err != nil {
				return err
			}
			n.Webhook.Enabled, n.Webhook.URL = in.Webhook.Enabled, in.Webhook.URL
			if in.Webhook.IncludeLogs != nil {
				n.Webhook.IncludeLogs = *in.Webhook.IncludeLogs
			}
			if in.Webhook.LogLines != nil {
				n.Webhook.LogLines = min(max(*in.Webhook.LogLines, 1), 200)
			}
			if err := s.sealInto(&n.Webhook.Secret, in.Webhook.Secret); err != nil {
				return err
			}
		}
		if in.Heartbeat != nil {
			if !httpURL(in.Heartbeat.URL, !in.Heartbeat.Enabled) {
				return &fieldErr{"invalid_heartbeat", "El latido necesita una URL http:// o https://"}
			}
			if in.Heartbeat.Interval < 30 {
				in.Heartbeat.Interval = 60
			}
			n.Heartbeat = *in.Heartbeat
		}
		if in.Shoutrrr != nil {
			old := map[string]settings.ShoutrrrConf{}
			for _, c := range n.Shoutrrr {
				old[c.ID] = c
			}
			var next []settings.ShoutrrrConf
			for _, e := range *in.Shoutrrr {
				c, known := old[e.ID]
				c.Name, c.Enabled = strings.TrimSpace(e.Name), e.Enabled
				if !known {
					c.ID = newShoutrrrID()
				}
				if c.Name == "" {
					return &fieldErr{"invalid_shoutrrr", "Pon un nombre al canal"}
				}
				if e.URL != nil || !known {
					raw := ""
					if e.URL != nil {
						raw = strings.TrimSpace(*e.URL)
					}
					if err := notify.ValidateShoutrrrURL(raw); err != nil {
						return &fieldErr{"invalid_shoutrrr", "La URL de " + c.Name + " no es válida: " + err.Error()}
					}
					if err := s.sealInto(&c.URL, &raw); err != nil {
						return err
					}
				}
				next = append(next, c)
			}
			n.Shoutrrr = next
		}
		return nil
	})
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.notifications", "settings:notifications", "Avisos: cambios guardados", audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "notifications"})
	writeJSON(w, 200, publicNotifications(s.Settings, s.Settings.Get().Notifications))
}

func (s *Server) notificationsTest(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Channel string `json:"channel"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Channel != "ntfy" && in.Channel != "webhook" && !strings.HasPrefix(in.Channel, "shoutrrr:") {
		writeErr(w, 400, "invalid_channel", "Canal desconocido")
		return
	}
	if err := s.Notify.Test(r.Context(), in.Channel); err != nil {
		if err.Error() == "not_configured" {
			writeErr(w, 400, "not_configured", "Guarda primero la configuración de este canal")
			return
		}
		writeErr(w, 502, "send_failed", "No se pudo enviar: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"sent": true})
}

func (s *Server) providersPut(w http.ResponseWriter, r *http.Request, c *req) {
	kind := r.PathValue("kind")
	var in struct {
		Enabled  bool    `json:"enabled"`
		Endpoint string  `json:"endpoint"`
		User     *string `json:"user"`
		Secret   *string `json:"secret"` // nil keeps it, "" clears it
	}
	if !decode(w, r, &in) {
		return
	}
	isProxy := slices.Contains(proxy.Kinds, proxy.Kind(kind))
	if !isProxy && kind != "docker" && kind != "systemd" {
		writeErr(w, 400, "unknown_provider", "Proveedor desconocido")
		return
	}
	// A person's choice wins over auto-enabling file-based providers.
	if in.Enabled {
		s.Store.DB.ExecContext(r.Context(), `DELETE FROM ignored WHERE resource='provider' AND ref=?`, kind)
	} else {
		review.Ignore(r.Context(), s.Store.DB, "provider", kind)
	}
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error {
		if isProxy {
			return s.putProxy(&a.Discovery, proxy.Kind(kind), in.Enabled, strings.TrimSpace(in.Endpoint), in.User, in.Secret)
		}
		dst := &a.Discovery.Docker
		if kind == "systemd" {
			dst = &a.Discovery.Systemd
		}
		if in.Endpoint == "" {
			in.Endpoint = dst.Endpoint
		}
		*dst = settings.ProviderConf{Enabled: in.Enabled, Endpoint: in.Endpoint}
		if kind == "docker" {
			a.Docker.Endpoint = in.Endpoint
		}
		return nil
	})
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "discovery.provider", "provider:"+kind, "Descubrimiento con "+kind+": cambios guardados", audit.NewUndo("settings.restore", prev))
	s.Discovery.Trigger()
	writeJSON(w, 200, s.Discovery.Status())
}

// putProxy saves one proxy's settings; there is at most one entry per kind.
func (s *Server) putProxy(d *settings.Discovery, kind proxy.Kind, enabled bool, endpoint string, user, secret *string) error {
	cur := d.Proxy(string(kind))
	if endpoint == "" {
		endpoint = cur.Endpoint
	}
	if (kind == proxy.TraefikAPI || kind == proxy.NPM) && !httpURL(endpoint, !enabled) {
		return &fieldErr{"invalid_endpoint", "Este proxy necesita una dirección http:// o https://"}
	}
	if err := keepSecret(cur.Secret, secret, cur.Endpoint, endpoint, string(kind), "la contraseña"); err != nil {
		return err
	}
	next := settings.ProxyConf{Kind: string(kind), Enabled: enabled, Endpoint: endpoint, User: cur.User}
	next.Secret = cur.Secret
	if user != nil {
		next.User = strings.TrimSpace(*user)
	}
	if err := s.sealInto(&next.Secret, secret); err != nil {
		return err
	}
	out := []settings.ProxyConf{}
	for _, p := range d.Proxies {
		if p.Kind != string(kind) {
			out = append(out, p)
		}
	}
	d.Proxies = append(out, next)
	return nil
}

func (s *Server) outboundList(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Out.List())
}

func (s *Server) widgetWeather(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Weather.Get(r.Context()))
}

func (s *Server) widgetMachines(w http.ResponseWriter, r *http.Request, c *req) {
	if s.Fleet == nil {
		writeJSON(w, 200, s.Machines.Get())
		return
	}
	out := widgets.MachinesData{Available: true, Machines: []widgets.Machine{}}
	for _, m := range s.Fleet.Machines() {
		if m.Status == "pending" {
			continue
		}
		wm := widgets.Machine{ID: m.ID, Name: m.Name, Status: m.Status, CPUSeries: m.Series.CPU}
		if m.CPU.Pct != nil {
			wm.CPU = *m.CPU.Pct
		}
		if m.Mem.Pct != nil {
			wm.Mem = *m.Mem.Pct
		}
		for _, d := range m.Disks {
			wm.Disk = max(wm.Disk, d.Pct)
		}
		out.Machines = append(out.Machines, wm)
	}
	writeJSON(w, 200, out)
}

func (s *Server) auditList(w http.ResponseWriter, r *http.Request, c *req) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	out, err := s.Audit.List(r.Context(), limit, before)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) auditUndo(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	err := s.Audit.Undo(r.Context(), id, c.actor())
	switch {
	case errors.Is(err, audit.ErrNotUndoable):
		writeErr(w, 409, "not_undoable", "Esta acción no se puede deshacer o ya se deshizo")
	case errors.Is(err, audit.ErrSuperseded):
		writeErr(w, 409, "superseded", "Hay cambios de ajustes más recientes: deshaz primero el último, de uno en uno")
	case err != nil:
		writeErr(w, 400, "undo_failed", "No se pudo deshacer: "+err.Error())
	default:
		s.Hub.Publish("services", map[string]any{})
		w.WriteHeader(204)
	}
}

// registerUndo teaches the audit log how to reverse each kind of change.
func (s *Server) registerUndo() {
	db := s.Store.DB
	s.Audit.Handle("service.remove", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID        int64  `json:"id"`
			MonitorID *int64 `json:"monitorId"`
		}
		json.Unmarshal(data, &d)
		if d.MonitorID != nil {
			s.Engine.Delete(ctx, *d.MonitorID)
		}
		_, err := db.ExecContext(ctx, `DELETE FROM services WHERE id=?`, d.ID)
		return err
	})
	s.Audit.Handle("service.restore", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			Service serviceRow   `json:"service"`
			Monitor *monitorSnap `json:"monitor"`
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		if d.Monitor != nil {
			if err := s.Engine.Restore(ctx, d.Monitor.Config, d.Monitor.Token); err != nil {
				return err
			}
		}
		_, err := s.saveService(ctx, &d.Service)
		if d.Service.Source != "manual" {
			db.ExecContext(ctx, `UPDATE discovered SET state='accepted' WHERE source=? AND source_ref=?`, d.Service.Source, d.Service.SourceRef)
		}
		return err
	})
	for kind, archived := range map[string]bool{"service.archive": true, "service.unarchive": false} {
		s.Audit.Handle(kind, func(ctx context.Context, data json.RawMessage) error {
			var d struct {
				ID int64 `json:"id"`
			}
			json.Unmarshal(data, &d)
			_, err := s.setServiceArchived(ctx, d.ID, archived)
			return err
		})
	}
	s.Audit.Handle("discovered.revert", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			DiscoveredID int64   `json:"discoveredId"`
			ServiceID    int64   `json:"serviceId"`
			MonitorID    *int64  `json:"monitorId"` // entries written before monitorIds existed
			MonitorIDs   []int64 `json:"monitorIds"`
		}
		json.Unmarshal(data, &d)
		if d.MonitorID != nil {
			d.MonitorIDs = append(d.MonitorIDs, *d.MonitorID)
		}
		for i := len(d.MonitorIDs) - 1; i >= 0; i-- {
			s.Engine.Delete(ctx, d.MonitorIDs[i])
		}
		db.ExecContext(ctx, `DELETE FROM services WHERE id=?`, d.ServiceID)
		_, err := db.ExecContext(ctx, `UPDATE discovered SET state='pending' WHERE id=?`, d.DiscoveredID)
		s.Hub.Publish("discovered", map[string]int64{"id": d.DiscoveredID})
		return err
	})
	s.Audit.Handle("discovered.pending", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(data, &d)
		_, err := db.ExecContext(ctx, `UPDATE discovered SET state='pending' WHERE id=?`, d.ID)
		s.Hub.Publish("discovered", map[string]int64{"id": d.ID})
		return err
	})
	s.Audit.Handle("monitor.remove", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(data, &d)
		return s.Engine.Delete(ctx, d.ID)
	})
	s.Audit.Handle("monitor.restore", func(ctx context.Context, data json.RawMessage) error {
		var d monitorSnap
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		if err := s.Engine.Restore(ctx, d.Config, d.Token); err != nil {
			return err
		}
		if d.Config.ServiceID != nil {
			db.ExecContext(ctx, `UPDATE services SET monitor_id=? WHERE id=? AND monitor_id IS NULL`, d.Config.ID, *d.Config.ServiceID)
		}
		return nil
	})
	s.Audit.Handle("maintenance.remove", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(data, &d)
		_, err := s.Engine.CloseWindow(ctx, d.ID)
		return err
	})
	s.Audit.Handle("maintenance.restore", func(ctx context.Context, data json.RawMessage) error {
		return s.restoreWindow(ctx, data)
	})
	s.Audit.HandleLatest("settings.restore", func(ctx context.Context, data json.RawMessage) error {
		var a settings.All
		if err := json.Unmarshal(data, &a); err != nil {
			return err
		}
		return s.Settings.Replace(ctx, a)
	})
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func newShoutrrrID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}
