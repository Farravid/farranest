package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/newversion"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/widgets"
)

// publicSettings strips sealed secrets and replaces them with hasX flags.
func publicSettings(a settings.All) map[string]any {
	return map[string]any{
		"general":      a.General,
		"airgap":       a.Airgap,
		"versionCheck": a.VersionCheck,
		"weather":      a.Weather,
		"ai": map[string]any{
			"enabled": a.AI.Enabled, "default": nilIfEmpty(a.AI.Default), "connections": publicConns(a.AI),
			"source": nilIfEmpty(a.AI.Source), "autoFrom": nilIfEmpty(a.AI.AutoFrom),
		},
		"auth": map[string]any{
			"oidc":  map[string]any{"enabled": a.Auth.OIDC.Enabled, "issuer": a.Auth.OIDC.Issuer, "clientId": a.Auth.OIDC.ClientID, "createAccounts": !a.Auth.OIDC.KnownOnly, "hasSecret": a.Auth.OIDC.Secret != ""},
			"proxy": map[string]any{"enabled": a.Auth.Proxy.Enabled, "header": a.Auth.Proxy.Header, "trustedIp": a.Auth.Proxy.TrustedIP, "sameHost": proxyOnSameHost(a.Auth.Proxy.TrustedIP), "hasSecret": a.Auth.Proxy.Secret != ""},
		},
		"docker":     a.Docker,
		"network":    a.Network,
		"metrics":    a.Metrics,
		"selfBackup": a.SelfBackup,
		"proxmox":    publicProxmox(a.Proxmox),
	}
}

// proxyOnSameHost says whether the trusted IP is this host: loopback, or, in a
// container, the default gateway (Docker's bridge), which is where connections
// from the host arrive. Then any local process can send the header as well.
func proxyOnSameHost(ip string) bool {
	p := net.ParseIP(ip)
	if p == nil {
		return false
	}
	gw := uptime.DefaultGateway()
	return p.IsLoopback() || gw != nil && gw.Equal(p)
}

// validProxySecret accepts a value that survives an HTTP header and that a
// local process cannot guess: nothing limits its attempts.
func validProxySecret(v string) bool {
	return len(v) >= 32 && !strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r > '~' })
}

func publicNotifications(s *settings.Service, n settings.Notifications) map[string]any {
	return map[string]any{
		"ntfy":       map[string]any{"enabled": n.Ntfy.Enabled, "server": n.Ntfy.Server, "topic": n.Ntfy.Topic, "hasToken": n.Ntfy.Token != "", "clickBaseUrl": n.Ntfy.ClickBaseURL, "minSeverity": n.Ntfy.MinSeverity, "titleTemplate": n.Ntfy.TitleTemplate, "bodyTemplate": n.Ntfy.BodyTemplate},
		"webhook":    map[string]any{"enabled": n.Webhook.Enabled, "url": n.Webhook.URL, "hasSecret": n.Webhook.Secret != "", "includeLogs": n.Webhook.IncludeLogs, "logLines": n.Webhook.LogLines, "minSeverity": n.Webhook.MinSeverity},
		"heartbeat":  n.Heartbeat,
		"quietHours": n.Quiet, "maintenanceNotices": n.MaintenanceNotices, "monthlyReport": n.MonthlyReport,
		"shoutrrr": publicShoutrrr(s, n.Shoutrrr),
		"managed":  s.Managed(),
	}
}

// publicShoutrrr never returns the URL, only the service name it points to.
func publicShoutrrr(s *settings.Service, list []settings.ShoutrrrConf) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "enabled": c.Enabled, "scheme": notify.ShoutrrrScheme(s.Reveal(settings.FieldShoutrrrURL, c.URL)),
			"minSeverity": c.MinSeverity, "titleTemplate": c.TitleTemplate, "bodyTemplate": c.BodyTemplate})
	}
	return out
}

func (s *Server) settingsGet(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, publicSettings(s.Settings.Get()))
}

