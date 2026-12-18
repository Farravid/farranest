package httpapi

import (
	"errors"
	"net/http"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/settings"
)

// Phase 4: devices on the LAN and farranest-scanner (ARCHITECTURE.md, «Fase 4: Red»).
func (s *Server) networkRoutes() []Route {
	return []Route{
		r("GET", "/devices", "Red", "devicesList", "Dispositivos de la red (filter: all, unknown, new, online, random; q: texto)", "read").with(s.devicesList).io("", "[]Device"),
		r("GET", "/devices/{mac}", "Red", "devicesGet", "Un dispositivo con su historial de IP", "read").with(s.devicesGet).io("", "Device"),
		r("PATCH", "/devices/{mac}", "Red", "devicesPatch", "Nombre, notas, grupo, conocido o silenciado", "admin").with(s.devicesPatch).io("DevicePatch", "Device"),
		r("DELETE", "/devices/{mac}", "Red", "devicesDelete", "Olvida un dispositivo y su historial (con una clave, espera aprobación)", "destructive").with(s.devicesDelete).destructive().io("", "Object"),
		r("GET", "/network/scanner", "Red", "scannerStatus", "Estado de farranest-scanner y su último barrido", "read").with(s.scannerStatus).io("", "ScannerStatus"),
		r("POST", "/network/scan", "Red", "networkScan", "Pide a farranest-scanner un barrido ahora", "admin").with(s.networkScan).io("", "Object"),
		r("GET", "/settings/network", "Red", "networkSettingsGet", "Qué subredes se barren y cuándo se avisa", "read").with(s.networkSettingsGet).io("", "NetworkSettings"),
		r("PUT", "/settings/network", "Red", "networkSettingsPut", "Cambia las subredes, el intervalo y los avisos de la red", "admin").person().with(s.networkSettingsPut).io("NetworkSettings", "NetworkSettings"),
		r("GET", "/widgets/devices", "Widgets", "widgetDevices", "Resumen de la red para Inicio: totales y dispositivos nuevos", "read").with(s.widgetDevices).io("", "DevicesWidget"),
	}
}

func (s *Server) devicesList(w http.ResponseWriter, r *http.Request, c *req) {
	f := r.URL.Query().Get("filter")
	switch f {
	case "", "all", "unknown", "new", "online", "random":
	default:
		writeErr(w, 400, "bad_filter", "filter: all, unknown, new, online o random")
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
		writeErr(w, 404, "not_found", "No existe ese dispositivo")
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) devicesPatch(w http.ResponseWriter, r *http.Request, c *req) {
	var p network.Patch
	if !decode(w, r, &p) {
		return
	}
	if p.Name != nil && len(*p.Name) > 80 || p.Group != nil && len(*p.Group) > 60 || p.Notes != nil && len(*p.Notes) > 2000 {
		writeErr(w, 400, "too_long", "Nombre hasta 80 caracteres, grupo hasta 60 y notas hasta 2000")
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
		writeErr(w, http.StatusServiceUnavailable, "no_scanner", "farranest-scanner no está conectado: arranca el servicio farranest-scanner del compose")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "network.scan", "network", "Pidió un barrido de la red", nil)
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
	s.Audit.Record(r.Context(), c.actor(), "settings.network", "settings:network", "Red: cambios guardados", audit.NewUndo("settings.restore", prev))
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
