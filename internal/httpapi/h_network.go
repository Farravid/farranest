package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/settings"
)

// Phase 4: devices on the LAN and farranest-scanner
// (docs/architecture/network-scanner.md).
func (s *Server) networkRoutes() []Route {
	return []Route{
		r("GET", "/devices", "Network", "devicesList", "Devices on the network (filter: all, unknown, new, online, random; q: text)", "read").with(s.devicesList).io("", "[]Device"),
		r("GET", "/devices/{mac}", "Network", "devicesGet", "A device with its IP history", "read").with(s.devicesGet).io("", "Device"),
		r("GET", "/devices/{mac}/timeline", "Network", "devicesTimeline", "Present and away periods and IP changes of a device (days: 1..90, 7 by default)", "read").with(s.devicesTimeline).io("", "DeviceTimeline"),
		r("PATCH", "/devices/{mac}", "Network", "devicesPatch", "Name, notes, group, known, muted or watch", "admin").with(s.devicesPatch).io("DevicePatch", "Device"),
		r("DELETE", "/devices/{mac}", "Network", "devicesDelete", "Forgets a device and its history (with a key, waits for approval)", "destructive").with(s.devicesDelete).destructive().io("", "Object"),
		r("GET", "/network/scanner", "Network", "scannerStatus", "State of farranest-scanner and its last sweep", "read").with(s.scannerStatus).io("", "ScannerStatus"),
		r("POST", "/network/scan", "Network", "networkScan", "Asks farranest-scanner for a sweep now", "admin").with(s.networkScan).io("", "Object"),
		r("GET", "/settings/network", "Network", "networkSettingsGet", "Which subnets are swept and when to alert", "read").with(s.networkSettingsGet).io("", "NetworkSettings"),
		r("PUT", "/settings/network", "Network", "networkSettingsPut", "Changes the network's subnets, interval and alerts", "admin").person().with(s.networkSettingsPut).io("NetworkSettings", "NetworkSettings"),
		r("GET", "/widgets/devices", "Widgets", "widgetDevices", "Network summary for Overview: totals and new devices", "read").with(s.widgetDevices).io("", "DevicesWidget"),
	}
}

func (s *Server) devicesList(w http.ResponseWriter, r *http.Request, c *req) {
	f := r.URL.Query().Get("filter")
	switch f {
	case "", "all", "unknown", "new", "online", "random":
	default:
		writeErr(w, 400, "bad_filter", "filter: all, unknown, new, online or random")
		return
	}
	list, err := s.Network.Devices(r.Context(), f, r.URL.Query().Get("q"))
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) devicesGet(w http.ResponseWriter, r *http.Request, c *req) {
	d, ok := s.Network.Device(r.Context(), r.PathValue("mac"))
	if !ok {
		writeErr(w, 404, "not_found", "That device does not exist")
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) devicesTimeline(w http.ResponseWriter, r *http.Request, c *req) {
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 90 {
			writeErr(w, 400, "bad_days", "days: 1 to 90")
			return
		}
		days = n
	}
	tl, err := s.Network.Timeline(r.Context(), r.PathValue("mac"), days)
	if errors.Is(err, network.ErrNotFound) {
		writeErr(w, 404, "not_found", "That device does not exist")
		return
	}
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, tl)
}

func (s *Server) devicesPatch(w http.ResponseWriter, r *http.Request, c *req) {
	var p network.Patch
	if !decode(w, r, &p) {
		return
	}
	if p.Name != nil && len(*p.Name) > 80 || p.Group != nil && len(*p.Group) > 60 || p.Notes != nil && len(*p.Notes) > 2000 {
		writeErr(w, 400, "too_long", "Name up to 80 characters, group up to 60 and notes up to 2000")
		return
	}
	d, err := s.Network.Patch(r.Context(), r.PathValue("mac"), p, c.actor())
	if errors.Is(err, network.ErrNotFound) {
		writeErr(w, 404, "not_found", err.Error())
		return
	}
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) devicesDelete(w http.ResponseWriter, r *http.Request, c *req) {
	err := s.Network.Delete(r.Context(), r.PathValue("mac"), c.actor())
	if errors.Is(err, network.ErrNotFound) {
		writeErr(w, 404, "not_found", err.Error())
		return
	}
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) scannerStatus(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Network.Status())
}

func (s *Server) networkScan(w http.ResponseWriter, r *http.Request, c *req) {
	if err := s.Network.ScanNow(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "no_scanner", "farranest-scanner is not connected: start the farranest-scanner service from the compose file")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "network.scan", "network", "Requested a network sweep", nil)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "scanning"})
}

func (s *Server) networkSettingsGet(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Settings.Get().Network)
}

func (s *Server) networkSettingsPut(w http.ResponseWriter, r *http.Request, c *req) {
	var in settings.Network
	if !decode(w, r, &in) {
		return
	}
	if err := network.ValidateSettings(&in); err != nil {
		writeErr(w, 400, "invalid_network", err.Error())
		return
	}
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error { a.Network = in; return nil })
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.network", "settings:network", "Network: changes saved", audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "network"})
	writeJSON(w, 200, s.Settings.Get().Network)
}

func (s *Server) widgetDevices(w http.ResponseWriter, r *http.Request, c *req) {
	wd, err := s.Network.Widget(r.Context())
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, wd)
}

// Settings changes reach the scanner at once (subnets, interval…).
func (s *Server) wireNetwork() {
	if s.Network == nil {
		return
	}
	s.Settings.OnChange(func(settings.All) { s.Network.PushConfig() })
}