// sealInto updates a sealed field: nil keeps it, "" clears it, anything else replaces it.
func (s *Server) sealInto(field string, dst *string, v *string) error {
	if v == nil {
		return nil
	}
	sealed, err := s.Settings.Seal(field, *v)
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
	return &fieldErr{"secret_needed", fmt.Sprintf("You changed the address of %s: enter %s again (Farranest does not send the saved one to another server)", what, secret)}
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

var sectionSaved = map[string]string{
	"general": "General settings: changes saved", "weather": "Weather settings: changes saved",
	"ai": "AI assistant: changes saved", "auth": "Sign-in: changes saved", "docker": "Docker connection: changes saved", "airgap": "Airgap mode: changes saved", "versioncheck": "New-version check: changes saved",
	"metrics":    "Prometheus endpoint: changes saved",
	"selfbackup": "Automatic copies of Farranest: changes saved",
}

func (s *Server) settingsPut(w http.ResponseWriter, r *http.Request, c *req) {
	section := r.PathValue("section")
	saved, ok := sectionSaved[section]
	if !ok {
		writeErr(w, 404, "unknown_section", "Unknown settings section")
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
				return bad("invalid_url", "The public URL must start with http:// or https://")
			}
			if t := a.General.SelfCheckTarget; t != "" {
				if _, _, err := net.SplitHostPort(t); err != nil {
					return bad("invalid_target", "The control target looks like host:port")
				}
			}
		case "weather":
			if err := json.Unmarshal(raw, &a.Weather); err != nil {
				return err
			}
			if a.Weather.Latitude < -90 || a.Weather.Latitude > 90 || a.Weather.Longitude < -180 || a.Weather.Longitude > 180 {
				return bad("invalid_coordinates", "The coordinates are not valid")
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
					return bad("unknown_connection", "No AI connection has that id")
				}
				a.AI.Default = *in.Default
			}
			a.AI.Source, a.AI.AutoFrom = "person", ""
		case "auth":
			var in struct {
				OIDC *struct {
					Enabled  bool   `json:"enabled"`
					Issuer   string `json:"issuer"`
					ClientID string `json:"clientId"`
					// Absent keeps the saved value: a client from before
					// the field must not turn it on or off.
					CreateAccounts *bool   `json:"createAccounts"`
					Secret         *string `json:"secret"`
				} `json:"oidc"`
				Proxy *struct {
					Enabled   bool    `json:"enabled"`
					Header    string  `json:"header"`
					TrustedIP string  `json:"trustedIp"`
					Secret    *string `json:"secret"`
				} `json:"proxy"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			if in.OIDC != nil {
				if in.OIDC.Enabled && (!httpURL(in.OIDC.Issuer, false) || in.OIDC.ClientID == "") {
					return bad("invalid_oidc", "OIDC needs the issuer (URL) and the client ID")
				}
				if err := keepSecret(a.Auth.OIDC.Secret, in.OIDC.Secret, a.Auth.OIDC.Issuer, in.OIDC.Issuer, "OIDC", "the client secret"); err != nil {
					return err
				}
				a.Auth.OIDC.Enabled, a.Auth.OIDC.Issuer, a.Auth.OIDC.ClientID = in.OIDC.Enabled, in.OIDC.Issuer, in.OIDC.ClientID
				if v := in.OIDC.CreateAccounts; v != nil {
					a.Auth.OIDC.KnownOnly = !*v
				}
				if err := s.sealInto(settings.FieldOIDCSecret, &a.Auth.OIDC.Secret, in.OIDC.Secret); err != nil {
					return err
				}
			}
			if in.Proxy != nil {
				if in.Proxy.Enabled && (net.ParseIP(in.Proxy.TrustedIP) == nil || in.Proxy.Header == "") {
					return bad("invalid_proxy", "The trusted header needs the proxy's exact IP and the header name")
				}
				// Only an exact "" removes the secret: a blank line from a script
				// must not.
				if v := in.Proxy.Secret; v != nil && *v != "" && !validProxySecret(strings.TrimSpace(*v)) {
					return bad("invalid_proxy_secret", "The proxy secret needs at least 32 characters: letters, digits and symbols, without spaces")
				}
				a.Auth.Proxy.Enabled, a.Auth.Proxy.Header, a.Auth.Proxy.TrustedIP = in.Proxy.Enabled, in.Proxy.Header, in.Proxy.TrustedIP
				if err := s.sealInto(settings.FieldAuthProxySecret, &a.Auth.Proxy.Secret, in.Proxy.Secret); err != nil {
					return err
				}
				// Someone signed in by the header would lock themselves out
				// with a secret their proxy does not send yet.
				byHeader := c.User != nil && c.SessionID == 0
				if v := in.Proxy.Secret; byHeader && in.Proxy.Enabled && v != nil && *v != "" && r.Header.Get(settings.ProxySecretHeader) != strings.TrimSpace(*v) {
					return bad("proxy_secret_not_sent", "Your proxy does not send this secret yet: set it there and reload it before saving it here")
				}
			}
		case "docker":
			if err := json.Unmarshal(raw, &a.Docker); err != nil {
				return err
			}
			e := a.Docker.Endpoint
			if !strings.HasPrefix(e, "tcp://") && !strings.HasPrefix(e, "unix://") && !httpURL(e, false) {
				return bad("invalid_endpoint", "The Docker address looks like tcp://socket-proxy:2375")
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
		case "versioncheck":
			var in struct {
				Enabled bool `json:"enabled"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			a.VersionCheck = in.Enabled
		case "metrics":
			var in struct {
				Enabled bool `json:"enabled"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			a.Metrics.Enabled = in.Enabled
		case "selfbackup":
			var in settings.SelfBackup
			if err := json.Unmarshal(raw, &in); err != nil {
				return err
			}
			in.Dir = strings.TrimSpace(in.Dir)
			if in.Dir != "" && !filepath.IsAbs(in.Dir) {
				return bad("invalid_dir", "The folder must be an absolute path, such as /backups/farranest")
			}
			if in.EveryHours < 1 || in.EveryHours > 720 || in.Keep < 1 || in.Keep > 365 {
				return bad("invalid_schedule", "Make a copy every 1 to 720 hours and keep 1 to 365 copies")
			}
			a.SelfBackup = in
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
	s.Audit.Record(r.Context(), c.actor(), "settings."+section, "settings:"+section, saved, audit.NewUndo("settings.restore", prev))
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
			settings.Route
		} `json:"ntfy"`
		Webhook *struct {
			Enabled     bool    `json:"enabled"`
			URL         string  `json:"url"`
			Secret      *string `json:"secret"`
			IncludeLogs *bool   `json:"includeLogs"`
			LogLines    *int    `json:"logLines"`
			MinSeverity string  `json:"minSeverity"`
		} `json:"webhook"`
		Heartbeat          *settings.Heartbeat  `json:"heartbeat"`
		Quiet              *settings.QuietHours `json:"quietHours"`
		MaintenanceNotices *bool                `json:"maintenanceNotices"`
		MonthlyReport      *bool                `json:"monthlyReport"`
		// The list replaces the stored one; an entry with an id and no url keeps its URL.
		Shoutrrr *[]struct {
			ID      string  `json:"id"`
			Name    string  `json:"name"`
			URL     *string `json:"url"`
			Enabled bool    `json:"enabled"`
			settings.Route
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
				return &fieldErr{"invalid_ntfy", "ntfy needs the server address and a topic"}
			}
			if err := keepSecret(n.Ntfy.Token, in.Ntfy.Token, n.Ntfy.Server, srv, "ntfy", "the token"); err != nil {
				return err
			}
			if err := checkRoute(&in.Ntfy.Route, "ntfy"); err != nil {
				return err
			}
			n.Ntfy.Enabled, n.Ntfy.Server, n.Ntfy.Topic, n.Ntfy.ClickBaseURL, n.Ntfy.Route = in.Ntfy.Enabled, srv, strings.TrimSpace(in.Ntfy.Topic), in.Ntfy.ClickBaseURL, in.Ntfy.Route
			if err := s.sealInto(settings.FieldNtfyToken, &n.Ntfy.Token, in.Ntfy.Token); err != nil {
				return err
			}
		}
		if in.Webhook != nil {
			if !httpURL(in.Webhook.URL, !in.Webhook.Enabled) {
				return &fieldErr{"invalid_webhook", "The webhook needs an http:// or https:// URL"}
			}
			if err := keepSecret(n.Webhook.Secret, in.Webhook.Secret, n.Webhook.URL, in.Webhook.URL, "the webhook", "the secret"); err != nil {
				return err
			}
			if !notify.ValidSeverity(in.Webhook.MinSeverity) {
				return &fieldErr{"invalid_severity", "The minimum severity is info, warning or critical"}
			}
			n.Webhook.Enabled, n.Webhook.URL, n.Webhook.MinSeverity = in.Webhook.Enabled, in.Webhook.URL, in.Webhook.MinSeverity
			if in.Webhook.IncludeLogs != nil {
				n.Webhook.IncludeLogs = *in.Webhook.IncludeLogs
			}
			if in.Webhook.LogLines != nil {
				n.Webhook.LogLines = min(max(*in.Webhook.LogLines, 1), 200)
			}
			if err := s.sealInto(settings.FieldWebhookSecret, &n.Webhook.Secret, in.Webhook.Secret); err != nil {
				return err
			}
		}
		if in.Heartbeat != nil {
			if !httpURL(in.Heartbeat.URL, !in.Heartbeat.Enabled) {
				return &fieldErr{"invalid_heartbeat", "The heartbeat needs an http:// or https:// URL"}
			}
			if in.Heartbeat.Interval < 30 {
				in.Heartbeat.Interval = 60
			}
			n.Heartbeat = *in.Heartbeat
		}
		if in.Quiet != nil {
			if !settings.ValidClock(in.Quiet.From) || !settings.ValidClock(in.Quiet.To) {
				return &fieldErr{"invalid_quiet_hours", "Quiet hours need a start and an end as HH:MM"}
			}
			n.Quiet = *in.Quiet
		}
		if in.MaintenanceNotices != nil {
			n.MaintenanceNotices = *in.MaintenanceNotices
		}
		if in.MonthlyReport != nil {
			n.MonthlyReport = *in.MonthlyReport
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
					return &fieldErr{"invalid_shoutrrr", "Give the channel a name"}
				}
				if err := checkRoute(&e.Route, c.Name); err != nil {
					return err
				}
				c.Route = e.Route
				if e.URL != nil || !known {
					raw := ""
					if e.URL != nil {
						raw = strings.TrimSpace(*e.URL)
					}
					if err := notify.ValidateShoutrrrURL(raw); err != nil {
						return &fieldErr{"invalid_shoutrrr", fmt.Sprintf("The URL of %s is not valid: %s", c.Name, err.Error())}
					}
					if err := s.sealInto(settings.FieldShoutrrrURL, &c.URL, &raw); err != nil {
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
	if errors.Is(err, settings.ErrManaged) {
		writeErr(w, 409, "managed", "The configuration file manages that notification setting: change it there")
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.notifications", "settings:notifications", "Notifications: changes saved", audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "notifications"})
	writeJSON(w, 200, publicNotifications(s.Settings, s.Settings.Get().Notifications))
}

// checkRoute validates a channel's minimum severity and templates.
func checkRoute(r *settings.Route, channel string) error {
	if !notify.ValidSeverity(r.MinSeverity) {
		return &fieldErr{"invalid_severity", "The minimum severity is info, warning or critical"}
	}
	r.TitleTemplate, r.BodyTemplate = strings.TrimSpace(r.TitleTemplate), strings.TrimSpace(r.BodyTemplate)
	for _, src := range []string{r.TitleTemplate, r.BodyTemplate} {
		if _, err := notify.ParseTemplate(src); err != nil {
			return &fieldErr{"invalid_template", fmt.Sprintf("The message template of %s is not valid: %s", channel, err.Error())}
		}
	}
	return nil
}

// notificationsPreview renders a title and body template over a sample
// outage, so a person sees the message before saving it.
func (s *Server) notificationsPreview(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Channel       string `json:"channel"` // ntfy | shoutrrr: shoutrrr adds the link to the default body
		TitleTemplate string `json:"titleTemplate"`
		BodyTemplate  string `json:"bodyTemplate"`
	}
	if !decode(w, r, &in) {
		return
	}
	lang := s.Settings.Get().General.Lang()
	click := s.Notify.ClickURL(1)
	if click == "" {
		click = "https://farranest.home.arpa/#/uptime/1"
	}
	out, err := notify.Preview(notify.Templates{Title: strings.TrimSpace(in.TitleTemplate), Body: strings.TrimSpace(in.BodyTemplate)}, notify.Notification{
		Kind: "down", Severity: notify.SeverityCritical, Monitor: "Paperless-ngx", Status: "down", Click: click,
		Title:   l10n.Translate(lang, fmt.Sprintf("Down: %s", "Paperless-ngx")),
		Message: l10n.Translate(lang, "Connection refused: the port is closed"),
	}, in.Channel == "shoutrrr")
	if err != nil {
		writeErr(w, 400, "invalid_template", err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"title": out.Title, "body": out.Message})
}

// notificationsReport is the monthly report as it would go out now, in the
// language of the notices.
func (s *Server) notificationsReport(w http.ResponseWriter, r *http.Request, c *req) {
	n, err := s.Report.Preview(r.Context())
	if err != nil {
		s.Log.Error("monthly report", "err", err)
		writeErr(w, http.StatusInternalServerError, "report_failed", "The report could not be made; the log says why")
		return
	}
	writeJSON(w, 200, map[string]any{"title": n.Title, "body": n.Message, "reaches": s.Notify.Reaches(n)})
}

func (s *Server) notificationsTest(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Channel string `json:"channel"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Channel != "ntfy" && in.Channel != "webhook" && !strings.HasPrefix(in.Channel, "shoutrrr:") {
		writeErr(w, 400, "invalid_channel", "Unknown channel")
		return
	}
	if err := s.Notify.Test(r.Context(), in.Channel); err != nil {
		if err.Error() == "not_configured" {
			writeErr(w, 400, "not_configured", "Save this channel's settings first")
			return
		}
		writeErr(w, 502, "send_failed", fmt.Sprintf("Could not send: %s", err.Error()))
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
		writeErr(w, 400, "unknown_provider", "Unknown provider")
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
	s.Audit.Record(r.Context(), c.actor(), "discovery.provider", "provider:"+kind, fmt.Sprintf("Discovery with %s: changes saved", kind), audit.NewUndo("settings.restore", prev))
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
		return &fieldErr{"invalid_endpoint", "This proxy needs an http:// or https:// address"}
	}
	if err := keepSecret(cur.Secret, secret, cur.Endpoint, endpoint, string(kind), "the password"); err != nil {
		return err
	}
	next := settings.ProxyConf{Kind: string(kind), Enabled: enabled, Endpoint: endpoint, User: cur.User}
	next.Secret = cur.Secret
	if user != nil {
		next.User = strings.TrimSpace(*user)
	}
	if err := s.sealInto(settings.FieldProxySecret, &next.Secret, secret); err != nil {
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

func (s *Server) newVersion(w http.ResponseWriter, r *http.Request, c *req) {
	if s.NewVersion == nil {
		writeJSON(w, 200, newversion.Status{})
		return
	}
	writeJSON(w, 200, s.NewVersion.Status())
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
	q := r.URL.Query()
	f := audit.Filter{Target: q.Get("target"), Action: q.Get("action"), Text: q.Get("q")}
	f.ID, _ = strconv.ParseInt(q.Get("id"), 10, 64)
	var ok bool
	if f.Since, ok = auditDate(q.Get("since"), false); ok {
		f.Until, ok = auditDate(q.Get("until"), true)
	}
	if !ok {
		writeErr(w, 400, "invalid_date", "since and until are a day (2026-01-31) or a moment (2026-01-31T18:00:00Z)")
		return
	}
	out, err := s.Audit.Find(r.Context(), f, limit, before)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// auditDate reads a day, in Farranest's time zone, or a moment. A day as the end counts whole.
func auditDate(v string, end bool) (time.Time, bool) {
	if v == "" {
		return time.Time{}, true
	}
	if d, err := time.ParseInLocation(time.DateOnly, v, time.Local); err == nil {
		if end {
			d = d.AddDate(0, 0, 1)
		}
		return d, true
	}
	d, err := time.Parse(time.RFC3339, v)
	return d, err == nil
}

func (s *Server) auditUndo(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	err := s.Audit.Undo(r.Context(), id, c.actor())
	switch {
	case errors.Is(err, audit.ErrNotFound):
		writeErr(w, 404, "not_found", "There is no such entry in the audit log")
	case errors.Is(err, audit.ErrNotUndoable):
		writeErr(w, 409, "not_undoable", "This action cannot be undone or was already undone")
	case errors.Is(err, audit.ErrSuperseded):
		writeErr(w, 409, "superseded", "There are more recent settings changes: undo the latest first, one at a time")
	case errors.Is(err, uptime.ErrManaged):
		writeErr(w, 409, "managed", "The configuration file manages this monitor: change it there")
	case err != nil:
		writeErr(w, 400, "undo_failed", fmt.Sprintf("Could not undo: %s", err.Error()))
	default:
		s.Hub.Publish("services", map[string]any{})
		w.WriteHeader(204)
	}
}

// onlyOf: the monitor is there, was made for this card and no other card uses it.
func (s *Server) onlyOf(ctx context.Context, monitor, service int64) bool {
	cfg, _, ok := s.Engine.Snapshot(monitor)
	if !ok || cfg.ServiceID == nil || *cfg.ServiceID != service {
		return false
	}
	var others int
	err := s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM services WHERE monitor_id=? AND id<>?`, monitor, service).Scan(&others)
	return err == nil && others == 0
}

// newerThan refuses an undo on a row made after the change being undone:
// SQLite gives the number of a deleted row to the next one.
func (s *Server) newerThan(ctx context.Context, table string, id int64, text string) error {
	var name string
	err := s.Store.DB.QueryRowContext(ctx, `SELECT name FROM `+table+` WHERE id=? AND created_at>?`, id, audit.RecordedAt(ctx).UnixMilli()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf(text, name)
}

const serviceReplaced = "the service no longer exists and “%s” has its number now"

// registerUndo teaches the audit log how to reverse each kind of change.
func (s *Server) registerUndo() {
	db := s.Store.DB
	s.Audit.Handle("service.remove", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID        int64  `json:"id"`
			MonitorID *int64 `json:"monitorId"`
		}
		json.Unmarshal(data, &d)
		if err := s.newerThan(ctx, "services", d.ID, serviceReplaced); err != nil {
			return err
		}
		// Entries from before name any monitor the card had, not only its own.
		if d.MonitorID != nil && s.onlyOf(ctx, *d.MonitorID, d.ID) {
			s.Engine.Delete(ctx, *d.MonitorID)
		}
		_, err := db.ExecContext(ctx, `DELETE FROM services WHERE id=?`, d.ID)
		return err
	})
	s.Audit.HandleBack("service.restore", func(ctx context.Context, data json.RawMessage) *audit.Undo {
		var d, now serviceSnap
		json.Unmarshal(data, &d)
		var err error
		if now.Service, err = s.loadService(ctx, d.Service.ID); err != nil {
			return nil
		}
		if d.Created != nil && s.onlyOf(ctx, *d.Created, d.Service.ID) {
			now.Monitor, _ = s.deletedMonitor(ctx, *d.Created)
		}
		if d.Monitor != nil {
			now.Created = &d.Monitor.Config.ID
		}
		return audit.NewUndo("service.restore", now)
	}, func(ctx context.Context, data json.RawMessage) error {
		var d serviceSnap
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		if cur, err := s.loadService(ctx, d.Service.ID); err == nil && cur.CreatedAt != d.Service.CreatedAt {
			return fmt.Errorf(serviceReplaced, cur.Name)
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if d.Monitor != nil {
			// SQLite gives the number of a purged monitor to the next one.
			if cur, _, ok := s.Engine.Snapshot(d.Monitor.Config.ID); ok && (cur.ServiceID == nil || *cur.ServiceID != d.Service.ID) {
				return fmt.Errorf("its monitor no longer exists and “%s” has its number now", cur.Name)
			}
		}
		if d.Created != nil && s.onlyOf(ctx, *d.Created, d.Service.ID) {
			if err := s.Engine.Delete(ctx, *d.Created); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if d.Monitor != nil {
			kept, cleared, err := s.Engine.Restore(ctx, d.Monitor.Config, d.Monitor.Token, d.Monitor.Created)
			if err != nil {
				return err
			}
			s.warnKept(ctx, fmt.Sprintf("monitor:%d", d.Monitor.Config.ID), kept, cleared)
		}
		_, err := s.saveService(ctx, &d.Service)
		if err == nil && d.Image != nil {
			err = s.putServiceImage(ctx, d.Service.ID, d.Image)
		}
		if d.Monitor != nil {
			s.giveBack(ctx, *d.Monitor)
		}
		if d.Service.Source != "manual" {
			db.ExecContext(ctx, `UPDATE discovered SET state='accepted' WHERE source=? AND source_ref=?`, d.Service.Source, d.Service.SourceRef)
		}
		return err
	})
	s.registerImageUndo()
	s.Audit.HandleBack("service.login", func(ctx context.Context, data json.RawMessage) *audit.Undo {
		var d loginUndo
		json.Unmarshal(data, &d)
		now, err := s.loadService(ctx, d.ID)
		if err != nil {
			return nil
		}
		return audit.NewUndo("service.login", loginUndo{now.ID, now.CreatedAt, now.LoginSet})
	}, func(ctx context.Context, data json.RawMessage) error {
		var d loginUndo
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		res, err := db.ExecContext(ctx, `UPDATE services SET login=? WHERE id=? AND created_at=?`, d.LoginSet, d.ID, d.CreatedAt)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	for kind, archived := range map[string]bool{"service.archive": true, "service.unarchive": false} {
		s.Audit.Handle(kind, func(ctx context.Context, data json.RawMessage) error {
			var d struct {
				ID int64 `json:"id"`
			}
			json.Unmarshal(data, &d)
			if err := s.newerThan(ctx, "services", d.ID, serviceReplaced); err != nil {
				return err
			}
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
		if err := s.newerThan(ctx, "services", d.ServiceID, serviceReplaced); err != nil {
			return err
		}
		for _, id := range d.MonitorIDs {
			if err := s.Engine.NewerThan(ctx, id, audit.RecordedAt(ctx)); err != nil {
				return err
			}
		}
		for i := len(d.MonitorIDs) - 1; i >= 0; i-- {
			s.Engine.Delete(ctx, d.MonitorIDs[i])
		}
		db.ExecContext(ctx, `DELETE FROM services WHERE id=?`, d.ServiceID)
		s.untie(ctx, d.ServiceID)
		_, err := db.ExecContext(ctx, `UPDATE discovered SET state='pending' WHERE id=?`, d.DiscoveredID)
		s.Hub.Publish("discovered", map[string]int64{"id": d.DiscoveredID})
		return err
	})
	s.Audit.Handle("discovered.pending", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(data, &d)
		_, err := db.ExecContext(ctx, `UPDATE discovered SET state='pending' WHERE id=? AND state='dismissed'`, d.ID)
		s.Hub.Publish("discovered", map[string]int64{"id": d.ID})
		return err
	})
	s.Audit.Handle("monitor.remove", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(data, &d)
		if err := s.Engine.NewerThan(ctx, d.ID, audit.RecordedAt(ctx)); err != nil {
			return err
		}
		return s.Engine.Delete(ctx, d.ID)
	})
	s.Audit.HandleBack("monitor.restore", func(_ context.Context, data json.RawMessage) *audit.Undo {
		var d monitorSnap
		json.Unmarshal(data, &d)
		cfg, tok, ok := s.Engine.Snapshot(d.Config.ID)
		if !ok {
			return nil
		}
		back := monitorSnap{Config: cfg, Token: tok}
		if d.Card != nil {
			back.Card = &cardMove{From: d.Card.To, To: d.Card.From}
		}
		return audit.NewUndo("monitor.restore", back)
	}, func(ctx context.Context, data json.RawMessage) error {
		var d monitorSnap
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		if err := s.Engine.NewerThan(ctx, d.Config.ID, audit.RecordedAt(ctx)); err != nil {
			return err
		}
		kept, cleared, err := s.Engine.Restore(ctx, d.Config, d.Token, d.Created)
		if err != nil {
			return err
		}
		s.warnKept(ctx, fmt.Sprintf("monitor:%d", d.Config.ID), kept, cleared)
		switch {
		case d.Config.ServiceID == nil:
		case d.Card != nil:
			// Only if nobody has chosen another main monitor for it since.
			db.ExecContext(ctx, `UPDATE services SET monitor_id=? WHERE id=? AND monitor_id IS ?`, d.Card.To, *d.Config.ServiceID, d.Card.From)
		default:
			db.ExecContext(ctx, `UPDATE services SET monitor_id=? WHERE id=? AND monitor_id IS NULL`, d.Config.ID, *d.Config.ServiceID)
		}
		s.giveBack(ctx, d)
		return s.Engine.Reattach(ctx, d.Config.ID, d.Dependents, audit.RecordedAt(ctx))
	})
	s.Audit.Handle("ignored.restore", s.restoreIgnored)
	if s.Knowledge != nil {
		s.registerSkillUndo()
	}
	if s.Memory != nil {
		s.registerNoteUndo()
	}
	s.Audit.HandleBack("incident.mute", s.incidentMuteBack, s.restoreIncidentMute)
	s.Audit.HandleBack("proxmox.power", s.proxmoxPowerBack, s.restoreProxmoxPower)
	s.Audit.Handle("maintenance.remove", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(data, &d)
		if err := s.newerThan(ctx, "maintenance", d.ID, "the maintenance window no longer exists and “%s” has its number now"); err != nil {
			return err
		}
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
		kept, cleared := s.Settings.KeepUnreadable(&a)
		if err := s.Settings.Replace(ctx, a); err != nil {
			return err
		}
		s.warnKept(ctx, "settings", kept, cleared)
		return nil
	})
}

// warnKept tells the person, in the log and the audit log, which secrets an
// undo could not put back because their saved value no longer opens (sealed by
// an older key or format): kept holds the current value, cleared is empty
// because there was no current one that surely matches.
func (s *Server) warnKept(ctx context.Context, target string, kept, cleared []string) {
	if len(kept) > 0 {
		s.Log.Warn("undo kept current secrets; the saved ones no longer open", "target", target, "fields", kept)
		s.Audit.Record(ctx, "system", "undo.secrets_kept", target,
			fmt.Sprintf("Undo kept the current value of %s: the saved one can no longer be decrypted. Enter it again if it should change.", strings.Join(kept, ", ")), nil)
	}
	if len(cleared) > 0 {
		s.Log.Warn("undo cleared secrets; the saved ones no longer open", "target", target, "fields", cleared)
		s.Audit.Record(ctx, "system", "undo.secrets_cleared", target,
			fmt.Sprintf("Undo left %s empty: the saved value can no longer be decrypted and there is no current one to keep. Enter it again.", strings.Join(cleared, ", ")), nil)
	}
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
